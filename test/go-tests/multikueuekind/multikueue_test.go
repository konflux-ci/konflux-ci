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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
		tenantNS := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, tenantNS)
		createHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)

		// Wait for the scheduled CronJob (* * * * *) rather than creating a
		// manual Job (Forbid does not cover those and can race the schedule).
		waitManagedNamespaceAndLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)

		for _, s := range spokes {
			GinkgoWriter.Printf("  spoke %s has managed NS/%s + LocalQueue/%s\n",
				s.name, tenantNS, tenantSyncTestLocalQueue)
		}
	})

	// #10709 ACs 3–4: LQ delete GCs managed spoke copies (unmanaged left alone);
	// hub Namespace delete removes managed spoke Namespaces. Label removal does
	// not delete a managed spoke copy while the hub Namespace still exists.
	It("GCs managed LocalQueues and Namespaces; preserves unmanaged queues and unlabeled managed NS", func() {
		ctx := context.Background()
		tenantNS := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, tenantNS)
		createHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)
		waitManagedNamespaceAndLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)

		By("creating an unmanaged LocalQueue on every spoke in the synced namespace")
		for _, s := range spokes {
			unmanaged := &kueuev1beta2.LocalQueue{
				ObjectMeta: metav1.ObjectMeta{
					Name:      tenantSyncUnmanagedLQ,
					Namespace: tenantNS,
				},
				Spec: kueuev1beta2.LocalQueueSpec{
					ClusterQueue: kueuev1beta2.ClusterQueueReference(tenantsync.DefaultSpokeClusterQueue),
				},
			}
			Expect(s.client.Create(ctx, unmanaged)).To(Succeed(), "spoke %s", s.name)
			DeferCleanup(func() {
				_ = crclient.IgnoreNotFound(s.client.Delete(context.Background(), unmanaged))
			})
		}

		By("removing the hub tenant label; managed spoke Namespace must remain")
		removeHubTenantLabel(ctx, tenantNS)
		markerNS := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, markerNS)
		createHubLocalQueue(ctx, markerNS, tenantSyncTestLocalQueue)
		waitManagedNamespaceAndLocalQueue(ctx, markerNS, tenantSyncTestLocalQueue)
		for _, s := range spokes {
			gotNS := &corev1.Namespace{}
			Expect(s.client.Get(ctx, types.NamespacedName{Name: tenantNS}, gotNS)).To(Succeed(),
				"spoke %s", s.name)
			Expect(gotNS.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue),
				"spoke %s managed NS must survive hub label removal", s.name)
		}

		By("deleting the hub LocalQueue while deselected; managed spoke copies GC, unmanaged stay")
		deleteHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				err := s.client.Get(ctx, types.NamespacedName{
					Name: tenantSyncTestLocalQueue, Namespace: tenantNS,
				}, &kueuev1beta2.LocalQueue{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(),
					"spoke %s still has managed LocalQueue: %v", s.name, err)

				gotUnmanaged := &kueuev1beta2.LocalQueue{}
				g.Expect(s.client.Get(ctx, types.NamespacedName{
					Name: tenantSyncUnmanagedLQ, Namespace: tenantNS,
				}, gotUnmanaged)).To(Succeed(), "spoke %s unmanaged LocalQueue", s.name)
				g.Expect(gotUnmanaged.Annotations[tenantsync.AnnotationManagedBy]).To(BeEmpty(),
					"spoke %s unmanaged LocalQueue must not be adopted", s.name)

				gotNS := &corev1.Namespace{}
				g.Expect(s.client.Get(ctx, types.NamespacedName{Name: tenantNS}, gotNS)).To(Succeed(),
					"spoke %s namespace", s.name)
			}
		}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())

		By("deleting the hub Namespace; managed spoke Namespaces are removed")
		deleteHubNamespace(ctx, tenantNS)
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				err := s.client.Get(ctx, types.NamespacedName{Name: tenantNS}, &corev1.Namespace{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(),
					"spoke %s still has managed Namespace: %v", s.name, err)
			}
		}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())

		for _, s := range spokes {
			GinkgoWriter.Printf("  spoke %s GC'd managed NS/%s after hub delete\n", s.name, tenantNS)
		}
	})

	// #10709 AC5: pre-existing unmanaged spoke Namespace is not adopted; hub
	// tenant label removal / hub Namespace delete do not delete it.
	It("does not adopt or delete a pre-existing unmanaged spoke Namespace", func() {
		ctx := context.Background()
		unmanagedNS := uniqueTenantSyncNS()
		// Progress marker: a second hub tenant that sync must create on spokes,
		// proving a CronJob run happened before we trust the leave-alone asserts.
		markerNS := uniqueTenantSyncNS()

		By("pre-creating an unmanaged Namespace on every spoke")
		for _, s := range spokes {
			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: unmanagedNS}}
			Expect(s.client.Create(ctx, ns)).To(Succeed(), "spoke %s", s.name)
			DeferCleanup(func() {
				_ = crclient.IgnoreNotFound(s.client.Delete(context.Background(), ns))
			})
		}

		By("creating matching hub tenant + a marker tenant that sync must claim")
		createHubTenantNamespace(ctx, unmanagedNS)
		createHubLocalQueue(ctx, unmanagedNS, tenantSyncTestLocalQueue)
		createHubTenantNamespace(ctx, markerNS)
		createHubLocalQueue(ctx, markerNS, tenantSyncTestLocalQueue)

		By("waiting until the marker tenant is managed on every spoke (sync ran)")
		waitManagedNamespaceAndLocalQueue(ctx, markerNS, tenantSyncTestLocalQueue)

		By("asserting the pre-existing Namespace was not adopted and got no LocalQueue")
		for _, s := range spokes {
			gotNS := &corev1.Namespace{}
			Expect(s.client.Get(ctx, types.NamespacedName{Name: unmanagedNS}, gotNS)).To(Succeed(),
				"spoke %s", s.name)
			Expect(gotNS.Annotations[tenantsync.AnnotationManagedBy]).To(BeEmpty(),
				"spoke %s must not adopt pre-existing Namespace", s.name)

			err := s.client.Get(ctx, types.NamespacedName{
				Name: tenantSyncTestLocalQueue, Namespace: unmanagedNS,
			}, &kueuev1beta2.LocalQueue{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue(),
				"spoke %s must not create LocalQueue in unmanaged Namespace: %v", s.name, err)
		}

		By("removing the hub tenant label; unmanaged spoke Namespace remains")
		removeHubTenantLabel(ctx, unmanagedNS)
		Consistently(func(g Gomega) {
			for _, s := range spokes {
				gotNS := &corev1.Namespace{}
				g.Expect(s.client.Get(ctx, types.NamespacedName{Name: unmanagedNS}, gotNS)).To(Succeed(),
					"spoke %s", s.name)
				g.Expect(gotNS.Annotations[tenantsync.AnnotationManagedBy]).To(BeEmpty())
			}
		}).WithTimeout(90 * time.Second).WithPolling(5 * time.Second).Should(Succeed())

		By("deleting the hub Namespace; unmanaged spoke Namespace still remains")
		deleteHubNamespace(ctx, unmanagedNS)
		// Marker sync/GC continues; wait a full schedule window while asserting
		// the unmanaged copy is never deleted.
		Consistently(func(g Gomega) {
			for _, s := range spokes {
				gotNS := &corev1.Namespace{}
				g.Expect(s.client.Get(ctx, types.NamespacedName{Name: unmanagedNS}, gotNS)).To(Succeed(),
					"spoke %s unmanaged Namespace must survive hub delete", s.name)
				g.Expect(gotNS.Annotations[tenantsync.AnnotationManagedBy]).To(BeEmpty())
			}
		}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())

		for _, s := range spokes {
			GinkgoWriter.Printf("  spoke %s kept unmanaged NS/%s\n", s.name, unmanagedNS)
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

func uniqueTenantSyncNS() string {
	return fmt.Sprintf("%s%d", tenantSyncTestNSPrefix, time.Now().UnixNano())
}

func createHubTenantNamespace(ctx context.Context, name string) {
	GinkgoHelper()
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				"konflux-ci.dev/type": "tenant",
			},
		},
	}
	Expect(hubClient.Create(ctx, ns)).To(Succeed())
	DeferCleanup(func() {
		if err := crclient.IgnoreNotFound(hubClient.Delete(context.Background(), ns)); err != nil {
			GinkgoWriter.Printf("  cleanup: hub Namespace/%s: %v\n", name, err)
		}
	})
}

