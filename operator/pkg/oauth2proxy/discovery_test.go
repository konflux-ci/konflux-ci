/*
Copyright 2026 Konflux CI.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package oauth2proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
)

func TestKubernetesOIDCDiscovery(t *testing.T) {
	requests := 0
	var handlerErr string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				handlerErr = "discovery request did not use API credentials"
				http.Error(w, handlerErr, http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(
				`{"issuer":"https://issuer.example.test",` +
					`"jwks_uri":"https://ignored.example.test/keys"}`,
			))
		case "/openid/v1/jwks":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				handlerErr = "JWKS request did not use API credentials"
				http.Error(w, handlerErr, http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"keys":[{"kty":"RSA","kid":"test-key"}]}`))
		default:
			handlerErr = "unexpected request path: " + r.URL.Path
			http.Error(w, handlerErr, http.StatusBadRequest)
			return
		}
	}))
	defer server.Close()

	discovery, err := NewKubernetesOIDCDiscovery(&rest.Config{
		Host:            server.URL,
		BearerToken:     "test-token",
		TLSClientConfig: rest.TLSClientConfig{Insecure: true},
	})
	if err != nil {
		t.Fatalf("create discovery client: %v", err)
	}
	discovery.jwksURL = server.URL + "/openid/v1/jwks"

	want := OIDCProviderConfig{
		IssuerURL: "https://issuer.example.test",
	}
	for range 2 {
		got, discoverErr := discovery.Discover(context.Background())
		if discoverErr != nil {
			t.Fatalf("discover OIDC provider: %v", discoverErr)
		}
		if got != want {
			t.Fatalf("provider: got %#v want %#v", got, want)
		}
	}
	if requests != 2 {
		t.Fatalf("requests: got %d want 2 (discovery and JWKS, cached after success)", requests)
	}
	if handlerErr != "" {
		t.Fatal(handlerErr)
	}
}

func TestKubernetesOIDCDiscoveryFailsWhenAuthenticatedJWKSIsUnavailable(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Error("discovery request did not use API credentials")
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"issuer":"https://issuer.example.test"}`))
		case "/openid/v1/jwks":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Error("JWKS request did not use API credentials")
			}
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	discovery, err := NewKubernetesOIDCDiscovery(&rest.Config{
		Host:            server.URL,
		BearerToken:     "test-token",
		TLSClientConfig: rest.TLSClientConfig{Insecure: true},
	})
	if err != nil {
		t.Fatalf("create discovery client: %v", err)
	}
	discovery.jwksURL = server.URL + "/openid/v1/jwks"

	_, err = discovery.Discover(context.Background())
	if err == nil || !strings.Contains(err.Error(), "authenticated API server JWKS endpoint returned HTTP 403") ||
		!strings.Contains(err.Error(), "authenticated GET access to /openid/v1/jwks") {
		t.Fatalf("expected actionable authenticated JWKS error, got %v", err)
	}
}

func TestKubernetesOIDCDiscoveryRejectsAuthenticatedJWKSWithoutSigningKeys(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_, _ = w.Write([]byte(`{"issuer":"https://issuer.example.test"}`))
		case "/openid/v1/jwks":
			_, _ = w.Write([]byte(`{"keys":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	discovery, err := NewKubernetesOIDCDiscovery(&rest.Config{
		Host:            server.URL,
		BearerToken:     "test-token",
		TLSClientConfig: rest.TLSClientConfig{Insecure: true},
	})
	if err != nil {
		t.Fatalf("create discovery client: %v", err)
	}
	discovery.jwksURL = server.URL + "/openid/v1/jwks"

	_, err = discovery.Discover(context.Background())
	if err == nil || !strings.Contains(err.Error(), "returned no signing keys") {
		t.Fatalf("expected empty JWKS error, got %v", err)
	}
}
