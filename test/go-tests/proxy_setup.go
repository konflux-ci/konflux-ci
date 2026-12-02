package go_tests

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	konfluxCRName                 = "konflux"
	defaultProxyTenantNamespace   = "default-tenant"
	konfluxReadyWaitTimeout       = 5 * time.Minute
	konfluxHealthWaitTimeout      = 5 * time.Minute
	konfluxReadyPollInterval      = 2 * time.Second
	proxyHTTPRequestTimeout       = 30 * time.Second
	proxyAPITransientRetryTimeout = 2 * time.Minute
)

var (
	proxyBase                *url.URL
	proxyHome                string
	tokenURL                 string
	proxyHTTPClient          *http.Client
	proxyWebSocketHTTPClient *http.Client
	proxyClient              crclient.Client

	proxyEndpointsCfg *konfluxv1alpha1.ProxyEndpointsSpec
)

var _ = BeforeSuite(func() {
	var err error
	proxyClient, err = NewClient()
	Expect(err).NotTo(HaveOccurred())
	Expect(proxyClient).NotTo(BeNil())

	wsTransport := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	proxyHTTPClient = &http.Client{
		Timeout:   proxyHTTPRequestTimeout,
		Transport: wsTransport,
	}
	proxyWebSocketHTTPClient = &http.Client{Transport: wsTransport}

	ctx := context.Background()

	Eventually(func(g Gomega) {
		konflux := &konfluxv1alpha1.Konflux{}
		getErr := proxyClient.Get(ctx, crclient.ObjectKey{Name: konfluxCRName}, konflux)
		g.Expect(getErr).NotTo(HaveOccurred())

		if proxyWaitUIOnly() {
			g.Expect(konfluxUIReady(konflux)).To(BeTrue(), konfluxUIReadyMessage(konflux))
		} else {
			g.Expect(konflux.IsReady()).To(BeTrue(), konflux.ReadyConditionMessage())
		}

		baseURL := strings.TrimSpace(os.Getenv("KONFLUX_PROXY_URL"))
		if baseURL == "" {
			baseURL = konflux.Status.UIURL
			g.Expect(baseURL).NotTo(BeEmpty(), "expected konflux/konflux status.uiURL to be set")
		}
		g.Expect(setProxyBase(baseURL)).NotTo(HaveOccurred())
	}).WithTimeout(konfluxReadyWaitTimeout).WithPolling(konfluxReadyPollInterval).Should(Succeed())

	Eventually(func(g Gomega) {
		resp, doErr := proxyHTTPClient.Get(proxyURL("/health"))
		g.Expect(doErr).NotTo(HaveOccurred())
		defer resp.Body.Close()
		g.Expect(resp.StatusCode).To(Equal(http.StatusOK))
	}).WithTimeout(konfluxHealthWaitTimeout).WithPolling(konfluxReadyPollInterval).Should(Succeed())

	if isProxyOpenShiftAuth() {
		if _, ok := proxyIDTokenFromEnv(""); !ok {
			token, oauthErr := obtainOpenShiftProxyIDToken(ctx, proxyHTTPClient, proxyClient, proxyHome)
			Expect(oauthErr).NotTo(HaveOccurred())
			setProxyOpenShiftIDToken(token)
			logProxyAuthMethod(proxyAuthMethodOpenShiftOAuth)
		}
	}

	konflux := &konfluxv1alpha1.Konflux{}
	Expect(proxyClient.Get(ctx, crclient.ObjectKey{Name: konfluxCRName}, konflux)).To(Succeed())
	proxyEndpointsCfg = resolveEndpoints(konflux)

	setupEndpoints(ctx, proxyClient, proxyEndpointsCfg)
})

var _ = AfterSuite(func() {
	if proxyClient != nil {
		cleanupEchoServers(context.Background(), proxyClient)
	}
})

// proxyWaitUIOnly reports whether BeforeSuite should wait only for ui.Ready.
// Set KONFLUX_PROXY_WAIT_UI_ONLY to 1, true, or yes.
func proxyWaitUIOnly() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("KONFLUX_PROXY_WAIT_UI_ONLY")))
	return v == "1" || v == "true" || v == "yes"
}

