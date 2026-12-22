package go_tests

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Label for CR-mutating KubeArchive dedicated-CA specs. Opt-in via
	// KONFLUX_PROXY_TEST_KUBEARCHIVE_CA=true (GHA Kind e2e sets this). Off by
	// default so Tekton Kind (operator not live during tests) does not run it.
	proxyKubeArchiveCALabel = "proxy-kubearchive-ca"
	// Sub-label for the konflux-e2e sample CA assertion. Included whenever the
	// suite label is; exclude with
	// -ginkgo.label-filter='proxy-kubearchive-ca && !proxy-kubearchive-ca-sample'
	// to run only the mutating fallback / wrong-CA specs.
	proxyKubeArchiveCASampleLabel = "proxy-kubearchive-ca-sample"

	envProxyTestKubeArchiveCA = "KONFLUX_PROXY_TEST_KUBEARCHIVE_CA"

	// GenerateName prefix so each run owns a unique Secret and cleanup cannot
	// delete a fixture another process created under a fixed name.
	kubeArchiveCASecretNamePrefix = "e2e-kubearchive-ca-"
	kubeArchiveCASecretKey        = "ca.crt"
	kubeArchiveCAConfigMapName    = "kubearchive-ca-bundle"
	kubeArchiveCAConfigMapKey     = "ca-bundle.crt"
	kubeArchiveCAHashAnnotation   = "konflux.konflux-ci.dev/kubearchive-ca-hash"
	kubeArchiveCAPathEnv          = "KUBEARCHIVE_CA_PATH"
	kubeArchiveCAPath             = "/mnt/kubearchive-ca/ca-bundle.crt"
	// Match operator kite CA wiring (konfluxui_controller.go).
	kiteCAHashAnnotation = "konflux.konflux-ci.dev/kite-ca-hash"
	kiteCAPathEnv        = "KITE_CA_PATH"
	kiteCAPath           = "/mnt/kite-ca/ca-bundle.crt"
	// konflux-e2e.yaml kite/KA caBundleSecretRef (Kind verified TLS).
	e2eSampleCABundleNamespace   = "cert-manager"
	e2eSampleCABundleName        = "konflux-ca-secret"
	e2eSampleCABundleKey         = "ca.crt"
	proxyDeploymentName          = "proxy"
	generateProxyConfigContainer = "generate-proxy-config"
	// generate-proxy-config.sh log lines for the KubeArchive trust selection.
	// reverse-proxy is distroless (no cat/ls), so e2e asserts via init logs.
	kubeArchiveTLSLogDisabled  = "kubearchive TLS: verification disabled (no configured CA bundle or service CA)"
	kubeArchiveTLSLogDedicated = "kubearchive TLS: cert-manager CA"
	// Success line is a prefix of the missing-bundle error; assert both.
	kiteTLSLogDedicated          = "kite TLS: configured CA bundle"
	kiteTLSLogMissing            = "kite TLS: configured CA bundle is missing or empty"
	kubeArchiveCARolloutTimeout  = 5 * time.Minute
	kubeArchiveCARolloutInterval = 2 * time.Second
	// Per-attempt bound so a hung kubectl logs cannot outlive Eventually.
	kubeArchiveCALogFetchTimeout = 15 * time.Second
)

// proxyKubeArchiveCATestsEnabled reports whether KubeArchive dedicated-CA specs
// should run. Opt-in only: set KONFLUX_PROXY_TEST_KUBEARCHIVE_CA=true (GHA Kind
// e2e). Default off — Tekton Kind has no live UI reconciler during tests, so
// caBundleSecretRef patches would hang waiting for kubearchive-ca-bundle.
func proxyKubeArchiveCATestsEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(envProxyTestKubeArchiveCA)), "true")
}

// mintProxyTestCAPEM returns a PEM-encoded self-signed CA certificate.
// The UI controller rejects bundles that are not IsCA.
func mintProxyTestCAPEM() ([]byte, error) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

func ensureKubeArchiveEndpoint(konflux *konfluxv1alpha1.Konflux) {
	if konflux.Spec.KonfluxUI == nil {
		konflux.Spec.KonfluxUI = &konfluxv1alpha1.KonfluxUIConfig{}
	}
	if konflux.Spec.KonfluxUI.Spec == nil {
		konflux.Spec.KonfluxUI.Spec = &konfluxv1alpha1.KonfluxUIConfigSpec{}
	}
	if konflux.Spec.KonfluxUI.Spec.Proxy == nil {
		proxy := konflux.Spec.KonfluxUI.Spec.GetProxy()
		konflux.Spec.KonfluxUI.Spec.Proxy = &proxy
	}
	proxy := konflux.Spec.KonfluxUI.Spec.Proxy
	if proxy.Endpoints == nil {
		proxy.Endpoints = &konfluxv1alpha1.ProxyEndpointsSpec{}
	}
	if proxy.Endpoints.KubeArchive == nil {
		proxy.Endpoints.KubeArchive = &konfluxv1alpha1.KubeArchiveEndpointSpec{}
	}
}

