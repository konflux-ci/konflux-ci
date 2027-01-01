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

// Package oauth2proxy provides configuration options for the oauth2-proxy container.
// Configuration is done via environment variables as per:
// https://oauth2-proxy.github.io/oauth2-proxy/configuration/overview/#environment-variables
//
// Options are designed to be composable using the customization.ContainerOption pattern,
// allowing flexible configuration based on deployment needs.
package oauth2proxy

import (
	"net/url"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/konflux-ci/konflux-ci/operator/pkg/customization"
	"github.com/konflux-ci/konflux-ci/operator/pkg/dex"
)

const (
	// CABundleVolumeName is the name of the volume containing the CA bundle
	CABundleVolumeName = "ca-bundle"
	// CABundleSecretName is the name of the Secret containing the CA bundle
	CABundleSecretName = "oauth2-proxy-cert" //nolint:gosec // secret name, not a credential
	// CABundleSecretKey is the key in the Secret containing the CA certificate
	CABundleSecretKey = "ca.crt"
	// CABundleFilename is the filename used in the projected volume for the CA certificate
	CABundleFilename = "ca-bundle.crt"
	// CABundleMountDir is the dedicated directory where the CA bundle is mounted
	// (avoids replacing /etc/ssl/certs and hiding system root CAs).
	CABundleMountDir = "/etc/oauth2-proxy/ca"
	// CABundleMountPath is the full path where the CA bundle file is located in the container
	// The file is projected into a directory mount to enable automatic rotation
	CABundleMountPath = CABundleMountDir + "/" + CABundleFilename
	// SessionCookieName is the oauth2-proxy session cookie (OAUTH2_PROXY_COOKIE_NAME).
	// The __Host- prefix requires Secure, Path=/, and no Domain attribute.
	SessionCookieName = "__Host-konflux-ci-cookie"

	// MetricsContainerName is the container name for the UI metrics authenticator.
	MetricsContainerName = "oauth2-proxy-metrics"
	// MetricsClientID is the audience expected in UI metrics scraper tokens.
	MetricsClientID = "konflux-ui-proxy-metrics"
	// MetricsHTTPAddress is the metrics authenticator's loopback-only listener.
	MetricsHTTPAddress = "127.0.0.1:6001"
	// MetricsDefaultIssuerURL is used by direct overlay tests without an injected discovery result.
	MetricsDefaultIssuerURL = "https://kubernetes.default.svc"
	// MetricsJWKSURL is the API server's service-account signing keys endpoint.
	MetricsJWKSURL = "https://kubernetes.default.svc/openid/v1/jwks"
	// MetricsJWKSRelayURL is the loopback relay used by the metrics authenticator.
	MetricsJWKSRelayURL = "http://127.0.0.1:9444/openid/v1/jwks"
	// MetricsPlaceholderBaseURL is used only for the unused oauth2-proxy login flow URLs.
	MetricsPlaceholderBaseURL = "https://localhost"
	// MetricsClientSecretName is the Secret holding the metrics OIDC client secret.
	MetricsClientSecretName = "oauth2-proxy-metrics-client-secret" //nolint:gosec // resource name, not a credential
	// MetricsCookieSecretName is the Secret holding the metrics proxy cookie secret.
	MetricsCookieSecretName = "oauth2-proxy-metrics-cookie-secret" //nolint:gosec // resource name, not a credential
	// MetricsAllowedSubjectsConfigMapName is the ConfigMap containing the allowed subject.
	MetricsAllowedSubjectsConfigMapName = "oauth2-proxy-metrics-allowed-subject"
	// MetricsAllowedSubjectsDataKey is the ConfigMap key containing the allowed subject.
	MetricsAllowedSubjectsDataKey = "allowed-subject"
	// MetricsAllowedSubjectsVolumeName is the pod volume containing the subject file.
	MetricsAllowedSubjectsVolumeName = "oauth2-proxy-metrics-allowed-subject"
	// MetricsAllowedSubjectsMountPath is the metrics proxy's read-only subject-file directory.
	MetricsAllowedSubjectsMountPath = "/etc/oauth2-proxy-metrics"
	// MetricsAllowedSubjectsFilePath is the metrics proxy's subject allowlist file.
	MetricsAllowedSubjectsFilePath = MetricsAllowedSubjectsMountPath + "/" + MetricsAllowedSubjectsDataKey
	// MetricsCookieName is the session cookie name for metrics oauth2-proxy.
	MetricsCookieName = "__Host-konflux-ci-metrics-cookie"
)