// konfluxUIReady reports whether status condition ui.Ready is True.
func konfluxUIReady(konflux *konfluxv1alpha1.Konflux) bool {
	cond := apimeta.FindStatusCondition(konflux.Status.Conditions, "ui.Ready")
	return cond != nil && cond.Status == metav1.ConditionTrue
}

// konfluxUIReadyMessage formats the ui.Ready condition for a failed wait.
func konfluxUIReadyMessage(konflux *konfluxv1alpha1.Konflux) string {
	cond := apimeta.FindStatusCondition(konflux.Status.Conditions, "ui.Ready")
	if cond == nil {
		return "konflux ui.Ready condition not found in status"
	}
	return fmt.Sprintf("konflux ui.Ready=%s reason=%s message=%s", cond.Status, cond.Reason, cond.Message)
}

// setProxyBase stores the UI origin used to build request URLs. raw must be https with a host.
func setProxyBase(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("proxy base URL must include scheme and host: %q", raw)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("proxy base URL must use https scheme: %q", raw)
	}
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	proxyBase = u
	proxyHome = proxyBase.String()
	tokenURL = proxyURL("/idp/token")
	return nil
}

// proxyTenantNamespace returns KONFLUX_PROXY_TEST_NAMESPACE, or default-tenant.
func proxyTenantNamespace() string {
	if ns := strings.TrimSpace(os.Getenv("KONFLUX_PROXY_TEST_NAMESPACE")); ns != "" {
		return ns
	}
	if prefix := strings.TrimSpace(os.Getenv("KONFLUX_NAMESPACE_PREFIX")); prefix != "" {
		return prefix + defaultProxyTenantNamespace
	}
	return defaultProxyTenantNamespace
}

// proxyCoreV1Path returns a namespaced core/v1 API path under the test tenant.
func proxyCoreV1Path(resource string) string {
	ns := proxyTenantNamespace()
	return fmt.Sprintf("/api/k8s/api/v1/namespaces/%s/%s", ns, resource)
}

// proxyUnauthenticatedNSPath returns the legacy unauthenticated proxy path shape.
func proxyUnauthenticatedNSPath(resource string) string {
	ns := proxyTenantNamespace()
	return fmt.Sprintf("/api/k8s/ns/%s/api/v1/namespaces/%s/%s", ns, ns, resource)
}

// proxyAppStudioPath returns a namespaced appstudio API path under the test tenant.
func proxyAppStudioPath(resource string) string {
	ns := proxyTenantNamespace()
	return fmt.Sprintf("/api/k8s/apis/appstudio.redhat.com/v1alpha1/namespaces/%s/%s", ns, resource)
}

// proxyUnauthenticatedAppStudioPath returns the legacy unauthenticated appstudio proxy path.
func proxyUnauthenticatedAppStudioPath(resource string) string {
	ns := proxyTenantNamespace()
	return fmt.Sprintf("/api/k8s/ns/%s/apis/appstudio.redhat.com/v1alpha1/namespaces/%s/%s", ns, ns, resource)
}

// proxyTektonPath returns a namespaced tekton.dev API path under the test tenant.
func proxyTektonPath(resource string) string {
	ns := proxyTenantNamespace()
	return fmt.Sprintf("/api/k8s/apis/tekton.dev/v1/namespaces/%s/%s", ns, resource)
}

// proxyTektonWSPath returns the WebSocket route for tekton.dev resources (/wss/k8s/* in Caddy).
func proxyTektonWSPath(resource string) string {
	ns := proxyTenantNamespace()
	return fmt.Sprintf("/wss/k8s/apis/tekton.dev/v1/namespaces/%s/%s", ns, resource)
}

// proxySecretsListExpectedStatus is the expected HTTP status for listing secrets in the
// test tenant. default-tenant grants maintainer only → 403. Legacy user-ns* demo
// fixtures bind admin → 200.
//
// OpenShift CI authenticates as kubeadmin, but the proxy only impersonates the user
// plus system:authenticated (see #10123). Privileged groups such as system:masters are
// not forwarded, so kubeadmin does not retain cluster-admin through the proxy and
// secrets list follows the same tenant RBAC as Dex.
func proxySecretsListExpectedStatus() int {
	tenantNamespace := proxyTenantNamespace()
	if prefix := strings.TrimSpace(os.Getenv("KONFLUX_NAMESPACE_PREFIX")); prefix != "" {
		tenantNamespace = strings.TrimPrefix(tenantNamespace, prefix)
	}
	if tenantNamespace == defaultProxyTenantNamespace {
		return http.StatusForbidden
	}
	return http.StatusOK
}

