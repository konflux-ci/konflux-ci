package go_tests

import (
	"context"
	"net/http"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
)

func TestProxyKubeArchiveCATestsEnabled(t *testing.T) {
	g := NewWithT(t)

	t.Setenv(envProxyTestKubeArchiveCA, "")
	g.Expect(proxyKubeArchiveCATestsEnabled()).To(BeFalse(), "expected disabled by default")

	t.Setenv(envProxyTestKubeArchiveCA, "true")
	g.Expect(proxyKubeArchiveCATestsEnabled()).To(BeTrue(), "expected enabled when KONFLUX_PROXY_TEST_KUBEARCHIVE_CA=true")

	t.Setenv(envProxyTestKubeArchiveCA, " True ")
	g.Expect(proxyKubeArchiveCATestsEnabled()).To(BeTrue(), "expected enabled when KONFLUX_PROXY_TEST_KUBEARCHIVE_CA is case-insensitive true")

	t.Setenv(envProxyTestKubeArchiveCA, "false")
	g.Expect(proxyKubeArchiveCATestsEnabled()).To(BeFalse(), "expected disabled when KONFLUX_PROXY_TEST_KUBEARCHIVE_CA=false")
}

func TestMintProxyTestCAPEM(t *testing.T) {
	g := NewWithT(t)
	pemBytes, err := mintProxyTestCAPEM()
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(string(pemBytes)).To(ContainSubstring("BEGIN CERTIFICATE"))
}