func initContainerEnvValue(deployment *appsv1.Deployment, containerName, envName string) (string, bool) {
	container := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, containerName)
	if container == nil {
		return "", false
	}
	for _, env := range container.Env {
		if env.Name == envName {
			return env.Value, true
		}
	}
	return "", false
}

// kubectlProxyInitLogs returns logs from the generate-proxy-config init container
// on the current proxy Deployment pod. Each call is bounded so a stalled kubectl
// cannot block an Eventually poll past kubeArchiveCALogFetchTimeout.
func kubectlProxyInitLogs(ctx context.Context, namespace string) (string, error) {
	cli, err := lookPathKubectl()
	if err != nil {
		return "", err
	}
	attemptCtx, cancel := context.WithTimeout(ctx, kubeArchiveCALogFetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(attemptCtx, cli, "logs", "-n", namespace,
		"deploy/"+proxyDeploymentName, "-c", generateProxyConfigContainer)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func lookPathKubectl() (string, error) {
	if p, err := exec.LookPath("kubectl"); err == nil {
		return p, nil
	}
	if p, err := exec.LookPath("oc"); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("kubectl or oc not found in PATH")
}

// kubeArchiveCABundleSecretRefClearPatch removes caBundleSecretRef via merge-patch
// null so omitempty does not leave a stale value on the CR.
func kubeArchiveCABundleSecretRefClearPatch() []byte {
	return []byte(`{"spec":{"ui":{"spec":{"proxy":{"endpoints":{"kubearchive":{"caBundleSecretRef":null}}}}}}}`)
}

// kubeArchiveCARestoreState is the dedicated-CA selection to wait for after a
// CR restore. Path/hash *presence* is not enough when switching between two
// dedicated CAs (e2e sample → minted test CA → sample): those keys stay set
// while the proxy still trusts the wrong bundle.
type kubeArchiveCARestoreState struct {
	hash   string
	cmData string
}

func captureKubeArchiveCARestoreState(ctx context.Context, uiNamespace string, ref *konfluxv1alpha1.CABundleSecretReference) kubeArchiveCARestoreState {
	var state kubeArchiveCARestoreState
	if ref == nil {
		return state
	}
	deployment := &appsv1.Deployment{}
	Expect(proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: proxyDeploymentName}, deployment)).To(Succeed())
	state.hash = deployment.Spec.Template.Annotations[kubeArchiveCAHashAnnotation]
	Expect(state.hash).NotTo(BeEmpty(),
		"expected %s on proxy before mutating caBundleSecretRef", kubeArchiveCAHashAnnotation)

	cm := &corev1.ConfigMap{}
	err := proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: kubeArchiveCAConfigMapName}, cm)
	Expect(err).NotTo(HaveOccurred(), "expected published %s before mutating caBundleSecretRef", kubeArchiveCAConfigMapName)
	state.cmData = cm.Data[kubeArchiveCAConfigMapKey]
	Expect(state.cmData).NotTo(BeEmpty())
	return state
}

// waitForKubeArchiveCARestored waits until the proxy Deployment (and published
// ConfigMap) match the pre-mutation dedicated CA and the rollout has finished,
// not merely that a CA path is set or some replica is Available.
func waitForKubeArchiveCARestored(ctx context.Context, uiNamespace string, ref *konfluxv1alpha1.CABundleSecretReference, state kubeArchiveCARestoreState) {
	By("waiting for proxy CA selection to match the restored CR")
	Eventually(func(g Gomega) {
		deployment := &appsv1.Deployment{}
		g.Expect(proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: proxyDeploymentName}, deployment)).To(Succeed())
		path, hasPath := initContainerEnvValue(deployment, generateProxyConfigContainer, kubeArchiveCAPathEnv)
		if ref == nil {
			g.Expect(hasPath).To(BeFalse())
			g.Expect(deployment.Spec.Template.Annotations).NotTo(HaveKey(kubeArchiveCAHashAnnotation))
			assertDeploymentRolledOut(g, deployment)
			return
		}
		g.Expect(hasPath).To(BeTrue())
		g.Expect(path).To(Equal(kubeArchiveCAPath))
		g.Expect(deployment.Spec.Template.Annotations).To(HaveKeyWithValue(kubeArchiveCAHashAnnotation, state.hash))

		cm := &corev1.ConfigMap{}
		g.Expect(proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: kubeArchiveCAConfigMapName}, cm)).To(Succeed())
		g.Expect(cm.Data[kubeArchiveCAConfigMapKey]).To(Equal(state.cmData))
		assertDeploymentRolledOut(g, deployment)
	}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())
}