// expectProxyHTTPStatus asserts the response status without dumping bodies that may
// contain cluster secrets (Prow log censorship).
func expectProxyHTTPStatus(resp *http.Response, body []byte, expected int, path string) {
	GinkgoHelper()
	if resp.StatusCode == expected {
		return
	}
	Expect(resp.StatusCode).To(Equal(expected), proxyHTTPStatusMismatch(resp, body, expected, path))
}

// proxyHTTPStatusMismatch formats an unexpected status. Bodies for secret paths are omitted.
func proxyHTTPStatusMismatch(resp *http.Response, body []byte, expected int, path string) string {
	if strings.Contains(path, "/secrets") {
		return fmt.Sprintf("%s: expected %d, got %d (%d bytes, body omitted)", path, expected, resp.StatusCode, len(body))
	}
	snippet := strings.TrimSpace(string(body))
	if len(snippet) > 240 {
		snippet = snippet[:240] + "..."
	}
	return fmt.Sprintf("%s: expected %d, got %d: %s", path, expected, resp.StatusCode, snippet)
}

// proxyTransientHTTPStatus reports API responses that should be retried (429 and 503).
func proxyTransientHTTPStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable
}

// proxyDrainResponseBody discards and closes resp.Body so the connection can be reused.
func proxyDrainResponseBody(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// expectProxyGET GETs path, lets set mutate the request, and retries transient statuses.
func expectProxyGET(path string, set func(*http.Request), expected int) {
	GinkgoHelper()
	expectProxyGETSecret(path, path, "", set, expected)
}

// expectProxyGETSecret sends requestPath and reports reportPath. secret is removed
// from assertion failures so a live token in the query string is not printed.
func expectProxyGETSecret(requestPath, reportPath, secret string, set func(*http.Request), expected int) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		req, err := http.NewRequest(http.MethodGet, proxyURL(requestPath), nil)
		g.Expect(redactErr(err, secret)).NotTo(HaveOccurred())
		if set != nil {
			set(req)
		}

		resp, err := proxyHTTPClient.Do(req)
		g.Expect(redactErr(err, secret)).NotTo(HaveOccurred())
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		g.Expect(redactErr(err, secret)).NotTo(HaveOccurred())

		if proxyTransientHTTPStatus(resp.StatusCode) {
			g.Expect(resp.StatusCode).To(Equal(expected),
				fmt.Sprintf("%s: transient HTTP %d, retrying", reportPath, resp.StatusCode))
			return
		}
		msg := redactSecrets(proxyHTTPStatusMismatch(resp, body, expected, reportPath), secret)
		g.Expect(resp.StatusCode).To(Equal(expected), msg)
	}).WithTimeout(proxyAPITransientRetryTimeout).WithPolling(konfluxReadyPollInterval).Should(Succeed())
}

// expectProxyWebSocketStatus dials wsPath and expects the upgrade to fail with expected.
// Transient upgrade responses are retried.
func expectProxyWebSocketStatus(wsPath string, header http.Header, expected int) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		ctx, cancel := context.WithTimeout(context.Background(), proxyHTTPRequestTimeout)
		defer cancel()

		conn, resp, err := websocket.Dial(ctx, proxyWebSocketURL(wsPath), &websocket.DialOptions{
			HTTPClient:   proxyWebSocketHTTPClient,
			Subprotocols: []string{"base64.binary.k8s.io"},
			HTTPHeader:   header,
		})
		if resp != nil && proxyTransientHTTPStatus(resp.StatusCode) {
			proxyDrainResponseBody(resp)
			g.Expect(resp.StatusCode).To(Equal(expected),
				fmt.Sprintf("%s: transient HTTP %d on WebSocket upgrade, retrying", wsPath, resp.StatusCode))
			return
		}
		if conn != nil {
			_ = conn.Close(websocket.StatusNormalClosure, "test complete")
		}
		g.Expect(err).To(HaveOccurred())
		g.Expect(resp).NotTo(BeNil())
		if resp != nil {
			g.Expect(resp.StatusCode).To(Equal(expected))
			proxyDrainResponseBody(resp)
		}
	}).WithTimeout(proxyAPITransientRetryTimeout).WithPolling(konfluxReadyPollInterval).Should(Succeed())
}

