package go_tests

import (
	"encoding/json"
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

func TestGetIdTokenForUserOnce_Success(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(validTokenJSON(t))
	}))

	token, err, retryable := getIdTokenForUserOnce("dummyheader", "user", "pass")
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

func TestGetIdTokenForUserOnce_HTTP503_Retryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("service unavailable"))
	}))

	_, err, retryable := getIdTokenForUserOnce("dummyheader", "user", "pass")
	if err == nil {
		t.Fatal("expected error for 503")
	}
	if !retryable {
		t.Fatal("503 should be retryable")
	}
}

func TestGetIdTokenForUserOnce_HTTP500_Retryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("internal server error"))
	}))

	_, err, retryable := getIdTokenForUserOnce("dummyheader", "user", "pass")
	if err == nil {
		t.Fatal("expected error for 500")
	}
	if !retryable {
		t.Fatal("500 should be retryable")
	}
}

func TestGetIdTokenForUserOnce_HTTP401_NotRetryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte("unauthorized"))
	}))

	_, err, retryable := getIdTokenForUserOnce("dummyheader", "user", "pass")
	if err == nil {
		t.Fatal("expected error for 401")
	}
	if retryable {
		t.Fatal("401 should not be retryable")
	}
}

func TestGetIdTokenForUserOnce_HTTP400_NotRetryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte("bad request"))
	}))

	_, err, retryable := getIdTokenForUserOnce("dummyheader", "user", "pass")
	if err == nil {
		t.Fatal("expected error for 400")
	}
	if retryable {
		t.Fatal("400 should not be retryable")
	}
}

func TestGetIdTokenForUserOnce_EmptyBody_Retryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// Write nothing — simulates Dex restart mid-response.
	}))

	_, err, retryable := getIdTokenForUserOnce("dummyheader", "user", "pass")
	if err == nil {
		t.Fatal("expected error for empty body")
	}
	if !retryable {
		t.Fatal("empty body should be retryable")
	}
}

func TestGetIdTokenForUserOnce_MalformedJSON_NotRetryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{not json"))
	}))

	_, err, retryable := getIdTokenForUserOnce("dummyheader", "user", "pass")
	if err == nil {
		t.Fatal("expected error for malformed JSON")
	}
	if retryable {
		t.Fatal("malformed JSON with non-empty body should not be retryable")
	}
}

func TestGetIdTokenForUserOnce_MissingIdToken_NotRetryable(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := TokenResponse{AccessToken: "access", ExpiresIn: 3600, TokenType: "Bearer"}
		json.NewEncoder(w).Encode(resp)
	}))

	_, err, retryable := getIdTokenForUserOnce("dummyheader", "user", "pass")
	if err == nil {
		t.Fatal("expected error for missing id_token")
	}
	if retryable {
		t.Fatal("missing id_token should not be retryable")
	}
}

func TestGetIdTokenForUserWithRetry_ConvergesAfterTransientFailure(t *testing.T) {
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

	token, err := getIdTokenForUserWithRetry(
		"dummyheader", "user", "pass",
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

func TestGetIdTokenForUserWithRetry_DoesNotRetry4xx(t *testing.T) {
	var calls atomic.Int32
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte("bad credentials"))
	}))

	_, err := getIdTokenForUserWithRetry(
		"dummyheader", "user", "pass",
		5*time.Second, 100*time.Millisecond,
	)
	if err == nil {
		t.Fatal("expected error for 401")
	}
	if c := calls.Load(); c != 1 {
		t.Fatalf("expected exactly 1 call for non-retryable error, got %d", c)
	}
}

func TestGetIdTokenForUserWithRetry_TimeoutBounded(t *testing.T) {
	withTestTokenServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("always failing"))
	}))

	start := time.Now()
	_, err := getIdTokenForUserWithRetry(
		"dummyheader", "user", "pass",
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