func createHubLocalQueue(ctx context.Context, namespace, name string) {
	GinkgoHelper()
	lq := &kueuev1beta2.LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: kueuev1beta2.LocalQueueSpec{
			ClusterQueue: kueuev1beta2.ClusterQueueReference(tenantsync.DefaultSpokeClusterQueue),
		},
	}
	Expect(hubClient.Create(ctx, lq)).To(Succeed())
	DeferCleanup(func() {
		if err := crclient.IgnoreNotFound(hubClient.Delete(context.Background(), lq)); err != nil {
			GinkgoWriter.Printf("  cleanup: hub LocalQueue/%s/%s: %v\n", namespace, name, err)
		}
	})
}

func waitManagedNamespaceAndLocalQueue(ctx context.Context, namespace, localQueue string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		for _, s := range spokes {
			gotNS := &corev1.Namespace{}
			g.Expect(s.client.Get(ctx, types.NamespacedName{Name: namespace}, gotNS)).To(Succeed(),
				"spoke %s missing namespace %s", s.name, namespace)
			g.Expect(gotNS.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue),
				"spoke %s namespace managed-by", s.name)

			gotLQ := &kueuev1beta2.LocalQueue{}
			g.Expect(s.client.Get(ctx, types.NamespacedName{
				Name: localQueue, Namespace: namespace,
			}, gotLQ)).To(Succeed(), "spoke %s missing LocalQueue", s.name)
			g.Expect(gotLQ.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue),
				"spoke %s LocalQueue managed-by", s.name)
			g.Expect(string(gotLQ.Spec.ClusterQueue)).To(Equal(tenantsync.DefaultSpokeClusterQueue))
		}
	}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())
}

