package multikueuekind

import (
	"context"
	"fmt"
	"sort"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
	pipelinev1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

var _ = BeforeSuite(func() {
	Expect(initClients()).To(Succeed())
	Expect(hubClient).NotTo(BeNil())
	Expect(spokes).NotTo(BeEmpty())
	GinkgoWriter.Printf("Discovered %d spoke(s)\n", len(spokes))
	for _, s := range spokes {
		Expect(s.client).NotTo(BeNil(), "spoke %s", s.name)
		GinkgoWriter.Printf("  spoke %s (context %s)\n", s.name, s.context)
	}
})

var _ = Describe("MultiKueue Kind smoke", func() {
	It("has Active MultiKueueCluster for every spoke and Active AdmissionCheck on the hub", func() {
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				mk := &kueuev1beta2.MultiKueueCluster{}
				g.Expect(hubClient.Get(context.Background(), types.NamespacedName{Name: s.name}, mk)).To(Succeed())
				g.Expect(conditionIsTrue(mk.Status.Conditions, kueuev1beta2.MultiKueueClusterActive)).To(BeTrue(),
					"MultiKueueCluster/%s Active", s.name)
			}

			ac := &kueuev1beta2.AdmissionCheck{}
			g.Expect(hubClient.Get(context.Background(), types.NamespacedName{Name: admissionCheckName}, ac)).To(Succeed())
			g.Expect(conditionIsTrue(ac.Status.Conditions, kueuev1beta2.AdmissionCheckActive)).To(BeTrue(),
				"AdmissionCheck/%s Active", admissionCheckName)
		}).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		GinkgoWriter.Printf("MultiKueue Active status:\n")
		for _, s := range spokes {
			mk := &kueuev1beta2.MultiKueueCluster{}
			Expect(hubClient.Get(context.Background(), types.NamespacedName{Name: s.name}, mk)).To(Succeed())
			GinkgoWriter.Printf("  MultiKueueCluster/%s Active=%v\n",
				s.name, conditionIsTrue(mk.Status.Conditions, kueuev1beta2.MultiKueueClusterActive))
		}
		ac := &kueuev1beta2.AdmissionCheck{}
		Expect(hubClient.Get(context.Background(), types.NamespacedName{Name: admissionCheckName}, ac)).To(Succeed())
		GinkgoWriter.Printf("  AdmissionCheck/%s Active=%v\n",
			admissionCheckName, conditionIsTrue(ac.Status.Conditions, kueuev1beta2.AdmissionCheckActive))
	})

	It("has Ready Konflux on every spoke", func() {
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				k := &konfluxv1alpha1.Konflux{}
				g.Expect(s.client.Get(context.Background(), types.NamespacedName{Name: "konflux"}, k)).To(Succeed(),
					"spoke %s", s.name)
				g.Expect(k.IsReady()).To(BeTrue(), "spoke %s: %s", s.name, k.ReadyConditionMessage())
			}
		}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		for _, s := range spokes {
			k := &konfluxv1alpha1.Konflux{}
			Expect(s.client.Get(context.Background(), types.NamespacedName{Name: "konflux"}, k)).To(Succeed())
			GinkgoWriter.Printf("  spoke %s Konflux Ready=%v\n", s.name, k.IsReady())
		}
	})

	It("has Ready MultiKueue tenant-sync with CronJob using the operator image", func() {
		Eventually(func(g Gomega) {
			cr := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{}
			g.Expect(hubClient.Get(context.Background(), types.NamespacedName{
				Name: tenantSyncChildCRName,
			}, cr)).To(Succeed())
			ready := apimeta.FindStatusCondition(cr.Status.Conditions, "Ready")
			g.Expect(ready).NotTo(BeNil(), "Ready condition")
			g.Expect(ready.Status).To(Equal(metav1.ConditionTrue), "Ready: %s", ready.Message)
		}).WithTimeout(3 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		deploy := &appsv1.Deployment{}
		Expect(hubClient.Get(context.Background(), types.NamespacedName{
			Name:      operatorDeploymentName,
			Namespace: operatorNamespace,
		}, deploy)).To(Succeed())
		var operatorImage string
		for i := range deploy.Spec.Template.Spec.Containers {
			if deploy.Spec.Template.Spec.Containers[i].Name == operatorManagerContainer {
				operatorImage = deploy.Spec.Template.Spec.Containers[i].Image
				break
			}
		}
		Expect(operatorImage).NotTo(BeEmpty(), "manager container image")

		cj := &batchv1.CronJob{}
		Expect(hubClient.Get(context.Background(), types.NamespacedName{
			Name:      tenantSyncCronJobName,
			Namespace: tenantSyncNamespace,
		}, cj)).To(Succeed())
		var cjImage string
		for i := range cj.Spec.JobTemplate.Spec.Template.Spec.Containers {
			if cj.Spec.JobTemplate.Spec.Template.Spec.Containers[i].Name == tenantSyncContainerName {
				cjImage = cj.Spec.JobTemplate.Spec.Template.Spec.Containers[i].Image
				break
			}
		}
		Expect(cjImage).To(Equal(operatorImage),
			"tenant-sync CronJob must use the co-located operator image")
		GinkgoWriter.Printf("  tenant-sync CronJob image=%s (matches operator)\n", cjImage)
	})

	It("syncs a labeled tenant Namespace and LocalQueue to every spoke", func() {
		ctx := context.Background()
		tenantNS := fmt.Sprintf("%s%d", tenantSyncTestNSPrefix, time.Now().UnixNano())
		ns := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: tenantNS,
				Labels: map[string]string{
					"konflux-ci.dev/type": "tenant",
				},
			},
		}
		Expect(hubClient.Create(ctx, ns)).To(Succeed())
		DeferCleanup(func() {
			// Best-effort: cleanup is not product behavior under test.
			if err := crclient.IgnoreNotFound(hubClient.Delete(context.Background(), ns)); err != nil {
				GinkgoWriter.Printf("  cleanup: hub Namespace/%s: %v\n", tenantNS, err)
			}
		})

		lq := &kueuev1beta2.LocalQueue{
			ObjectMeta: metav1.ObjectMeta{
				Name:      tenantSyncTestLocalQueue,
				Namespace: tenantNS,
			},
			Spec: kueuev1beta2.LocalQueueSpec{
				ClusterQueue: kueuev1beta2.ClusterQueueReference(tenantsync.DefaultSpokeClusterQueue),
			},
		}
		Expect(hubClient.Create(ctx, lq)).To(Succeed())
		DeferCleanup(func() {
			if err := crclient.IgnoreNotFound(hubClient.Delete(context.Background(), lq)); err != nil {
				GinkgoWriter.Printf("  cleanup: hub LocalQueue/%s/%s: %v\n",
					tenantNS, tenantSyncTestLocalQueue, err)
			}
		})

		// Wait for the scheduled CronJob (* * * * *) rather than creating a
		// manual Job (Forbid does not cover those and can race the schedule).
		// Timeout ≥ activeDeadlineSeconds (300s) + one schedule tick + margin:
		// a stuck prior Job under Forbid can block the next run until the deadline.
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				gotNS := &corev1.Namespace{}
				g.Expect(s.client.Get(ctx, types.NamespacedName{Name: tenantNS}, gotNS)).To(Succeed(),
					"spoke %s missing namespace %s", s.name, tenantNS)
				g.Expect(gotNS.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue),
					"spoke %s namespace managed-by", s.name)

				gotLQ := &kueuev1beta2.LocalQueue{}
				g.Expect(s.client.Get(ctx, types.NamespacedName{
					Name:      tenantSyncTestLocalQueue,
					Namespace: tenantNS,
				}, gotLQ)).To(Succeed(), "spoke %s missing LocalQueue", s.name)
				g.Expect(gotLQ.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue),
					"spoke %s LocalQueue managed-by", s.name)
				g.Expect(string(gotLQ.Spec.ClusterQueue)).To(Equal(tenantsync.DefaultSpokeClusterQueue))
			}
		}).WithTimeout(6 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		for _, s := range spokes {
			GinkgoWriter.Printf("  spoke %s has managed NS/%s + LocalQueue/%s\n",
				s.name, tenantNS, tenantSyncTestLocalQueue)
		}
	})

	It("schedules a smoke PipelineRun onto a spoke and mirrors Succeeded on the hub", func() {
		pr, err := loadSmokePipelineRun()
		Expect(err).NotTo(HaveOccurred())
		Expect(pr.Spec.ManagedBy).To(BeNil(), "fixture must omit managedBy so admission can set it")

		createdAt := time.Now()
		Expect(hubClient.Create(context.Background(), pr)).To(Succeed())
		prName := pr.Name
		Expect(prName).NotTo(BeEmpty())
		GinkgoWriter.Printf("Created PipelineRun %s on hub at %s (sleep-seconds=%s)\n",
			prName, createdAt.Format(time.RFC3339), sleepSeconds())

		// Clean up the smoke PipelineRun only; leave Kind clusters and the
		// multikueue-smoke namespace (KFLUXVNGD-1596). Same IgnoreNotFound
		// pattern as proxy_test DeferCleanup.
		DeferCleanup(func(ctx context.Context) {
			Expect(deletePipelineRun(ctx, prName)).To(Succeed())
		})

		smokeFailDiag := func() string { return formatSmokeDiagnostics(prName) }

		Eventually(func(g Gomega) {
			got := &pipelinev1.PipelineRun{}
			g.Expect(hubClient.Get(context.Background(), types.NamespacedName{
				Namespace: smokeNamespace,
				Name:      prName,
			}, got)).To(Succeed())
			g.Expect(got.Spec.ManagedBy).NotTo(BeNil(),
				"expected hub admission to set spec.managedBy on PipelineRun %s", prName)
			g.Expect(*got.Spec.ManagedBy).To(Equal(multiKueueManagedBy),
				"PipelineRun %s managedBy", prName)
		}).WithTimeout(2*time.Minute).WithPolling(2*time.Second).Should(Succeed(), smokeFailDiag)
		GinkgoWriter.Printf("  hub admission set managedBy=%s\n", multiKueueManagedBy)

		var admittedWorkload string
		Eventually(func(g Gomega) {
			var list kueuev1beta2.WorkloadList
			g.Expect(hubClient.List(context.Background(), &list,
				crclient.InNamespace(smokeNamespace),
			)).To(Succeed())
			wl := workloadForPipelineRun(&list, prName)
			g.Expect(wl).NotTo(BeNil(),
				"expected a hub Workload for PipelineRun %s (workloads=%d)", prName, len(list.Items))
			g.Expect(conditionIsTrue(wl.Status.Conditions, kueuev1beta2.WorkloadAdmitted)).To(BeTrue(),
				"Workload/%s Admitted for PipelineRun %s", wl.Name, prName)
			admittedWorkload = wl.Name
		}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(Succeed(), smokeFailDiag)
		GinkgoWriter.Printf("  hub Workload/%s Admitted=True\n", admittedWorkload)

		var winner string
		var finalCounts map[string]int
		var hubPods int
		Eventually(func(g Gomega) {
			bySpoke, hub := pipelineRunPodCounts(g, prName)
			spokesWithPods := make([]string, 0, 1)
			for name, n := range bySpoke {
				if n > 0 {
					spokesWithPods = append(spokesWithPods, name)
				}
			}
			g.Expect(spokesWithPods).To(HaveLen(1),
				"expected TaskRun pods on exactly one spoke for PipelineRun %s (counts=%v)", prName, bySpoke)
			g.Expect(hub).To(BeNumerically("==", 0),
				"expected no TaskRun pods on hub for MultiKueue-managed PipelineRun %s", prName)
			winner = spokesWithPods[0]
			finalCounts = bySpoke
			hubPods = hub
		}).WithTimeout(7*time.Minute+30*time.Second).WithPolling(5*time.Second).Should(Succeed(), smokeFailDiag)

		scheduledAt := time.Now()
		GinkgoWriter.Printf("PipelineRun %s scheduled after %s\n", prName, scheduledAt.Sub(createdAt).Round(time.Millisecond))
		GinkgoWriter.Printf("  winner spoke: %s\n", winner)
		GinkgoWriter.Printf("  per-spoke pod counts:\n")
		for _, name := range sortedKeys(finalCounts) {
			GinkgoWriter.Printf("    %s: %d\n", name, finalCounts[name])
		}
		GinkgoWriter.Printf("  hub pods: %d\n", hubPods)

		Eventually(func(g Gomega) {
			got := &pipelinev1.PipelineRun{}
			g.Expect(hubClient.Get(context.Background(), types.NamespacedName{
				Namespace: smokeNamespace,
				Name:      prName,
			}, got)).To(Succeed())
			g.Expect(pipelineRunFailed(got)).NotTo(BeTrue(),
				fmt.Sprintf("PipelineRun %s failed on hub", prName))
			g.Expect(pipelineRunSucceeded(got)).To(BeTrue(),
				"PipelineRun %s not Succeeded yet", prName)
		}).WithTimeout(10*time.Minute).WithPolling(5*time.Second).Should(Succeed(), smokeFailDiag)

		succeededAt := time.Now()
		// Re-check hub after Succeeded so a late hub TaskRun pod cannot slip past.
		var hubList corev1.PodList
		Expect(hubClient.List(context.Background(), &hubList,
			crclient.InNamespace(smokeNamespace),
			crclient.MatchingLabels{"tekton.dev/pipelineRun": prName},
		)).To(Succeed())
		Expect(hubList.Items).To(BeEmpty(),
			"expected no TaskRun pods on hub after Succeeded for PipelineRun %s", prName)

		GinkgoWriter.Printf("PipelineRun %s Succeeded at %s\n", prName, succeededAt.Format(time.RFC3339))
		GinkgoWriter.Printf("  time to schedule:  %s\n", scheduledAt.Sub(createdAt).Round(time.Millisecond))
		GinkgoWriter.Printf("  time to Succeeded: %s\n", succeededAt.Sub(createdAt).Round(time.Millisecond))
		GinkgoWriter.Printf("  executed on spoke: %s (exactly one spoke)\n", winner)
	})
})

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func pipelineRunPodCounts(g Gomega, pipelineRunName string) (bySpoke map[string]int, hubPods int) {
	listOpts := []crclient.ListOption{
		crclient.InNamespace(smokeNamespace),
		crclient.MatchingLabels{"tekton.dev/pipelineRun": pipelineRunName},
	}
	bySpoke = make(map[string]int, len(spokes))
	for _, s := range spokes {
		var spokeList corev1.PodList
		g.Expect(s.client.List(context.Background(), &spokeList, listOpts...)).To(Succeed(), "spoke %s", s.name)
		bySpoke[s.name] = len(spokeList.Items)
	}
	var hubList corev1.PodList
	g.Expect(hubClient.List(context.Background(), &hubList, listOpts...)).To(Succeed())
	return bySpoke, len(hubList.Items)
}