// waitForKubeArchiveCABundle waits until the proxy trusts caPEM (ConfigMap + a
// hash distinct from previousHash) and the Deployment rollout for that template
// has finished, so traffic is not still served by pods on the previous CA.
func waitForKubeArchiveCABundle(ctx context.Context, uiNamespace, caPEM, previousHash string) {
	By("waiting for the proxy to trust the temporary CA bundle")
	Eventually(func(g Gomega) {
		cm := &corev1.ConfigMap{}
		g.Expect(proxyClient.Get(ctx, client.ObjectKey{
			Namespace: uiNamespace,
			Name:      kubeArchiveCAConfigMapName,
		}, cm)).To(Succeed())
		g.Expect(cm.Data[kubeArchiveCAConfigMapKey]).To(Equal(caPEM))

		deployment := &appsv1.Deployment{}
		g.Expect(proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: proxyDeploymentName}, deployment)).To(Succeed())
		path, ok := initContainerEnvValue(deployment, generateProxyConfigContainer, kubeArchiveCAPathEnv)
		g.Expect(ok).To(BeTrue())
		g.Expect(path).To(Equal(kubeArchiveCAPath))
		hash := deployment.Spec.Template.Annotations[kubeArchiveCAHashAnnotation]
		g.Expect(hash).NotTo(BeEmpty())
		if previousHash != "" {
			g.Expect(hash).NotTo(Equal(previousHash),
				"expected proxy CA hash to change after swapping caBundleSecretRef")
		}
		assertDeploymentRolledOut(g, deployment)
	}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())

	Eventually(func(g Gomega) {
		logs, err := kubectlProxyInitLogs(ctx, uiNamespace)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(logs).To(ContainSubstring(kubeArchiveTLSLogDedicated))
		g.Expect(logs).NotTo(ContainSubstring(kubeArchiveTLSLogDisabled))
	}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())
}

func restoreKubeArchiveCABundleRef(
	ctx context.Context,
	uiNamespace string,
	originalEnabled bool,
	originalRef *konfluxv1alpha1.CABundleSecretReference,
	state kubeArchiveCARestoreState,
) {
	By("restoring original KubeArchive CA fields on the Konflux CR")
	current := &konfluxv1alpha1.Konflux{}
	Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, current)).To(Succeed())
	restoreBase := current.DeepCopy()
	ensureKubeArchiveEndpoint(current)
	current.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.Enabled = originalEnabled
	if originalRef == nil {
		Expect(proxyClient.Patch(ctx,
			&konfluxv1alpha1.Konflux{ObjectMeta: metav1.ObjectMeta{Name: konfluxCRName}},
			client.RawPatch(types.MergePatchType, kubeArchiveCABundleSecretRefClearPatch()),
		)).To(Succeed())
		Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, current)).To(Succeed())
		enabledBase := current.DeepCopy()
		ensureKubeArchiveEndpoint(current)
		current.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.Enabled = originalEnabled
		Expect(proxyClient.Patch(ctx, current, client.MergeFrom(enabledBase))).To(Succeed())
	} else {
		copied := *originalRef
		current.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef = &copied
		Expect(proxyClient.Patch(ctx, current, client.MergeFrom(restoreBase))).To(Succeed())
	}
	waitForKubeArchiveCARestored(ctx, uiNamespace, originalRef, state)
}

// assertDeploymentRolledOut requires the Deployment controller to have observed the
// current generation and for all replicas to be updated and available.
func assertDeploymentRolledOut(g Gomega, dep *appsv1.Deployment) {
	replicas := int32(1)
	if dep.Spec.Replicas != nil {
		replicas = *dep.Spec.Replicas
	}
	g.Expect(dep.Status.ObservedGeneration).To(BeNumerically(">=", dep.Generation),
		"%s/%s observedGeneration", dep.Namespace, dep.Name)
	g.Expect(dep.Status.UpdatedReplicas).To(Equal(replicas),
		"%s/%s updatedReplicas", dep.Namespace, dep.Name)
	g.Expect(dep.Status.AvailableReplicas).To(Equal(replicas),
		"%s/%s availableReplicas", dep.Namespace, dep.Name)
	g.Expect(dep.Status.UnavailableReplicas).To(BeZero(),
		"%s/%s unavailableReplicas", dep.Namespace, dep.Name)
}

// proxyGETStatusBearer returns the HTTP status for an authenticated proxy GET.
func proxyGETStatusBearer(path, token string) (int, string, error) {
	request, err := http.NewRequest(http.MethodGet, proxyURL(path), nil)
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := proxyHTTPClient.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, "", err
	}
	return response.StatusCode, string(body), nil
}
