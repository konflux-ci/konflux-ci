package go_tests

import (
	"context"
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

	It("uses skip-verify for KubeArchive TLS without a dedicated CA on Kind", func(ctx context.Context) {
		By("waiting for the proxy Deployment to be available")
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
		var secretName string

		BeforeAll(func(ctx context.Context) {
			var err error
			caPEM, err = mintProxyTestCAPEM()
			Expect(err).NotTo(HaveOccurred())

			By("recording original KubeArchive CA fields for restore")
			konflux := &konfluxv1alpha1.Konflux{}
			Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, konflux)).To(Succeed())
			ensureKubeArchiveEndpoint(konflux)
			originalEnabled := konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.Enabled
			var originalRef *konfluxv1alpha1.CABundleSecretReference
			if ref := konflux.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef; ref != nil {
				copied := *ref
				originalRef = &copied
			}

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
				By("restoring original KubeArchive CA fields on the Konflux CR")
				current := &konfluxv1alpha1.Konflux{}
				Expect(proxyClient.Get(ctx, client.ObjectKey{Name: konfluxCRName}, current)).To(Succeed())
				restoreBase := current.DeepCopy()
				ensureKubeArchiveEndpoint(current)
				current.Spec.KonfluxUI.Spec.Proxy.Endpoints.KubeArchive.Enabled = originalEnabled
				if originalRef == nil {
					// omitempty would keep a stale ref on MergeFrom; clear with null.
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

				By("waiting for proxy CA selection to match the restored CR")
				Eventually(func(g Gomega) {
					deployment := &appsv1.Deployment{}
					g.Expect(proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: proxyDeploymentName}, deployment)).To(Succeed())
					path, hasPath := initContainerEnvValue(deployment, generateProxyConfigContainer, kubeArchiveCAPathEnv)
					if originalRef == nil {
						g.Expect(hasPath).To(BeFalse())
						g.Expect(deployment.Spec.Template.Annotations).NotTo(HaveKey(kubeArchiveCAHashAnnotation))
						return
					}
					g.Expect(hasPath).To(BeTrue())
					g.Expect(path).To(Equal(kubeArchiveCAPath))
					g.Expect(deployment.Spec.Template.Annotations).To(HaveKey(kubeArchiveCAHashAnnotation))
				}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())
			})
		})

		It("publishes the CA ConfigMap and points the proxy at it", func(ctx context.Context) {
			By("waiting for the published CA ConfigMap")
			Eventually(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				g.Expect(proxyClient.Get(ctx, client.ObjectKey{
					Namespace: uiNamespace,
					Name:      kubeArchiveCAConfigMapName,
				}, cm)).To(Succeed())
				g.Expect(cm.Data[kubeArchiveCAConfigMapKey]).To(Equal(string(caPEM)))
			}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())

			By("waiting for the proxy Deployment to select the dedicated CA")
			Eventually(func(g Gomega) {
				deployment := &appsv1.Deployment{}
				g.Expect(proxyClient.Get(ctx, client.ObjectKey{Namespace: uiNamespace, Name: proxyDeploymentName}, deployment)).To(Succeed())
				g.Expect(deployment.Status.AvailableReplicas).To(BeNumerically(">=", 1))
				g.Expect(deployment.Spec.Template.Annotations).To(HaveKey(kubeArchiveCAHashAnnotation))
				path, ok := initContainerEnvValue(deployment, generateProxyConfigContainer, kubeArchiveCAPathEnv)
				g.Expect(ok).To(BeTrue())
				g.Expect(path).To(Equal(kubeArchiveCAPath))
			}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())

			By("checking generate-proxy-config logs for dedicated CA selection")
			Eventually(func(g Gomega) {
				logs, err := kubectlProxyInitLogs(ctx, uiNamespace)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(logs).To(ContainSubstring(kubeArchiveTLSLogDedicated))
				g.Expect(logs).NotTo(ContainSubstring(kubeArchiveTLSLogDisabled))
			}).WithTimeout(kubeArchiveCARolloutTimeout).WithPolling(kubeArchiveCARolloutInterval).Should(Succeed())
		})
	})
})
