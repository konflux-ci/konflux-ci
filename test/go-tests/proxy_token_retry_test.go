package go_tests

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// withTestTokenServer temporarily replaces the package-level tokenURL and
// proxyHTTPClient with a test server and its client, then restores the
// originals when the test finishes.
func withTestTokenServer(t *testing.T, handler http.Handler) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	origURL := tokenURL
	origClient := proxyHTTPClient
	tokenURL = srv.URL
	proxyHTTPClient = srv.Client()
	t.Cleanup(func() {
		tokenURL = origURL
		proxyHTTPClient = origClient
	})
}

func validTokenJSON(t *testing.T) []byte {
	t.Helper()
	b, err := json.Marshal(TokenResponse{
		AccessToken: "access",
		ExpiresIn:   3600,
		TokenType:   "Bearer",
		IdToken:     "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.test.sig",
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// confidentialReqBuilder returns a tokenRequestFunc that builds a
// confidential-client token request, for use in tests.
func confidentialReqBuilder(header, user, pass string) tokenRequestFunc {
	return func() (*http.Request, error) {
		return buildConfidentialTokenRequest(header, user, pass)
	}
}

// publicReqBuilder returns a tokenRequestFunc that builds a public-client
// token request, for use in tests.
func publicReqBuilder(clientID, user, pass string) tokenRequestFunc {
	return func() (*http.Request, error) {
		return buildPublicTokenRequest(clientID, user, pass)
	}
}

// --- doTokenRequestOnce: single-attempt tests ---

func TestDoTokenRequestOnce_Success(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(validTokenJSON(t))
	}))

	token, err, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if retryable {
		t.Fatal("successful request should not be marked retryable")
	}
	if token == "" {
		t.Fatal("expected non-empty token")
	}
}

func TestDoTokenRequestOnce_HTTP503_Retryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("service unavailable"))
	}))

	_, err, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if err == nil {
		t.Fatal("expected error for 503")
	}
	if !retryable {
		t.Fatal("503 should be retryable")
	}
}

func TestDoTokenRequestOnce_HTTP500_Retryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("internal server error"))
	}))

	_, err, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if err == nil {
		t.Fatal("expected error for 500")
	}
	if !retryable {
		t.Fatal("500 should be retryable")
	}
}

func TestDoTokenRequestOnce_HTTP401_NotRetryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte("unauthorized"))
	}))

	_, err, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if err == nil {
		t.Fatal("expected error for 401")
	}
	if retryable {
		t.Fatal("401 should not be retryable")
	}
}

func TestDoTokenRequestOnce_HTTP400_NotRetryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("bad request"))
	}))

	_, err, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if err == nil {
		t.Fatal("expected error for 400")
	}
	if retryable {
		t.Fatal("400 should not be retryable")
	}
}

func TestDoTokenRequestOnce_EmptyBody_Retryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// Write nothing — simulates Dex restart mid-response.
	}))

	_, err, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if err == nil {
		t.Fatal("expected error for empty body")
	}
	if !retryable {
		t.Fatal("empty body should be retryable")
	}
}

func TestDoTokenRequestOnce_MalformedJSON_NotRetryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{not json"))
	}))

	_, err, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if err == nil {
		t.Fatal("expected error for malformed JSON")
	}
	if retryable {
		t.Fatal("malformed JSON with non-empty body should not be retryable")
	}
}

func TestDoTokenRequestOnce_MissingIdToken_NotRetryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := TokenResponse{AccessToken: "access", ExpiresIn: 3600, TokenType: "Bearer"}
		json.NewEncoder(w).Encode(resp)
	}))

	_, err, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if err == nil {
		t.Fatal("expected error for missing id_token")
	}
	if retryable {
		t.Fatal("missing id_token should not be retryable")
	}
}

func TestDoTokenRequestOnce_ConnectionRefused_Retryable(t *testing.T) {
	// Allocate a port and immediately close the listener so connections
	// are refused, simulating a Dex pod that is not yet ready.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	origURL := tokenURL
	origClient := proxyHTTPClient
	tokenURL = "http://" + addr
	proxyHTTPClient = &http.Client{Timeout: 2 * time.Second}
	t.Cleanup(func() {
		tokenURL = origURL
		proxyHTTPClient = origClient
	})

	_, connErr, retryable := doTokenRequestOnce(confidentialReqBuilder("dummyheader", "user", "pass"))
	if connErr == nil {
		t.Fatal("expected connection error")
	}
	if !retryable {
		t.Fatal("connection error should be retryable")
	}
}

// --- doTokenRequestWithRetry: retry-loop tests ---

func TestDoTokenRequestWithRetry_ConvergesAfterTransientFailure(t *testing.T) {
	var calls atomic.Int32
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("restarting"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(validTokenJSON(t))
	}))

	token, err := doTokenRequestWithRetry(
		confidentialReqBuilder("dummyheader", "user", "pass"),
		10*time.Second, 100*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("expected retry to converge, got: %v", err)
	}
	if token == "" {
		t.Fatal("expected non-empty token after retry")
	}
	if c := calls.Load(); c < 3 {
		t.Fatalf("expected at least 3 calls, got %d", c)
	}
}

