package multikueuekind

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
)

const (
	// Temporary regression guards for #10716 until multi-cluster conformance
	// covers create-tenant / setup-release LocalQueue opt-in.
	cliNamespace            = "konflux-cli"
	createTenantConfigMap   = "create-tenant"
	createTenantScriptKey   = "create-tenant.sh"
	setupReleaseConfigMap   = "setup-release"
	setupReleaseScriptKey   = "setup-release.sh"
	pipelinesQueueName      = "pipelines-queue"
	clusterPipelineQueue    = "cluster-pipeline-queue"
	tenantLocalQueueWait    = 2 * time.Minute
	tenantPipelineAdmitWait = 5 * time.Minute
)

var _ = Describe("Tenant LocalQueue provisioning (#10716 temporary Kind guards)", func() {
	It("opts default-tenant into pipelines-queue via Konflux.spec.defaultTenant.localQueue", func() {
		ctx := context.Background()

		By("enabling localQueue on the parent Konflux CR (copied to KonfluxDefaultTenant)")
		Eventually(func(g Gomega) {
			k := &konfluxv1alpha1.Konflux{}
			g.Expect(hubClient.Get(ctx, types.NamespacedName{Name: "konflux"}, k)).To(Succeed())
			enabled := true
			if k.Spec.DefaultTenant == nil {
				k.Spec.DefaultTenant = &konfluxv1alpha1.DefaultTenantConfig{}
			}
			k.Spec.DefaultTenant.LocalQueue = &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled}
			g.Expect(hubClient.Update(ctx, k)).To(Succeed())
		}).WithTimeout(tenantLocalQueueWait).WithPolling(5 * time.Second).Should(Succeed())

		By("waiting for pipelines-queue in default-tenant")
		Eventually(func(g Gomega) {
			lq := &kueuev1beta2.LocalQueue{}
			g.Expect(hubClient.Get(ctx, types.NamespacedName{
				Name:      pipelinesQueueName,
				Namespace: "default-tenant",
			}, lq)).To(Succeed())
			g.Expect(string(lq.Spec.ClusterQueue)).To(Equal(clusterPipelineQueue))
		}).WithTimeout(tenantLocalQueueWait).WithPolling(5 * time.Second).Should(Succeed())

		DeferCleanup(func() {
			ctx := context.Background()
			Eventually(func(g Gomega) {
				k := &konfluxv1alpha1.Konflux{}
				g.Expect(hubClient.Get(ctx, types.NamespacedName{Name: "konflux"}, k)).To(Succeed())
				if k.Spec.DefaultTenant != nil {
					k.Spec.DefaultTenant.LocalQueue = nil
					g.Expect(hubClient.Update(ctx, k)).To(Succeed())
				}
			}).WithTimeout(tenantLocalQueueWait).WithPolling(5 * time.Second).Should(Succeed())

			By("asserting parent opt-out clears child Spec.LocalQueue and deletes the owned queue")
			Eventually(func(g Gomega) {
				dt := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(hubClient.Get(ctx, types.NamespacedName{Name: "konflux-default-tenant"}, dt)).To(Succeed())
				g.Expect(dt.Spec.LocalQueue).To(BeNil())

				lq := &kueuev1beta2.LocalQueue{}
				err := hubClient.Get(ctx, types.NamespacedName{
					Name:      pipelinesQueueName,
					Namespace: "default-tenant",
				}, lq)
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "owned LocalQueue should be cleaned up")
			}).WithTimeout(tenantLocalQueueWait).WithPolling(5 * time.Second).Should(Succeed())
		})
	})

	It("create-tenant.sh -q provisions pipelines-queue (ConfigMap-hosted script)", func() {
		ctx := context.Background()
		ns := fmt.Sprintf("create-tenant-lq-%d", time.Now().UnixNano())

		By("downloading create-tenant.sh from konflux-cli ConfigMap")
		script, err := downloadCLIScript(createTenantConfigMap, createTenantScriptKey)
		Expect(err).NotTo(HaveOccurred())

		tmpDir, err := os.MkdirTemp("", "create-tenant-lq-*")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(tmpDir) })

		scriptPath := filepath.Join(tmpDir, createTenantScriptKey)
		Expect(os.WriteFile(scriptPath, script, 0o755)).To(Succeed())

		kubeconfigPath, err := writeKubeconfigWithCurrentContext(tmpDir, defaultHubContext)
		Expect(err).NotTo(HaveOccurred())

		By("running create-tenant.sh with --enable-local-queue")
		cmd := exec.Command(scriptPath, "-n", ns, "-u", "kind-smoke@konflux.dev", "-q")
		cmd.Env = append(os.Environ(), "KUBECONFIG="+kubeconfigPath)
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "create-tenant.sh failed: %s", string(out))
		GinkgoWriter.Printf("create-tenant.sh output:\n%s\n", string(out))

		DeferCleanup(func() {
			_ = hubClient.Delete(context.Background(), &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: ns},
			})
		})

		By("asserting LocalQueue exists")
		Eventually(func(g Gomega) {
			lq := &kueuev1beta2.LocalQueue{}
			g.Expect(hubClient.Get(ctx, types.NamespacedName{
				Name: pipelinesQueueName, Namespace: ns,
			}, lq)).To(Succeed())
			g.Expect(string(lq.Spec.ClusterQueue)).To(Equal(clusterPipelineQueue))
		}).WithTimeout(tenantLocalQueueWait).WithPolling(2 * time.Second).Should(Succeed())

		// MultiKueue smoke CEL routes unlabeled PRs through multiKueue("pipelines-queue").
		// Admission needs the tenant Namespace, LocalQueue, and product-managed worker
		// RoleBinding on every spoke first; wait for the CronJob (* * * * *, Forbid,
		// activeDeadline 300s) before submitting the PR.
		By("waiting for tenant-sync to mirror Namespace, LocalQueue, and MultiKueue RoleBinding to every spoke")
		waitManagedNamespaceAndLocalQueue(ctx, ns, pipelinesQueueName)

		By("submitting a smoke PipelineRun in the new tenant (#10716 admit AC)")
		pr, err := loadSmokePipelineRun()
		Expect(err).NotTo(HaveOccurred())
		pr.Namespace = ns
		Expect(hubClient.Create(ctx, pr)).To(Succeed())
		prName := pr.Name
		Expect(prName).NotTo(BeEmpty())
		DeferCleanup(func() {
			_ = deletePipelineRunIn(context.Background(), ns, prName)
		})

		By("waiting for Kueue WorkloadAdmitted=True")
		Eventually(func(g Gomega) {
			var list kueuev1beta2.WorkloadList
			g.Expect(hubClient.List(ctx, &list, crclient.InNamespace(ns))).To(Succeed())
			wl := workloadForPipelineRun(&list, prName)
			g.Expect(wl).NotTo(BeNil(),
				"expected a hub Workload for PipelineRun %s/%s (workloads=%d)", ns, prName, len(list.Items))
			g.Expect(conditionIsTrue(wl.Status.Conditions, kueuev1beta2.WorkloadAdmitted)).To(BeTrue(),
				"Workload/%s Admitted for PipelineRun %s/%s conditions=%v",
				wl.Name, ns, prName, wl.Status.Conditions)
		}).WithTimeout(tenantPipelineAdmitWait).WithPolling(5 * time.Second).Should(Succeed())
	})

	It("setup-release.sh apply_tenant_localqueue provisions pipelines-queue (ConfigMap-hosted script)", func() {
		// Full setup-release.sh -q also waits on ImageRepositories; extract and
		// run apply_tenant_localqueue from the shipped ConfigMap copy instead.
		// sed range assumes the function body has no nested top-level `}`.
		ctx := context.Background()
		ns := fmt.Sprintf("managed-lq-%d", time.Now().UnixNano())

		By("downloading setup-release.sh from konflux-cli ConfigMap")
		script, err := downloadCLIScript(setupReleaseConfigMap, setupReleaseScriptKey)
		Expect(err).NotTo(HaveOccurred())

		tmpDir, err := os.MkdirTemp("", "setup-release-lq-*")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(tmpDir) })

		scriptPath := filepath.Join(tmpDir, setupReleaseScriptKey)
		Expect(os.WriteFile(scriptPath, script, 0o755)).To(Succeed())

		kubeconfigPath, err := writeKubeconfigWithCurrentContext(tmpDir, defaultHubContext)
		Expect(err).NotTo(HaveOccurred())

		Expect(hubClient.Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: ns,
				Labels: map[string]string{
					"konflux-ci.dev/type": "tenant",
				},
			},
		})).To(Succeed())
		DeferCleanup(func() {
			_ = hubClient.Delete(context.Background(), &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: ns},
			})
		})

		By("executing apply_tenant_localqueue from the ConfigMap script")
		cmd := exec.Command("bash", "-c", `
set -euo pipefail
eval "$(sed -n '/^apply_tenant_localqueue()/,/^}/p' "$1")"
apply_tenant_localqueue "$2"
`, "bash", scriptPath, ns)
		cmd.Env = append(os.Environ(), "KUBECONFIG="+kubeconfigPath)
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "apply_tenant_localqueue failed: %s", string(out))
		GinkgoWriter.Printf("apply_tenant_localqueue output:\n%s\n", string(out))

		By("asserting LocalQueue exists")
		Eventually(func(g Gomega) {
			lq := &kueuev1beta2.LocalQueue{}
			g.Expect(hubClient.Get(ctx, types.NamespacedName{
				Name: pipelinesQueueName, Namespace: ns,
			}, lq)).To(Succeed())
			g.Expect(string(lq.Spec.ClusterQueue)).To(Equal(clusterPipelineQueue))
		}).WithTimeout(tenantLocalQueueWait).WithPolling(2 * time.Second).Should(Succeed())
	})
})

func downloadCLIScript(configMapName, key string) ([]byte, error) {
	cm := &corev1.ConfigMap{}
	if err := hubClient.Get(context.Background(), types.NamespacedName{
		Name: configMapName, Namespace: cliNamespace,
	}, cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("ConfigMap %s/%s not found (is konflux-cli deployed?): %w",
				cliNamespace, configMapName, err)
		}
		return nil, err
	}
	raw, ok := cm.Data[key]
	if !ok || raw == "" {
		return nil, fmt.Errorf("ConfigMap %s/%s missing key %q", cliNamespace, configMapName, key)
	}
	return []byte(raw), nil
}

func writeKubeconfigWithCurrentContext(dir, contextName string) (string, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	config, err := loadingRules.Load()
	if err != nil {
		return "", fmt.Errorf("load kubeconfig: %w", err)
	}
	config.CurrentContext = contextName

	path := filepath.Join(dir, "kubeconfig")
	if err := clientcmd.WriteToFile(*config, path); err != nil {
		return "", fmt.Errorf("write kubeconfig: %w", err)
	}
	return path, nil
}