//nolint:gosec // Environment variable name, not a credential.
const oidcRedirectURLEnv = "OAUTH2_PROXY_REDIRECT_URL"

var (
	// dexInternalURL is the internal Dex service URL used for token redemption and JWKS.
	dexInternalURL = &url.URL{
		Scheme: "https",
		Host:   "dex.konflux-ui.svc.cluster.local:9443",
	}
)

// --- Provider Configuration ---

// WithProvider configures the OIDC provider settings.
// Sets provider type, display name, client ID, HTTP address, skips the provider button,
// and sets the OIDC prompt to "login".
func WithProvider() customization.ContainerOption {
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_PROVIDER", Value: "oidc"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_PROVIDER_DISPLAY_NAME", Value: "Dex OIDC"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_CLIENT_ID", Value: dex.OAuth2ProxyClientID},
		corev1.EnvVar{Name: "OAUTH2_PROXY_HTTP_ADDRESS", Value: "127.0.0.1:6000"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_SKIP_PROVIDER_BUTTON", Value: "true"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_PROMPT", Value: "login"},
	)
}

// --- OIDC URL Configuration ---

// WithOIDCURLs configures the external-facing OIDC URLs based on the endpoint URL.
// These URLs are used by browsers to interact with the OIDC flow.
// When relativeRedirect is true, OAUTH2_PROXY_REDIRECT_URL is set to the path-only
// callback and reverse-proxy mode is enabled so the callback host follows the
// request Host header (required when serving the UI on additional FQDNs).
func WithOIDCURLs(endpoint *url.URL, relativeRedirect bool) customization.ContainerOption {
	env := []corev1.EnvVar{
		{Name: "OAUTH2_PROXY_OIDC_ISSUER_URL", Value: endpoint.JoinPath("/idp/").String()},
		{Name: "OAUTH2_PROXY_LOGIN_URL", Value: endpoint.JoinPath("/idp/auth").String()},
	}
	if relativeRedirect {
		env = append([]corev1.EnvVar{
			{Name: oidcRedirectURLEnv, Value: "/oauth2/callback"},
			{Name: "OAUTH2_PROXY_REVERSE_PROXY", Value: "true"},
		}, env...)
	} else {
		env = append([]corev1.EnvVar{
			{Name: oidcRedirectURLEnv, Value: endpoint.JoinPath("/oauth2/callback").String()},
		}, env...)
	}
	return customization.WithEnv(env...)
}

// WithInternalDexURLs configures the internal URLs for direct Dex communication.
// Uses cluster DNS to communicate with Dex for token redemption and JWKS.
func WithInternalDexURLs() customization.ContainerOption {
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_SKIP_OIDC_DISCOVERY", Value: "true"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_REDEEM_URL", Value: dexInternalURL.JoinPath("/idp/token").String()},
		corev1.EnvVar{Name: "OAUTH2_PROXY_OIDC_JWKS_URL", Value: dexInternalURL.JoinPath("/idp/keys").String()},
	)
}

// --- Cookie Configuration ---

// WithCookieConfig configures cookie settings for session management.
// The session cookie is Strict so a cross-site navigation does not send it.
// The login CSRF cookie stays Lax: oauth2-proxy copies the session SameSite
// when cookie-csrf-samesite is empty, and the identity-provider redirect back
// to /oauth2/callback is a cross-site GET that must still carry the CSRF cookie.
func WithCookieConfig() customization.ContainerOption {
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_COOKIE_SECURE", Value: "true"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_COOKIE_NAME", Value: SessionCookieName},
		corev1.EnvVar{Name: "OAUTH2_PROXY_COOKIE_SAMESITE", Value: "strict"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_COOKIE_CSRF_SAMESITE", Value: "lax"},
	)
}

// --- Authentication Settings ---

// WithAuthSettings configures authentication behavior.
// Sets email domain restrictions, X-Auth-Request header, JWT handling,
// registers the public CLI client as an extra accepted audience,
// and requests the "groups" scope so Dex includes group memberships in the ID token.
// An Authorization header that is not a verified Dex JWT is rejected. oauth2-proxy
// must not fall back to the session cookie in that case.
func WithAuthSettings() customization.ContainerOption {
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_EMAIL_DOMAINS", Value: "*"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_SET_XAUTHREQUEST", Value: "true"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_SKIP_JWT_BEARER_TOKENS", Value: "true"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_BEARER_TOKEN_LOGIN_FALLBACK", Value: "false"},
		corev1.EnvVar{Name: "OAUTH2_PROXY_OIDC_EXTRA_AUDIENCES", Value: dex.CLIClientID},
		corev1.EnvVar{Name: "OAUTH2_PROXY_SCOPE", Value: "openid email profile groups"},
	)
}

