package go_tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestObtainProxySessionCookieRetriesTransientLogin(t *testing.T) {
	tests := []struct {
		name   string
		status int
		retry  bool
	}{
		{name: "internal server error", status: http.StatusInternalServerError, retry: true},
		{name: "too many requests", status: http.StatusTooManyRequests, retry: true},
		{name: "bad gateway", status: http.StatusBadGateway, retry: true},
		{name: "service unavailable", status: http.StatusServiceUnavailable, retry: true},
		{name: "gateway timeout", status: http.StatusGatewayTimeout, retry: true},
		{name: "not found", status: http.StatusNotFound, retry: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var idpHits atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/oauth2/start":
					http.Redirect(w, r, "/idp/auth", http.StatusFound)
				case "/idp/auth":
					if idpHits.Add(1) == 1 {
						http.Error(w, "storage is (re)initializing", tc.status)
						return
					}
					http.SetCookie(w, &http.Cookie{
						Name:     proxySessionCookieName,
						Value:    "session",
						Path:     "/",
						Secure:   true,
						HttpOnly: true,
					})
					w.WriteHeader(http.StatusOK)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			restoreProxyLoginGlobals(t, srv)

			cookies, err := obtainProxySessionCookie(context.Background())
			if tc.retry {
				if err != nil {
					t.Fatalf("login after HTTP %d: %v", tc.status, err)
				}
				if len(cookies) == 0 {
					t.Fatal("expected a session cookie after retry")
				}
				if got := idpHits.Load(); got != 2 {
					t.Fatalf("idp hits = %d, want 2", got)
				}
				return
			}
			if err == nil {
				t.Fatalf("HTTP %d returned cookies", tc.status)
			}
			if got := idpHits.Load(); got != 1 {
				t.Fatalf("idp hits = %d, want 1 (status %d is not retried)", got, tc.status)
			}
		})
	}
}

func TestObtainProxySessionCookieRetriesTransientFormPost(t *testing.T) {
	const dexForm = `<form action="/login" method="post"><input name="login"><input name="password"></form>`
	tests := []struct {
		name   string
		status int
		retry  bool
	}{
		{name: "internal server error", status: http.StatusInternalServerError, retry: true},
		{name: "bad request", status: http.StatusBadRequest, retry: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var postHits atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/oauth2/start":
					_, _ = w.Write([]byte(dexForm))
				case "/login":
					if r.Method != http.MethodPost {
						http.Error(w, "expected POST", http.StatusMethodNotAllowed)
						return
					}
					if postHits.Add(1) == 1 {
						http.Error(w, "storage is (re)initializing", tc.status)
						return
					}
					http.SetCookie(w, &http.Cookie{
						Name:     proxySessionCookieName,
						Value:    "session",
						Path:     "/",
						Secure:   true,
						HttpOnly: true,
					})
					http.Redirect(w, r, "/done", http.StatusFound)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			restoreProxyLoginGlobals(t, srv)

			cookies, err := obtainProxySessionCookie(context.Background())
			if tc.retry {
				if err != nil {
					t.Fatalf("login after form POST HTTP %d: %v", tc.status, err)
				}
				if len(cookies) == 0 {
					t.Fatal("expected a session cookie after retry")
				}
				if got := postHits.Load(); got != 2 {
					t.Fatalf("form posts = %d, want 2", got)
				}
				return
			}
			if err == nil {
				t.Fatalf("form POST HTTP %d returned cookies", tc.status)
			}
			if got := postHits.Load(); got != 1 {
				t.Fatalf("form posts = %d, want 1 (status %d is not retried)", got, tc.status)
			}
		})
	}
}

func TestObtainProxySessionCookieStopsAfterTransientAttempts(t *testing.T) {
	var idpHits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/start":
			http.Redirect(w, r, "/idp/auth", http.StatusFound)
		case "/idp/auth":
			idpHits.Add(1)
			http.Error(w, "still initializing", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	restoreProxyLoginGlobals(t, srv)
	proxyLoginTransientAttempts = 2

	_, err := obtainProxySessionCookie(context.Background())
	if err == nil {
		t.Fatal("expected login to fail while every hop returns HTTP 500")
	}
	if got := idpHits.Load(); got != 2 {
		t.Fatalf("idp hits = %d, want 2", got)
	}
}

func restoreProxyLoginGlobals(t *testing.T, srv *httptest.Server) {
	t.Helper()
	t.Setenv(envProxyAuth, proxyAuthDex)

	prevHome := proxyHome
	prevClient := proxyHTTPClient
	prevBackoff := proxyLoginTransientBackoff
	prevAttempts := proxyLoginTransientAttempts
	t.Cleanup(func() {
		proxyHome = prevHome
		proxyHTTPClient = prevClient
		proxyLoginTransientBackoff = prevBackoff
		proxyLoginTransientAttempts = prevAttempts
	})

	proxyHome = srv.URL
	proxyLoginTransientBackoff = 0
	client := srv.Client()
	client.Timeout = proxyHTTPRequestTimeout
	proxyHTTPClient = client
}

func TestWaitProxyLoginRetryHonorsContext(t *testing.T) {
	prev := proxyLoginTransientBackoff
	proxyLoginTransientBackoff = time.Minute
	t.Cleanup(func() { proxyLoginTransientBackoff = prev })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitProxyLoginRetry(ctx); err == nil {
		t.Fatal("expected context cancellation")
	}
}
