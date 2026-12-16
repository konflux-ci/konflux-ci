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
	// CABundleMountDir is the directory where the CA bundle is mounted
	CABundleMountDir = "/etc/ssl/certs"
	// CABundleMountPath is the full path where the CA bundle file is located in the container
	// The file is projected into a directory mount to enable automatic rotation
	CABundleMountPath = CABundleMountDir + "/" + CABundleFilename
	// SessionCookieName is the oauth2-proxy session cookie (OAUTH2_PROXY_COOKIE_NAME).
	// The __Host- prefix requires Secure, Path=/, and no Domain attribute.
	SessionCookieName = "__Host-konflux-ci-cookie"
)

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

// WithOIDCIssuerURL configures the expected OIDC token issuer URL.
// This must match the Dex ConfigMap issuer (which follows dex.config.hostname
// when set) so oauth2-proxy accepts both browser ID tokens and CLI Bearer JWTs.
func WithOIDCIssuerURL(dexEndpoint *url.URL) customization.ContainerOption {
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_OIDC_ISSUER_URL", Value: dexEndpoint.JoinPath("/idp/").String()},
	)
}

// WithLoginURL configures the browser-facing OIDC authorization URL.
// It stays on the primary UI endpoint, where Caddy proxies /idp/* to Dex.
func WithLoginURL(uiEndpoint *url.URL) customization.ContainerOption {
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_LOGIN_URL", Value: uiEndpoint.JoinPath("/idp/auth").String()},
	)
}

// WithRedirectURL configures the oauth2-proxy callback URL on the UI endpoint.
// When relativeRedirect is true, OAUTH2_PROXY_REDIRECT_URL is set to the path-only
// callback and reverse-proxy mode is enabled so the callback host follows the
// request Host header (required when serving the UI on additional FQDNs).
func WithRedirectURL(uiEndpoint *url.URL, relativeRedirect bool) customization.ContainerOption {
	if relativeRedirect {
		return customization.WithEnv(
			corev1.EnvVar{Name: "OAUTH2_PROXY_REDIRECT_URL", Value: "/oauth2/callback"},
			corev1.EnvVar{Name: "OAUTH2_PROXY_REVERSE_PROXY", Value: "true"},
		)
	}
	return customization.WithEnv(
		corev1.EnvVar{Name: "OAUTH2_PROXY_REDIRECT_URL", Value: uiEndpoint.JoinPath("/oauth2/callback").String()},
	)
}

// WithOIDCURLs configures all external-facing OIDC URLs from a single endpoint.
// Use WithOIDCIssuerURL, WithLoginURL, and WithRedirectURL when the Dex issuer
// host differs from the UI host.
//
// Deprecated: Use WithOIDCIssuerURL, WithLoginURL, and WithRedirectURL instead.
func WithOIDCURLs(endpoint *url.URL, relativeRedirect bool) customization.ContainerOption {
	return func(c *corev1.Container, ctx customization.DeploymentContext) {
		WithRedirectURL(endpoint, relativeRedirect)(c, ctx)
		WithOIDCIssuerURL(endpoint)(c, ctx)
		WithLoginURL(endpoint)(c, ctx)
	}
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
