/*
Copyright 2025 Konflux CI.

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
	"net/url"
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"

	"github.com/konflux-ci/konflux-ci/operator/pkg/customization"
	"github.com/konflux-ci/konflux-ci/operator/pkg/dex"
)

// applyOption is a test helper that applies a ContainerOption and returns the resulting env vars.
func applyOption(opt customization.ContainerOption) []corev1.EnvVar {
	c := &corev1.Container{}
	opt(c, customization.DeploymentContext{})
	return c.Env
}

// envVarsToMap converts a slice of EnvVar to a map for easier testing.
func envVarsToMap(envVars []corev1.EnvVar) map[string]string {
	result := make(map[string]string)
	for _, env := range envVars {
		result[env.Name] = env.Value
	}
	return result
}

func TestWithProvider(t *testing.T) {
	g := NewGomegaWithT(t)

	envVars := applyOption(WithProvider())
	envMap := envVarsToMap(envVars)

	g.Expect(envMap["OAUTH2_PROXY_PROVIDER"]).To(Equal("oidc"))
	g.Expect(envMap["OAUTH2_PROXY_PROVIDER_DISPLAY_NAME"]).To(Equal("Dex OIDC"))
	g.Expect(envMap["OAUTH2_PROXY_CLIENT_ID"]).To(Equal(dex.OAuth2ProxyClientID))
	g.Expect(envMap["OAUTH2_PROXY_HTTP_ADDRESS"]).To(Equal("127.0.0.1:6000"))
	g.Expect(envMap["OAUTH2_PROXY_SKIP_PROVIDER_BUTTON"]).To(Equal("true"))
	g.Expect(envMap["OAUTH2_PROXY_PROMPT"]).To(Equal("login"))
}

func TestBuildMetricsOAuth2ProxyOptions(t *testing.T) {
	g := NewGomegaWithT(t)
	provider := OIDCProviderConfig{
		IssuerURL: "https://issuer.example.test",
	}
	container := &corev1.Container{}
	for _, option := range BuildMetricsOAuth2ProxyOptions(provider) {
		option(container, customization.DeploymentContext{})
	}

	envMap := envVarsToMap(container.Env)
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_PROVIDER", "oidc"))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_CLIENT_ID", MetricsClientID))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_HTTP_ADDRESS", MetricsHTTPAddress))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_SKIP_OIDC_DISCOVERY", "true"))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_OIDC_ISSUER_URL", provider.IssuerURL))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_OIDC_JWKS_URL", MetricsJWKSRelayURL))
	g.Expect(envMap).To(HaveKeyWithValue(
		"OAUTH2_PROXY_LOGIN_URL", MetricsPlaceholderBaseURL+"/oauth2/start"))
	g.Expect(envMap).To(HaveKeyWithValue(
		"OAUTH2_PROXY_REDEEM_URL", MetricsPlaceholderBaseURL+"/oauth2/redeem"))
	g.Expect(envMap).To(HaveKeyWithValue(
		"OAUTH2_PROXY_REDIRECT_URL", MetricsPlaceholderBaseURL+"/oauth2/callback"))
	g.Expect(envMap).To(HaveKeyWithValue(
		"OAUTH2_PROXY_PROVIDER_CA_FILES", "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_OIDC_EMAIL_CLAIM", "sub"))
	g.Expect(envMap).To(HaveKeyWithValue(
		"OAUTH2_PROXY_AUTHENTICATED_EMAILS_FILE", MetricsAllowedSubjectsFilePath))
	g.Expect(envMap).NotTo(HaveKey("OAUTH2_PROXY_EMAIL_DOMAINS"))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_SKIP_JWT_BEARER_TOKENS", "true"))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_BEARER_TOKEN_LOGIN_FALLBACK", "false"))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_COOKIE_SECURE", "true"))
	g.Expect(envMap).To(HaveKeyWithValue("OAUTH2_PROXY_COOKIE_NAME", MetricsCookieName))

	for _, expected := range []struct {
		name       string
		secretName string
		key        string
	}{
		{name: "OAUTH2_PROXY_CLIENT_SECRET", secretName: MetricsClientSecretName, key: "client-secret"},
		{name: "OAUTH2_PROXY_COOKIE_SECRET", secretName: MetricsCookieSecretName, key: "cookie-secret"},
	} {
		var found *corev1.EnvVar
		for i := range container.Env {
			if container.Env[i].Name == expected.name {
				found = &container.Env[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("missing env var %s", expected.name)
		}
		g.Expect(found.ValueFrom).NotTo(BeNil())
		if found.ValueFrom == nil || found.ValueFrom.SecretKeyRef == nil {
			t.Fatalf("env var %s does not reference a Secret key", expected.name)
		}
		g.Expect(found.ValueFrom.SecretKeyRef.Name).To(Equal(expected.secretName))
		g.Expect(found.ValueFrom.SecretKeyRef.Key).To(Equal(expected.key))
	}
}

func TestWithOIDCURLs(t *testing.T) {
	tests := []struct {
		name             string
		endpoint         *url.URL
		relativeRedirect bool
		want             map[string]string
		wantAbsent       []string
	}{
		{
			name:     "with hostname and port",
			endpoint: &url.URL{Scheme: "https", Host: "example.com:9443"},
			want: map[string]string{
				"OAUTH2_PROXY_REDIRECT_URL":    "https://example.com:9443/oauth2/callback",
				"OAUTH2_PROXY_OIDC_ISSUER_URL": "https://example.com:9443/idp/",
				"OAUTH2_PROXY_LOGIN_URL":       "https://example.com:9443/idp/auth",
			},
			wantAbsent: []string{"OAUTH2_PROXY_REVERSE_PROXY"},
		},
		{
			name:     "with hostname only (no port)",
			endpoint: &url.URL{Scheme: "https", Host: "konflux.example.com"},
			want: map[string]string{
				"OAUTH2_PROXY_REDIRECT_URL":    "https://konflux.example.com/oauth2/callback",
				"OAUTH2_PROXY_OIDC_ISSUER_URL": "https://konflux.example.com/idp/",
				"OAUTH2_PROXY_LOGIN_URL":       "https://konflux.example.com/idp/auth",
			},
			wantAbsent: []string{"OAUTH2_PROXY_REVERSE_PROXY"},
		},
		{
			name:     "localhost default",
			endpoint: &url.URL{Scheme: "https", Host: "localhost:9443"},
			want: map[string]string{
				"OAUTH2_PROXY_REDIRECT_URL":    "https://localhost:9443/oauth2/callback",
				"OAUTH2_PROXY_OIDC_ISSUER_URL": "https://localhost:9443/idp/",
				"OAUTH2_PROXY_LOGIN_URL":       "https://localhost:9443/idp/auth",
			},
			wantAbsent: []string{"OAUTH2_PROXY_REVERSE_PROXY"},
		},
		{
			name:             "relative redirect for additional FQDNs",
			endpoint:         &url.URL{Scheme: "https", Host: "konflux.example.com"},
			relativeRedirect: true,
			want: map[string]string{
				"OAUTH2_PROXY_REDIRECT_URL":    "/oauth2/callback",
				"OAUTH2_PROXY_REVERSE_PROXY":   "true",
				"OAUTH2_PROXY_OIDC_ISSUER_URL": "https://konflux.example.com/idp/",
				"OAUTH2_PROXY_LOGIN_URL":       "https://konflux.example.com/idp/auth",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			envVars := applyOption(WithOIDCURLs(tt.endpoint, tt.relativeRedirect))
			envMap := envVarsToMap(envVars)

			for key, wantValue := range tt.want {
				g.Expect(envMap[key]).To(Equal(wantValue), "env var %s", key)
			}
			for _, key := range tt.wantAbsent {
				g.Expect(envMap).NotTo(HaveKey(key), "env var %s", key)
			}
		})
	}
}

func TestWithInternalDexURLs(t *testing.T) {
	g := NewGomegaWithT(t)

	envVars := applyOption(WithInternalDexURLs())
	envMap := envVarsToMap(envVars)

	g.Expect(envMap["OAUTH2_PROXY_SKIP_OIDC_DISCOVERY"]).To(Equal("true"))
	g.Expect(envMap["OAUTH2_PROXY_REDEEM_URL"]).To(Equal("https://dex.konflux-ui.svc.cluster.local:9443/idp/token"))
	g.Expect(envMap["OAUTH2_PROXY_OIDC_JWKS_URL"]).To(Equal("https://dex.konflux-ui.svc.cluster.local:9443/idp/keys"))
}

func TestWithCookieConfig(t *testing.T) {
	g := NewGomegaWithT(t)

	envVars := applyOption(WithCookieConfig())
	envMap := envVarsToMap(envVars)

	g.Expect(envMap["OAUTH2_PROXY_COOKIE_SECURE"]).To(Equal("true"))
	g.Expect(envMap["OAUTH2_PROXY_COOKIE_NAME"]).To(Equal(SessionCookieName))
	g.Expect(envMap["OAUTH2_PROXY_COOKIE_SAMESITE"]).To(Equal("strict"))
	g.Expect(envMap["OAUTH2_PROXY_COOKIE_CSRF_SAMESITE"]).To(Equal("lax"))
}

func TestWithAuthSettings(t *testing.T) {
	g := NewGomegaWithT(t)

	envVars := applyOption(WithAuthSettings())
	envMap := envVarsToMap(envVars)

	g.Expect(envMap["OAUTH2_PROXY_EMAIL_DOMAINS"]).To(Equal("*"))
	g.Expect(envMap["OAUTH2_PROXY_SET_XAUTHREQUEST"]).To(Equal("true"))
	g.Expect(envMap["OAUTH2_PROXY_SKIP_JWT_BEARER_TOKENS"]).To(Equal("true"))
	g.Expect(envMap["OAUTH2_PROXY_BEARER_TOKEN_LOGIN_FALLBACK"]).To(Equal("false"))
	g.Expect(envMap["OAUTH2_PROXY_OIDC_EXTRA_AUDIENCES"]).To(Equal(dex.CLIClientID))
	g.Expect(envMap["OAUTH2_PROXY_SCOPE"]).To(Equal("openid email profile groups"))
}

func TestWithCABundle(t *testing.T) {
	g := NewGomegaWithT(t)

	c := &corev1.Container{}
	WithCABundle()(c, customization.DeploymentContext{})

	// Check environment variable
	envMap := envVarsToMap(c.Env)
	g.Expect(envMap["OAUTH2_PROXY_PROVIDER_CA_FILES"]).To(Equal(CABundleMountPath))

	// Check volume mount
	g.Expect(c.VolumeMounts).To(HaveLen(1))
	g.Expect(c.VolumeMounts[0].Name).To(Equal(CABundleVolumeName))
	g.Expect(c.VolumeMounts[0].MountPath).To(Equal(CABundleMountDir))
	g.Expect(c.VolumeMounts[0].MountPath).NotTo(
		Equal("/etc/ssl/certs"),
		"mount path should not replace system CA directory",
	)
	g.Expect(c.VolumeMounts[0].SubPath).To(Equal(""), "subPath should be empty to enable rotation")
	g.Expect(c.VolumeMounts[0].ReadOnly).To(BeTrue())
}

func TestWithAllowUnverifiedEmail(t *testing.T) {
	g := NewGomegaWithT(t)

	envVars := applyOption(WithAllowUnverifiedEmail())
	envMap := envVarsToMap(envVars)

	g.Expect(envMap["OAUTH2_PROXY_INSECURE_OIDC_ALLOW_UNVERIFIED_EMAIL"]).To(Equal("true"))
}

func TestWithWhitelistDomains(t *testing.T) {
	tests := []struct {
		name  string
		hosts []string
		want  string
	}{
		{
			name:  "single host with port",
			hosts: []string{"example.com:9443"},
			want:  "example.com:9443",
		},
		{
			name:  "single host without port",
			hosts: []string{"example.com"},
			want:  "example.com",
		},
		{
			name:  "multiple hosts",
			hosts: []string{"primary.example.com", "alias-a.example.com", "alias-b.example.com"},
			want:  "primary.example.com,alias-a.example.com,alias-b.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			envVars := applyOption(WithWhitelistDomains(tt.hosts...))
			envMap := envVarsToMap(envVars)

			g.Expect(envMap["OAUTH2_PROXY_WHITELIST_DOMAINS"]).To(Equal(tt.want))
		})
	}
}

func TestOptionsAreComposable(t *testing.T) {
	g := NewGomegaWithT(t)

	// Test that options can be composed together
	c := &corev1.Container{}
	ctx := customization.DeploymentContext{}

	// Apply multiple options
	endpoint := &url.URL{Scheme: "https", Host: "example.com:8443"}
	WithProvider()(c, ctx)
	WithOIDCURLs(endpoint, false)(c, ctx)
	WithCookieConfig()(c, ctx)

	envMap := envVarsToMap(c.Env)

	// Verify provider settings
	g.Expect(envMap["OAUTH2_PROXY_PROVIDER"]).To(Equal("oidc"))
	// Verify OIDC URLs with custom port
	g.Expect(envMap["OAUTH2_PROXY_REDIRECT_URL"]).To(Equal("https://example.com:8443/oauth2/callback"))
	// Verify cookie config
	g.Expect(envMap["OAUTH2_PROXY_COOKIE_SECURE"]).To(Equal("true"))
}
