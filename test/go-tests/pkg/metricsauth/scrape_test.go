package metricsauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScrapeLocalNoRedirectReturnsRedirectResponse(t *testing.T) {
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	redirectSource := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL, http.StatusFound)
	}))
	defer redirectSource.Close()

	result, err := ScrapeLocalNoRedirect(
		context.Background(),
		redirectSource.URL,
		"",
		"http",
		ScrapeTLSConfig{},
	)
	if err != nil {
		t.Fatalf("ScrapeLocalNoRedirect() error = %v", err)
	}
	if result.StatusCode != http.StatusFound {
		t.Fatalf("ScrapeLocalNoRedirect() status = %d, want %d", result.StatusCode, http.StatusFound)
	}
	if result.Location != redirectTarget.URL {
		t.Fatalf("ScrapeLocalNoRedirect() Location = %q, want %q", result.Location, redirectTarget.URL)
	}
}

func TestScrapeLocalFollowsRedirect(t *testing.T) {
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	redirectSource := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL, http.StatusFound)
	}))
	defer redirectSource.Close()

	result, err := ScrapeLocal(
		context.Background(),
		redirectSource.URL,
		"",
		"http",
		ScrapeTLSConfig{},
	)
	if err != nil {
		t.Fatalf("ScrapeLocal() error = %v", err)
	}
	if result.StatusCode != http.StatusOK {
		t.Fatalf("ScrapeLocal() status = %d, want %d", result.StatusCode, http.StatusOK)
	}
}