// --- TLS Configuration ---

// WithCABundle configures TLS to use a custom CA bundle for certificate verification.
// Adds the volume mount and environment variable for the CA bundle.
func WithCABundle() customization.ContainerOption {
	return func(c *corev1.Container, ctx customization.DeploymentContext) {
		// Add volume mount for CA bundle.
		// Mount to directory (not subPath) to enable automatic certificate rotation.
		// The projected volume ensures only ca.crt is accessible (not tls.key).
		customization.WithVolumeMounts(corev1.VolumeMount{
			Name:      CABundleVolumeName,
			MountPath: CABundleMountDir,
			ReadOnly:  true,
		})(c, ctx)
		// Set OAUTH2_PROXY_PROVIDER_CA_FILES to trust the CA for OIDC provider (Dex) connections.
		// Points to the specific file within the mounted directory.
		customization.WithEnv(
			corev1.EnvVar{Name: "OAUTH2_PROXY_PROVIDER_CA_FILES", Value: CABundleMountPath},
		)(c, ctx)
	}
}

// --- Email Verification ---

// WithAllowUnverifiedEmail configures oauth2-proxy to allow unverified emails.
// This is needed when using identity providers like OpenShift that may not return
// email verification information.
func WithAllowUnverifiedEmail() customization.ContainerOption {
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_INSECURE_OIDC_ALLOW_UNVERIFIED_EMAIL", Value: "true"},
	)
}

// --- Domain Whitelist ---

// WithWhitelistDomains configures the allowed redirect domains.
// Multiple hosts are joined with commas for OAUTH2_PROXY_WHITELIST_DOMAINS.
func WithWhitelistDomains(hosts ...string) customization.ContainerOption {
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_WHITELIST_DOMAINS", Value: strings.Join(hosts, ",")},
	)
}

// OIDCProviderConfig contains the service-account issuer from OIDC discovery.
type OIDCProviderConfig struct {
	IssuerURL string
}

// BuildMetricsOAuth2ProxyOptions configures the loopback-only oauth2-proxy used
// to authenticate UI metrics requests with Kubernetes service-account tokens.
func BuildMetricsOAuth2ProxyOptions(provider OIDCProviderConfig) []customization.ContainerOption {
	return []customization.ContainerOption{
		customization.WithEnv(
			corev1.EnvVar{Name: "OAUTH2_PROXY_PROVIDER", Value: "oidc"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_CLIENT_ID", Value: MetricsClientID},
			corev1.EnvVar{Name: "OAUTH2_PROXY_HTTP_ADDRESS", Value: MetricsHTTPAddress},
			corev1.EnvVar{Name: "OAUTH2_PROXY_SKIP_OIDC_DISCOVERY", Value: "true"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_OIDC_ISSUER_URL", Value: provider.IssuerURL},
			corev1.EnvVar{Name: "OAUTH2_PROXY_OIDC_JWKS_URL", Value: MetricsJWKSRelayURL},
			corev1.EnvVar{Name: "OAUTH2_PROXY_LOGIN_URL", Value: MetricsPlaceholderBaseURL + "/oauth2/start"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_REDEEM_URL", Value: MetricsPlaceholderBaseURL + "/oauth2/redeem"},
			corev1.EnvVar{Name: oidcRedirectURLEnv, Value: MetricsPlaceholderBaseURL + "/oauth2/callback"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_PROVIDER_CA_FILES", Value: "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_OIDC_EMAIL_CLAIM", Value: "sub"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_AUTHENTICATED_EMAILS_FILE", Value: MetricsAllowedSubjectsFilePath},
			corev1.EnvVar{Name: "OAUTH2_PROXY_SKIP_JWT_BEARER_TOKENS", Value: "true"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_BEARER_TOKEN_LOGIN_FALLBACK", Value: "false"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_COOKIE_SECURE", Value: "true"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_COOKIE_NAME", Value: MetricsCookieName},
			corev1.EnvVar{
				Name: "OAUTH2_PROXY_CLIENT_SECRET",
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: MetricsClientSecretName},
					Key:                  "client-secret",
				}},
			},
			corev1.EnvVar{
				Name: "OAUTH2_PROXY_COOKIE_SECRET",
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: MetricsCookieSecretName},
					Key:                  "cookie-secret",
				}},
			},
		),
	}
}
