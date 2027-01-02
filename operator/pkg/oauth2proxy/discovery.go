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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/rest"
)

const maxOIDCDiscoveryResponseBytes = 1 << 20

const oidcDiscoveryTimeout = 10 * time.Second

// OIDCDiscovery resolves the cluster's service-account OIDC provider configuration.
type OIDCDiscovery interface {
	Discover(ctx context.Context) (OIDCProviderConfig, error)
}

// KubernetesOIDCDiscovery reads the API server's OIDC discovery document and
// caches the first valid response.
type KubernetesOIDCDiscovery struct {
	discoveryClient *http.Client
	anonymousClient *http.Client
	discoveryURL    string
	jwksURL         string

	mu       sync.Mutex
	provider *OIDCProviderConfig
}

// NewKubernetesOIDCDiscovery creates an OIDC discovery client using the API
// server URL, TLS configuration, and credentials from cfg.
func NewKubernetesOIDCDiscovery(cfg *rest.Config) (*KubernetesOIDCDiscovery, error) {
	if cfg == nil {
		return nil, fmt.Errorf("kubernetes REST config is required")
	}
	serverURL, err := url.Parse(cfg.Host)
	if err != nil {
		return nil, fmt.Errorf("parse Kubernetes API server URL: %w", err)
	}
	if serverURL.Scheme != "https" || serverURL.Host == "" {
		return nil, fmt.Errorf("kubernetes API server URL must be an absolute HTTPS URL")
	}
	serverURL.Path = strings.TrimRight(serverURL.Path, "/") + "/.well-known/openid-configuration"
	serverURL.RawPath = ""

	discoveryClient, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes API HTTP client: %w", err)
	}
	if discoveryClient.Timeout == 0 {
		discoveryClient.Timeout = oidcDiscoveryTimeout
	}

	anonymousConfig := rest.CopyConfig(cfg)
	anonymousConfig.BearerToken = ""
	anonymousConfig.BearerTokenFile = ""
	anonymousConfig.Username = ""
	anonymousConfig.Password = ""
	anonymousConfig.AuthProvider = nil
	anonymousConfig.AuthConfigPersister = nil
	anonymousConfig.ExecProvider = nil
	anonymousConfig.Impersonate = rest.ImpersonationConfig{}
	anonymousConfig.Transport = nil
	anonymousConfig.WrapTransport = nil
	anonymousConfig.CertFile = ""
	anonymousConfig.CertData = nil
	anonymousConfig.KeyFile = ""
	anonymousConfig.KeyData = nil
	anonymousClient, err := rest.HTTPClientFor(anonymousConfig)
	if err != nil {
		return nil, fmt.Errorf("create anonymous JWKS HTTP client: %w", err)
	}
	if anonymousClient.Timeout == 0 {
		anonymousClient.Timeout = oidcDiscoveryTimeout
	}
	return &KubernetesOIDCDiscovery{
		discoveryClient: discoveryClient,
		anonymousClient: anonymousClient,
		discoveryURL:    serverURL.String(),
		jwksURL:         MetricsJWKSURL,
	}, nil
}

// Discover returns the issuer and JWKS URL from the API server's OIDC document.
func (d *KubernetesOIDCDiscovery) Discover(ctx context.Context) (OIDCProviderConfig, error) {
	if d == nil || d.discoveryClient == nil || d.anonymousClient == nil {
		return OIDCProviderConfig{}, fmt.Errorf("kubernetes OIDC discovery client is not configured")
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.provider != nil {
		return *d.provider, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.discoveryURL, nil)
	if err != nil {
		return OIDCProviderConfig{}, fmt.Errorf("create OIDC discovery request: %w", err)
	}
	resp, err := d.discoveryClient.Do(req)
	if err != nil {
		return OIDCProviderConfig{}, fmt.Errorf("request OIDC discovery document: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return OIDCProviderConfig{}, fmt.Errorf("OIDC discovery returned HTTP %d", resp.StatusCode)
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOIDCDiscoveryResponseBytes))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return OIDCProviderConfig{}, fmt.Errorf("read OIDC discovery document: %w", readErr)
	}
	if closeErr != nil {
		return OIDCProviderConfig{}, fmt.Errorf("close OIDC discovery response: %w", closeErr)
	}
	var document struct {
		Issuer string `json:"issuer"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		return OIDCProviderConfig{}, fmt.Errorf("decode OIDC discovery document: %w", err)
	}
	provider := OIDCProviderConfig{IssuerURL: document.Issuer}
	if err := validateOIDCProviderConfig(provider); err != nil {
		return OIDCProviderConfig{}, err
	}
	if err := d.verifyAnonymousJWKS(ctx); err != nil {
		return OIDCProviderConfig{}, err
	}
	d.provider = &provider
	return provider, nil
}

func (d *KubernetesOIDCDiscovery) verifyAnonymousJWKS(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.jwksURL, nil)
	if err != nil {
		return fmt.Errorf("create anonymous JWKS request: %w", err)
	}
	resp, err := d.anonymousClient.Do(req)
	if err != nil {
		return fmt.Errorf("request anonymous API server JWKS: %w", err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxOIDCDiscoveryResponseBytes))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return fmt.Errorf("read anonymous API server JWKS response: %w", readErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close anonymous API server JWKS response: %w", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("anonymous API server JWKS endpoint returned HTTP %d", resp.StatusCode)
	}
	if !json.Valid(body) {
		return fmt.Errorf("anonymous API server JWKS endpoint returned invalid JSON")
	}
	return nil
}

func validateOIDCProviderConfig(provider OIDCProviderConfig) error {
	parsed, err := url.Parse(provider.IssuerURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("OIDC discovery issuer must be an absolute HTTPS URL")
	}
	return nil
}