func TestDoTokenRequestWithRetry_EmptyBodyThenSuccess(t *testing.T) {
	// Reproduces the exact observed transient sequence: first request
	// returns HTTP 200 with an empty body (Dex restart mid-response),
	// second request returns a valid token.
	var calls atomic.Int32
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusOK)
			// Empty body — observed during SA token refresh.
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(validTokenJSON(t))
	}))

	token, err := doTokenRequestWithRetry(
		confidentialReqBuilder("dummyheader", "user", "pass"),
		10*time.Second, 100*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("expected retry to recover from empty body, got: %v", err)
	}
	if token == "" {
		t.Fatal("expected non-empty token after retry")
	}
	if c := calls.Load(); c != 2 {
		t.Fatalf("expected exactly 2 calls (empty body then success), got %d", c)
	}
}

func TestDoTokenRequestWithRetry_ConnectionErrorThenSuccess(t *testing.T) {
	// First attempt hits a closed listener (connection refused), then
	// the handler switches to a live server for the second attempt.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	ln.Close()

	// Prepare a live server for the second attempt.
	liveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(validTokenJSON(t))
	}))
	t.Cleanup(liveSrv.Close)

	origURL := tokenURL
	origClient := proxyHTTPClient
	t.Cleanup(func() {
		tokenURL = origURL
		proxyHTTPClient = origClient
	})

	var calls atomic.Int32
	tokenURL = "http://" + closedAddr
	proxyHTTPClient = &http.Client{Timeout: 2 * time.Second}

	token, retryErr := doTokenRequestWithRetry(
		func() (*http.Request, error) {
			n := calls.Add(1)
			if n == 1 {
				// First call targets the closed listener.
				return buildConfidentialTokenRequest("dummyheader", "user", "pass")
			}
			// Subsequent calls target the live server.
			tokenURL = liveSrv.URL
			proxyHTTPClient = liveSrv.Client()
			return buildConfidentialTokenRequest("dummyheader", "user", "pass")
		},
		10*time.Second, 100*time.Millisecond,
	)
	if retryErr != nil {
		t.Fatalf("expected retry to recover from connection error, got: %v", retryErr)
	}
	if token == "" {
		t.Fatal("expected non-empty token after retry")
	}
	if c := calls.Load(); c != 2 {
		t.Fatalf("expected exactly 2 calls (conn refused then success), got %d", c)
	}
}

func TestDoTokenRequestWithRetry_DoesNotRetry4xx(t *testing.T) {
	var calls atomic.Int32
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte("bad credentials"))
	}))

	_, err := doTokenRequestWithRetry(
		confidentialReqBuilder("dummyheader", "user", "pass"),
		5*time.Second, 100*time.Millisecond,
	)
	if err == nil {
		t.Fatal("expected error for 401")
	}
	if c := calls.Load(); c != 1 {
		t.Fatalf("expected exactly 1 call for non-retryable error, got %d", c)
	}
}

func TestDoTokenRequestWithRetry_TimeoutBounded(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("always failing"))
	}))

	start := time.Now()
	_, err := doTokenRequestWithRetry(
		confidentialReqBuilder("dummyheader", "user", "pass"),
		3*time.Second, 500*time.Millisecond,
	)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error after timeout")
	}
	// Allow some slack: the total should be around 3s but not exceed 6s.
	if elapsed > 6*time.Second {
		t.Fatalf("retry took too long (%s), expected bounded by ~3s", elapsed)
	}
}

// --- Public-client path tests ---

func TestDoTokenRequestOnce_PublicClient_Success(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify the public client sends client_id in the form body
		// and no Authorization header.
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if r.Form.Get("client_id") != "my-public-client" {
			t.Fatalf("expected client_id=my-public-client, got %q", r.Form.Get("client_id"))
		}
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Fatalf("public client should not send Authorization header, got %q", auth)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(validTokenJSON(t))
	}))

	token, err, retryable := doTokenRequestOnce(publicReqBuilder("my-public-client", "user", "pass"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if retryable {
		t.Fatal("successful request should not be marked retryable")
	}
	if token == "" {
		t.Fatal("expected non-empty token")
	}
}

func TestDoTokenRequestWithRetry_PublicClient_ConvergesAfterTransient(t *testing.T) {
	var calls atomic.Int32
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusOK)
			// Empty body on first attempt.
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(validTokenJSON(t))
	}))

	token, err := doTokenRequestWithRetry(
		publicReqBuilder("my-public-client", "user", "pass"),
		10*time.Second, 100*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("expected public client retry to converge, got: %v", err)
	}
	if token == "" {
		t.Fatal("expected non-empty token after retry")
	}
	if c := calls.Load(); c != 2 {
		t.Fatalf("expected exactly 2 calls, got %d", c)
	}
}

func TestTruncateBody(t *testing.T) {
	short := "hello"
	if got := truncateBody([]byte(short)); got != short {
		t.Fatalf("short body: got %q, want %q", got, short)
	}

	long := make([]byte, 1024)
	for i := range long {
		long[i] = 'x'
	}
	got := truncateBody(long)
	if len(got) > 530 { // 512 + "...(truncated)"
		t.Fatalf("truncated body too long: %d chars", len(got))
	}
	if got[len(got)-1] != ')' {
		t.Fatalf("expected truncation suffix, got: ...%s", got[len(got)-20:])
	}
}
