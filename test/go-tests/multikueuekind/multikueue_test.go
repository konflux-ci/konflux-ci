package multikueuekind

import (
	"context"
	"fmt"
	"sort"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	pipelinev1 "github.com/tektoncd/pipeline/pkg/apis/pipeline/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
)

var _ = BeforeSuite(func() {
	Expect(initClients()).To(Succeed())
	Expect(hubClient).NotTo(BeNil())
	Expect(spokes).NotTo(BeEmpty())
	Expect(assertHubTektonKueueOverrideFalse(context.Background())).To(Succeed(),
		"hub tekton-kueue-config must keep multiKueueOverride false for release placement")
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

	It("schedules a smoke PipelineRun onto a spoke and mirrors Succeeded on the hub", func() {
		pr, err := loadSmokePipelineRun()
		Expect(err).NotTo(HaveOccurred())
		Expect(pr.Spec.ManagedBy).To(BeNil(), "fixture must omit managedBy so admission can set it")
		Expect(pr.Labels).NotTo(HaveKey(appstudioServiceLabel),
			"spoke smoke fixture must not use the release service label")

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

	It("keeps a release PipelineRun on the hub (no spoke TaskRuns)", func() {
		pr, err := loadReleaseSmokePipelineRun()
		Expect(err).NotTo(HaveOccurred())
		Expect(pr.Spec.ManagedBy).To(BeNil(), "fixture must omit managedBy")
		Expect(pr.Labels).To(HaveKeyWithValue(appstudioServiceLabel, appstudioServiceRelease))

		createdAt := time.Now()
		Expect(hubClient.Create(context.Background(), pr)).To(Succeed())
		prName := pr.Name
		Expect(prName).NotTo(BeEmpty())
		GinkgoWriter.Printf("Created release PipelineRun %s on hub at %s (sleep-seconds=%s)\n",
			prName, createdAt.Format(time.RFC3339), sleepSeconds())

		DeferCleanup(func(ctx context.Context) {
			Expect(deletePipelineRun(ctx, prName)).To(Succeed())
		})

		smokeFailDiag := func() string { return formatSmokeDiagnostics(prName) }

		// Admission is sync via the webhook on Create; Consistently catches a
		// late multiKueueOverride flip that a one-shot Eventually on nil would miss.
		Consistently(func(g Gomega) {
			got := &pipelinev1.PipelineRun{}
			g.Expect(hubClient.Get(context.Background(), types.NamespacedName{
				Namespace: smokeNamespace,
				Name:      prName,
			}, got)).To(Succeed())
			if got.Spec.ManagedBy != nil {
				g.Expect(*got.Spec.ManagedBy).NotTo(Equal(multiKueueManagedBy),
					"release PipelineRun %s must not be MultiKueue-managed", prName)
			}
		}).WithTimeout(15*time.Second).WithPolling(2*time.Second).Should(Succeed(), smokeFailDiag)

		var admittedWorkload string
		Eventually(func(g Gomega) {
			got := &pipelinev1.PipelineRun{}
			g.Expect(hubClient.Get(context.Background(), types.NamespacedName{
				Namespace: smokeNamespace,
				Name:      prName,
			}, got)).To(Succeed())
			g.Expect(got.Labels).To(HaveKeyWithValue(kueueQueueNameLabel, hubLocalQueueName),
				"release PipelineRun %s must use hub-local queue", prName)

			var list kueuev1beta2.WorkloadList
			g.Expect(hubClient.List(context.Background(), &list,
				crclient.InNamespace(smokeNamespace),
			)).To(Succeed())
			wl := workloadForPipelineRun(&list, prName)
			g.Expect(wl).NotTo(BeNil(),
				"expected a hub Workload for release PipelineRun %s (workloads=%d)", prName, len(list.Items))
			g.Expect(string(wl.Spec.QueueName)).To(Equal(hubLocalQueueName),
				"Workload/%s queueName for release PipelineRun %s", wl.Name, prName)
			g.Expect(conditionIsTrue(wl.Status.Conditions, kueuev1beta2.WorkloadAdmitted)).To(BeTrue(),
				"Workload/%s Admitted for PipelineRun %s", wl.Name, prName)
			g.Expect(wl.Status.Admission).NotTo(BeNil(),
				"Workload/%s Admission for release PipelineRun %s", wl.Name, prName)
			g.Expect(string(wl.Status.Admission.ClusterQueue)).To(Equal(hubLocalClusterQueueName),
				"Workload/%s must admit into hub-local ClusterQueue", wl.Name)
			g.Expect(wl.Status.AdmissionChecks).To(BeEmpty(),
				"Workload/%s must have no AdmissionChecks (hub-local, not MultiKueue %s)",
				wl.Name, admissionCheckName)
			admittedWorkload = wl.Name
		}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(Succeed(), smokeFailDiag)
		GinkgoWriter.Printf("  hub Workload/%s Admitted=True queue=%s clusterQueue=%s (hub-local release)\n",
			admittedWorkload, hubLocalQueueName, hubLocalClusterQueueName)

		var hubPods int
		Eventually(func(g Gomega) {
			bySpoke, hub := pipelineRunPodCounts(g, prName)
			for name, n := range bySpoke {
				g.Expect(n).To(BeNumerically("==", 0),
					"expected no TaskRun pods on spoke %s for release PipelineRun %s", name, prName)
			}
			g.Expect(hub).To(BeNumerically(">", 0),
				"expected TaskRun pods on hub for release PipelineRun %s", prName)
			hubPods = hub
		}).WithTimeout(7*time.Minute+30*time.Second).WithPolling(5*time.Second).Should(Succeed(), smokeFailDiag)

		scheduledAt := time.Now()
		GinkgoWriter.Printf("Release PipelineRun %s scheduled on hub after %s (hub pods=%d)\n",
			prName, scheduledAt.Sub(createdAt).Round(time.Millisecond), hubPods)

		Eventually(func(g Gomega) {
			got := &pipelinev1.PipelineRun{}
			g.Expect(hubClient.Get(context.Background(), types.NamespacedName{
				Namespace: smokeNamespace,
				Name:      prName,
			}, got)).To(Succeed())
			g.Expect(pipelineRunFailed(got)).NotTo(BeTrue(),
				fmt.Sprintf("release PipelineRun %s failed on hub", prName))
			g.Expect(pipelineRunSucceeded(got)).To(BeTrue(),
				"release PipelineRun %s not Succeeded yet", prName)
		}).WithTimeout(10*time.Minute).WithPolling(5*time.Second).Should(Succeed(), smokeFailDiag)

		succeededAt := time.Now()
		// Re-check placement after Succeeded so a late spoke copy cannot slip past.
		listOpts := []crclient.ListOption{
			crclient.InNamespace(smokeNamespace),
			crclient.MatchingLabels{"tekton.dev/pipelineRun": prName},
		}
		for _, s := range spokes {
			var spokeList corev1.PodList
			Expect(s.client.List(context.Background(), &spokeList, listOpts...)).To(Succeed(), "spoke %s", s.name)
			Expect(spokeList.Items).To(BeEmpty(),
				"expected no TaskRun pods on spoke %s after Succeeded for release PipelineRun %s", s.name, prName)
		}
		var hubList corev1.PodList
		Expect(hubClient.List(context.Background(), &hubList, listOpts...)).To(Succeed())
		Expect(hubList.Items).NotTo(BeEmpty(),
			"expected TaskRun pods on hub after Succeeded for release PipelineRun %s", prName)

		GinkgoWriter.Printf("Release PipelineRun %s Succeeded at %s\n", prName, succeededAt.Format(time.RFC3339))
		GinkgoWriter.Printf("  time to schedule:  %s\n", scheduledAt.Sub(createdAt).Round(time.Millisecond))
		GinkgoWriter.Printf("  time to Succeeded: %s\n", succeededAt.Sub(createdAt).Round(time.Millisecond))
		GinkgoWriter.Printf("  executed on hub (hub pods=%d, spokes empty)\n", len(hubList.Items))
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