// redactErr replaces secret in err so a failure does not print a live token.
func redactErr(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	return fmt.Errorf("%s", redactSecrets(err.Error(), secret))
}

// redactSecrets replaces secret and its query-escaped form with REDACTED.
func redactSecrets(s, secret string) string {
	if secret == "" {
		return s
	}
	s = strings.ReplaceAll(s, secret, "REDACTED")
	return strings.ReplaceAll(s, url.QueryEscape(secret), "REDACTED")
}

// expectProxyGETWithBearer GETs a proxied Kubernetes API path with retries on transient
// API server responses (e.g. 429 storage is (re)initializing right after CRD install).
func expectProxyGETWithBearer(path, token string, expected int) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		req, err := http.NewRequest(http.MethodGet, proxyURL(path), nil)
		g.Expect(err).NotTo(HaveOccurred())
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := proxyHTTPClient.Do(req)
		g.Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		g.Expect(err).NotTo(HaveOccurred())

		if proxyTransientHTTPStatus(resp.StatusCode) {
			g.Expect(resp.StatusCode).To(Equal(expected),
				fmt.Sprintf("%s: transient HTTP %d, retrying", path, resp.StatusCode))
			return
		}
		g.Expect(resp.StatusCode).To(Equal(expected), proxyHTTPStatusMismatch(resp, body, expected, path))
	}).WithTimeout(proxyAPITransientRetryTimeout).WithPolling(konfluxReadyPollInterval).Should(Succeed())
}

// expectProxyWebSocketDialWithBearer dials a proxied /wss/k8s/ endpoint with retries on
// transient API server responses during the WebSocket upgrade (e.g. HTTP 429).
func expectProxyWebSocketDialWithBearer(wsPath, token string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		ctx, cancel := context.WithTimeout(context.Background(), proxyHTTPRequestTimeout)
		defer cancel()

		conn, resp, err := websocket.Dial(ctx, proxyWebSocketURL(wsPath), &websocket.DialOptions{
			HTTPClient:   proxyWebSocketHTTPClient,
			Subprotocols: []string{"base64.binary.k8s.io"},
			HTTPHeader: http.Header{
				"Authorization": []string{"Bearer " + token},
				"Origin":        []string{proxyHome},
			},
		})

		if resp != nil && proxyTransientHTTPStatus(resp.StatusCode) {
			proxyDrainResponseBody(resp)
			g.Expect(resp.StatusCode).To(Equal(http.StatusSwitchingProtocols),
				fmt.Sprintf("%s: transient HTTP %d on WebSocket upgrade, retrying", wsPath, resp.StatusCode))
			return
		}
		if err != nil || conn == nil || resp == nil || resp.StatusCode != http.StatusSwitchingProtocols {
			proxyDrainResponseBody(resp)
		}
		g.Expect(err).NotTo(HaveOccurred(), "WebSocket connection should be established")
		if resp != nil {
			g.Expect(resp.StatusCode).To(Equal(http.StatusSwitchingProtocols))
		}
		g.Expect(conn).NotTo(BeNil())
		_ = conn.Close(websocket.StatusNormalClosure, "test complete")
	}).WithTimeout(proxyAPITransientRetryTimeout).WithPolling(konfluxReadyPollInterval).Should(Succeed())
}

// proxyURL returns the absolute UI URL for path. An empty path is the UI origin.
func proxyURL(path string) string {
	if path == "" {
		return proxyBase.String()
	}
	return proxyBase.ResolveReference(mustParseProxyPath(path)).String()
}

// proxyWebSocketURL returns path on the UI origin with the wss scheme.
func proxyWebSocketURL(path string) string {
	wsBase := *proxyBase
	wsBase.Scheme = "wss"
	return wsBase.ResolveReference(mustParseProxyPath(path)).String()
}

// mustParseProxyPath parses path as a URL reference. An invalid path stops the test process.
func mustParseProxyPath(path string) *url.URL {
	ref, err := url.Parse(path)
	if err != nil {
		panic(fmt.Sprintf("invalid proxy path %q: %v", path, err))
	}
	return ref
}