// proxy-kubearchive-ca marks CR-mutating dedicated-CA specs. Opt-in via
// KONFLUX_PROXY_TEST_KUBEARCHIVE_CA=true (set in GHA Kind e2e).
var _ = Describe("Proxy KubeArchive dedicated CA", Label(proxyKubeArchiveCALabel), Ordered, func() {
	var (
		uiNamespace string
		caPEM       []byte
	)

	BeforeAll(func() {
		if !proxyKubeArchiveCATestsEnabled() {
			Skip("KubeArchive dedicated-CA specs require KONFLUX_PROXY_TEST_KUBEARCHIVE_CA=true")
		}
		if epModes.KubeArchive == modeSkip {
			Skip("KubeArchive endpoint not enabled in Konflux CR")
		}
		Expect(proxyClient).NotTo(BeNil(), "proxy client must be set by BeforeSuite")
		uiNamespace = uiNamespaceForProxyTests()
	})

	It("uses the e2e sample konflux-ca bundle for KubeArchive on Kind",
		Label(proxyKubeArchiveCASampleLabel), func(ctx context.Context) {
			// Requires konflux-e2e.yaml caBundleSecretRef. Opt out of this It (keep
			// fallback / wrong-CA) with:
			// -ginkgo.label-filter='proxy-kubearchive-ca && !proxy-kubearchive-ca-sample'
			By("checking Konflux CR still points at the e2e sample CA")
			konflux := &konfluxv1alpha1.Konflux{}
			Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, konflux)).To(Succeed())
			ensureKubeArchiveEndpoint(konflux)
			ref := konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef
			Expect(ref).NotTo(BeNil(), "expected konflux-e2e.yaml kubearchive.caBundleSecretRef")
			Expect(ref.Namespace).To(Equal(e2eSampleCABundleNamespace))
			Expect(ref.Name).To(Equal(e2eSampleCABundleName))
			Expect(ref.Key).To(Equal(e2eSampleCABundleKey))

			By("waiting for the proxy Deployment to select the sample CA")
			Eventually(func(g Gomega) {
				deployment := &appsv1.Deployment{}
				g.Expect(proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: proxyDeploymentName}, deployment)).To(Succeed())
				g.Expect(deployment.Status.AvailableReplicas).To(BeNumerically(">=", 1))
				path, hasPath := initContainerEnvValue(deployment, generateProxyConfigContainer, kubeArchiveCAPathEnv)
				g.Expect(hasPath).To(BeTrue(), "expected %s from konflux-e2e caBundleSecretRef", kubeArchiveCAPathEnv)
				g.Expect(path).To(Equal(kubeArchiveCAPath))
				g.Expect(deployment.Spec.Template.Annotations).To(HaveKey(kubeArchiveCAHashAnnotation))
				if epModes.Kite != modeSkip {
					kitePath, hasKite := initContainerEnvValue(deployment, generateProxyConfigContainer, kiteCAPathEnv)
					g.Expect(hasKite).To(BeTrue(), "expected %s from konflux-e2e caBundleSecretRef", kiteCAPathEnv)
					g.Expect(kitePath).To(Equal(kiteCAPath))
					g.Expect(deployment.Spec.Template.Annotations).To(HaveKey(kiteCAHashAnnotation))
				}
			}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())

			By("checking generate-proxy-config logs for dedicated CA selection")
			Eventually(func(g Gomega) {
				logs, err := kubectlProxyInitLogs(ctx, uiNamespace)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(logs).To(ContainSubstring(kubeArchiveTLSLogDedicated))
				g.Expect(logs).NotTo(ContainSubstring(kubeArchiveTLSLogDisabled))
				if epModes.Kite != modeSkip {
					g.Expect(logs).To(ContainSubstring(kiteTLSLogDedicated))
					g.Expect(logs).NotTo(ContainSubstring(kiteTLSLogMissing))
				}
			}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())
		})

	It("falls back to skip-verify when caBundleSecretRef is cleared on Kind", func(ctx context.Context) {
		By("recording original KubeArchive caBundleSecretRef for restore")
		konflux := &konfluxv1alpha1.Konflux{}
		Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, konflux)).To(Succeed())
		ensureKubeArchiveEndpoint(konflux)
		var originalRef *konfluxv1alpha1.CABundleSecretReference
		if ref := konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef; ref != nil {
			copied := *ref
			originalRef = &copied
		}
		restoreState := captureKubeArchiveCARestoreState(ctx, uiNamespace, originalRef)

		By("clearing endpoints.kubearchive.caBundleSecretRef")
		Expect(proxyClient.Patch(ctx,
			&konfluxv1alpha1.Konflux{ObjectMeta: metav1.ObjectMeta{Name: konfluxCRName}},
			client.RawPatch(types.MergePatchType, kubeArchiveCABundleSecretRefClearPatch()),
		)).To(Succeed())
		DeferCleanup(func(ctx context.Context) {
			By("restoring original KubeArchive caBundleSecretRef after skip-verify check")
			current := &konfluxv1alpha1.Konflux{}
			Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, current)).To(Succeed())
			base := current.DeepCopy()
			ensureKubeArchiveEndpoint(current)
			if originalRef == nil {
				Expect(proxyClient.Patch(ctx,
					&konfluxv1alpha1.Konflux{ObjectMeta: metav1.ObjectMeta{Name: konfluxCRName}},
					client.RawPatch(types.MergePatchType, kubeArchiveCABundleSecretRefClearPatch()),
				)).To(Succeed())
			} else {
				copied := *originalRef
				current.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef = &copied
				Expect(proxyClient.Patch(ctx, current, client.MergeFrom(base))).To(Succeed())
			}
			waitForKubeArchiveCARestored(ctx, uiNamespace, originalRef, restoreState)
		})

		By("waiting for the proxy to drop the dedicated CA path")
		Eventually(func(g Gomega) {
			deployment := &appsv1.Deployment{}
			g.Expect(proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: proxyDeploymentName}, deployment)).To(Succeed())
			g.Expect(deployment.Status.AvailableReplicas).To(BeNumerically(">=", 1))
			_, hasPath := initContainerEnvValue(deployment, generateProxyConfigContainer, kubeArchiveCAPathEnv)
			g.Expect(hasPath).To(BeFalse(), "expected no %s without caBundleSecretRef", kubeArchiveCAPathEnv)
			g.Expect(deployment.Spec.Template.Annotations).NotTo(HaveKey(kubeArchiveCAHashAnnotation))
		}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())

		By("checking generate-proxy-config logs for skip-verify selection")
		Eventually(func(g Gomega) {
			logs, err := kubectlProxyInitLogs(ctx, uiNamespace)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(logs).To(ContainSubstring(kubeArchiveTLSLogDisabled))
			g.Expect(logs).NotTo(ContainSubstring(kubeArchiveTLSLogDedicated))
		}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())
	})

	Context("with caBundleSecretRef set", func() {
		var (
			secretName      string
			originalEnabled bool
			originalRef     *konfluxv1alpha1.CABundleSecretReference
			restoreState    kubeArchiveCARestoreState
			restoredInSpec  bool
		)

		BeforeAll(func(ctx context.Context) {
			var err error
			caPEM, err = mintProxyTestCAPEM()
			Expect(err).NotTo(HaveOccurred())

			By("recording original KubeArchive CA fields for restore")
			konflux := &konfluxv1alpha1.Konflux{}
			Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, konflux)).To(Succeed())
			ensureKubeArchiveEndpoint(konflux)
			originalEnabled = konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.Enabled
			if ref := konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef; ref != nil {
				copied := *ref
				originalRef = &copied
			}
			restoreState = captureKubeArchiveCARestoreState(ctx, uiNamespace, originalRef)

			By("creating a Secret with a real CA certificate")
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: kubeArchiveCASecretNamePrefix,
					Namespace:    uiNamespace,
				},
				Type: corev1.SecretTypeOpaque,
				Data: map[string][]byte{kubeArchiveCASecretKey: caPEM},
			}
			Expect(proxyClient.Create(ctx, secret)).To(Succeed())
			secretName = secret.Name
			secretUID := secret.UID
			DeferCleanup(func(ctx context.Context) {
				err := proxyClient.Delete(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: uiNamespace},
				}, client.Preconditions{UID: &secretUID})
				Expect(client.IgnoreNotFound(err)).NotTo(HaveOccurred())
			})

			By("setting endpoints.kubearchive.caBundleSecretRef on the Konflux CR")
			Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, konflux)).To(Succeed())
			base := konflux.DeepCopy()
			ensureKubeArchiveEndpoint(konflux)
			if !konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.Enabled {
				konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.Enabled = true
			}
			konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef = &konfluxv1alpha1.CABundleSecretReference{
				Namespace: uiNamespace,
				Name:      secretName,
				Key:       kubeArchiveCASecretKey,
			}
			Expect(proxyClient.Patch(ctx, konflux, client.MergeFrom(base))).To(Succeed())

			DeferCleanup(func(ctx context.Context) {
				if restoredInSpec {
					return
				}
				restoreKubeArchiveCABundleRef(ctx, uiNamespace, originalEnabled, originalRef, restoreState)
			})
		})

		It("rejects KubeArchive echo while the wrong CA is trusted, then works after restore", func(ctx context.Context) {
			if epModes.KubeArchive != modeEcho {
				Skip("wrong-CA rejection asserts against the Kind echo leaf")
			}

			waitForKubeArchiveCABundle(ctx, uiNamespace, string(caPEM), restoreState.hash)

			token, err := ExtractToken(proxyClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(token).NotTo(BeEmpty())
			echoPath := kubearchiveEndpoint.BasePath + "echo"

			By("asserting the proxy rejects echo when it trusts the unrelated CA")
			Eventually(func(g Gomega) {
				code, body, getErr := proxyGETStatusBearer(echoPath, token)
				g.Expect(getErr).NotTo(HaveOccurred())
				g.Expect(code).To(Equal(http.StatusBadGateway),
					"expected TLS verification failure through the proxy, got HTTP %d: %s", code, body)
			}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())

			restoreKubeArchiveCABundleRef(ctx, uiNamespace, originalEnabled, originalRef, restoreState)
			restoredInSpec = true

			By("asserting KubeArchive echo succeeds after restoring the sample CA")
			Eventually(func(g Gomega) {
				headers := echoGetG(g, echoPath, token)
				g.Expect(headers).To(HaveKey("Authorization"))
			}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())
		})
	})
})