func removeHubTenantLabel(ctx context.Context, name string) {
	GinkgoHelper()
	ns := &corev1.Namespace{}
	Expect(hubClient.Get(ctx, types.NamespacedName{Name: name}, ns)).To(Succeed())
	delete(ns.Labels, "konflux-ci.dev/type")
	Expect(hubClient.Update(ctx, ns)).To(Succeed())
}

func deleteHubLocalQueue(ctx context.Context, namespace, name string) {
	GinkgoHelper()
	lq := &kueuev1beta2.LocalQueue{}
	err := hubClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, lq)
	if apierrors.IsNotFound(err) {
		return
	}
	Expect(err).NotTo(HaveOccurred())
	Expect(hubClient.Delete(ctx, lq)).To(Succeed())
	Eventually(func(g Gomega) {
		err := hubClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &kueuev1beta2.LocalQueue{})
		g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "hub LocalQueue still present: %v", err)
	}).WithTimeout(2 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())
}

func deleteHubNamespace(ctx context.Context, name string) {
	GinkgoHelper()
	ns := &corev1.Namespace{}
	err := hubClient.Get(ctx, types.NamespacedName{Name: name}, ns)
	if apierrors.IsNotFound(err) {
		return
	}
	Expect(err).NotTo(HaveOccurred())
	Expect(hubClient.Delete(ctx, ns)).To(Succeed())
	Eventually(func(g Gomega) {
		err := hubClient.Get(ctx, types.NamespacedName{Name: name}, &corev1.Namespace{})
		g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "hub Namespace still present: %v", err)
	}).WithTimeout(3 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())
}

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
