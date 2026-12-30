package multikueuekind

import (
	"bytes"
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
	authorizationv1 "k8s.io/api/authorization/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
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

	It("has Ready syncer-service workload-controller on the hub", func() {
		ctx := context.Background()
		Eventually(func(g Gomega) {
			deploy := &appsv1.Deployment{}
			g.Expect(hubClient.Get(ctx, types.NamespacedName{
				Name:      syncerServiceDeployment,
				Namespace: syncerServiceNamespace,
			}, deploy)).To(Succeed())
			g.Expect(deploy.Status.ReadyReplicas).To(BeNumerically(">=", 1),
				"syncer-service ReadyReplicas")
		}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		// Hub RBAC tighten (#10720): Secrets get only; keep workload list/watch.
		By("asserting hub workload-controller Secret get allow and mutate deny")
		secGet, err := hubServiceAccountCan(ctx, syncerServiceNamespace, syncerServiceAccount,
			"get", "", "secrets", smokeNamespace, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(secGet).To(BeTrue(), "hub syncer SA must get secrets")

		for _, verb := range []string{"create", "update", "patch", "delete"} {
			denied, err := hubServiceAccountCan(ctx, syncerServiceNamespace, syncerServiceAccount,
				verb, "", "secrets", smokeNamespace, "")
			Expect(err).NotTo(HaveOccurred(), "hub syncer SA secrets %s", verb)
			Expect(denied).To(BeFalse(),
				"hub syncer SA must not %s secrets (rbac-tighten-patch)", verb)
		}

		for _, verb := range []string{"get", "list", "watch"} {
			ok, err := hubServiceAccountCan(ctx, syncerServiceNamespace, syncerServiceAccount,
				verb, "kueue.x-k8s.io", "workloads", smokeNamespace, "")
			Expect(err).NotTo(HaveOccurred(), "hub syncer SA workloads %s", verb)
			Expect(ok).To(BeTrue(), "hub syncer SA must %s workloads", verb)
		}

		for _, check := range []struct {
			verb, group, resource string
		}{
			{"create", "", "persistentvolumeclaims"},
			{"create", "", "serviceaccounts"},
		} {
			denied, err := hubServiceAccountCan(ctx, syncerServiceNamespace, syncerServiceAccount,
				check.verb, check.group, check.resource, smokeNamespace, "")
			Expect(err).NotTo(HaveOccurred(),
				"hub syncer SA %s %s", check.verb, check.resource)
			Expect(denied).To(BeFalse(),
				"hub syncer SA must not %s %s (removed by rbac-tighten-patch)",
				check.verb, check.resource)
		}
	})

	It("has pipeline runner ClusterRoles on hub and spoke via KonfluxRBAC", func() {
		hubRunnerRoles := []string{
			"appstudio-pipelines-runner",
			"konflux-integration-runner",
		}
		spokeOnlyRunnerRole := "konflux-integration-runner-jobs"

		By("asserting hub (standard) has shared runner ClusterRoles and not the spoke-only jobs role")
		Eventually(func(g Gomega) {
			for _, name := range hubRunnerRoles {
				cr := &rbacv1.ClusterRole{}
				g.Expect(hubClient.Get(context.Background(), types.NamespacedName{Name: name}, cr)).To(Succeed(),
					"hub ClusterRole %s", name)
				g.Expect(cr.Labels).To(HaveKeyWithValue("konflux.konflux-ci.dev/component", "rbac"),
					"hub ClusterRole %s owner component", name)
			}
			err := hubClient.Get(context.Background(), types.NamespacedName{Name: spokeOnlyRunnerRole}, &rbacv1.ClusterRole{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue(),
				"hub must not have spoke-only ClusterRole %s", spokeOnlyRunnerRole)
		}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		By("asserting every spoke has shared runner ClusterRoles plus the spoke-only jobs role")
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				for _, name := range append(hubRunnerRoles, spokeOnlyRunnerRole) {
					cr := &rbacv1.ClusterRole{}
					g.Expect(s.client.Get(context.Background(), types.NamespacedName{Name: name}, cr)).To(Succeed(),
						"spoke %s ClusterRole %s", s.name, name)
					g.Expect(cr.Labels).To(HaveKeyWithValue("konflux.konflux-ci.dev/component", "rbac"),
						"spoke %s ClusterRole %s owner component", s.name, name)
				}
			}
		}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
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

	It("syncs a labeled tenant Namespace, LocalQueue, and MultiKueue RoleBinding to every spoke", func() {
		ctx := context.Background()
		tenantNS := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, tenantNS)
		createHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)

		// Wait for the scheduled CronJob (* * * * *) rather than creating a
		// manual Job (Forbid does not cover those and can race the schedule).
		waitManagedNamespaceLocalQueueAndRoleBinding(ctx, tenantNS, tenantSyncTestLocalQueue)

		for _, s := range spokes {
			GinkgoWriter.Printf("  spoke %s has managed NS/%s + LocalQueue/%s + RoleBinding/%s\n",
				s.name, tenantNS, tenantSyncTestLocalQueue, tenantsync.MultiKueueWorkloadRoleBindingName)
		}
	})

	// #10720 AC1/AC3: onboarded tenant outside multikueue-smoke can dispatch via
	// the worker SA; Secret/Workload writes are denied outside RoleBound namespaces.
	It("RoleBinds MultiKueue worker SA in synced tenants and scopes Secret writes", func() {
		ctx := context.Background()
		tenantNS := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, tenantNS)
		createHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)
		waitManagedNamespaceLocalQueueAndRoleBinding(ctx, tenantNS, tenantSyncTestLocalQueue)

		By("asserting multikueue-sa can create Secrets in the synced tenant and not in a foreign namespace")
		foreignNS := uniqueTenantSyncNS()
		for _, s := range spokes {
			Expect(s.client.Create(ctx, &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: foreignNS},
			})).To(Succeed(), "spoke %s foreign NS", s.name)
			DeferCleanup(func() {
				_ = crclient.IgnoreNotFound(s.client.Delete(context.Background(), &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{Name: foreignNS},
				}))
			})

			for _, verb := range []string{"get", "create", "update"} {
				allowed, err := spokeSACan(ctx, s, verb, "", "secrets", tenantNS)
				Expect(err).NotTo(HaveOccurred(), "spoke %s auth %s secrets tenant", s.name, verb)
				Expect(allowed).To(BeTrue(),
					"spoke %s multikueue-sa must %s secrets in synced tenant %s", s.name, verb, tenantNS)
			}
			for _, verb := range []string{"list", "patch", "delete"} {
				denied, err := spokeSACan(ctx, s, verb, "", "secrets", tenantNS)
				Expect(err).NotTo(HaveOccurred(), "spoke %s auth %s secrets tenant deny", s.name, verb)
				Expect(denied).To(BeFalse(),
					"spoke %s multikueue-sa must not %s secrets in synced tenant %s", s.name, verb, tenantNS)
			}

			denied, err := spokeSACan(ctx, s, "create", "", "secrets", foreignNS)
			Expect(err).NotTo(HaveOccurred(), "spoke %s auth for foreign", s.name)
			Expect(denied).To(BeFalse(),
				"spoke %s multikueue-sa must not create secrets in %s", s.name, foreignNS)

			wlAllowed, err := spokeSACan(ctx, s, "create", "kueue.x-k8s.io", "workloads", tenantNS)
			Expect(err).NotTo(HaveOccurred(), "spoke %s workload auth for tenant", s.name)
			Expect(wlAllowed).To(BeTrue(),
				"spoke %s multikueue-sa must create workloads in synced tenant %s", s.name, tenantNS)

			wlDenied, err := spokeSACan(ctx, s, "create", "kueue.x-k8s.io", "workloads", foreignNS)
			Expect(err).NotTo(HaveOccurred(), "spoke %s workload auth for foreign", s.name)
			Expect(wlDenied).To(BeFalse(),
				"spoke %s multikueue-sa must not create workloads in %s", s.name, foreignNS)
		}
	})

	It("syncs, rotates and garbage collects referenced registry Secrets on every spoke", func() {
		ctx := context.Background()
		ns := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, ns)

		createCredential := func(name string) *corev1.Secret {
			GinkgoHelper()
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: name, Namespace: ns,
					Labels: map[string]string{tenantsync.ImageControllerInternalSecretLabel: "true"},
				},
				Type: corev1.SecretTypeDockerConfigJson,
				Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"first.invalid":{}}}`)},
			}
			Expect(hubClient.Create(ctx, secret)).To(Succeed())
			return secret
		}
		unused := createCredential("unreferenced")
		unusedKey := crclient.ObjectKeyFromObject(unused)
		var konflux konfluxv1alpha1.Konflux
		Expect(hubClient.Get(ctx, types.NamespacedName{Name: "konflux"}, &konflux)).To(Succeed())
		managed := konflux.Spec.IsImageControllerEnabled()

		By("setting up an ImageRepository push credential")
		repo := &unstructured.Unstructured{}
		repo.SetGroupVersionKind(tenantsync.ImageRepositoryGroupVersion.WithKind("ImageRepository"))
		repo.SetNamespace(ns)
		repo.SetName("registry-smoke")
		Expect(hubClient.Create(ctx, repo)).To(Succeed())
		// CI installs only the CRD. On enabled hubs let the controller own status and credentials.
		if !managed {
			fixture := createCredential("smoke-push")
			Expect(unstructured.SetNestedField(repo.Object, fixture.Name,
				"status", "credentials", "push-secret")).To(Succeed())
			Expect(hubClient.Status().Update(ctx, repo)).To(Succeed())
		}

		var push corev1.Secret
		var pushKey types.NamespacedName
		waitForHub := func() {
			GinkgoHelper()
			previous := push.Data[corev1.DockerConfigJsonKey]
			Eventually(func(g Gomega) {
				g.Expect(hubClient.Get(ctx, crclient.ObjectKeyFromObject(repo), repo)).To(Succeed())
				name, _, err := unstructured.NestedString(repo.Object, "status", "credentials", "push-secret")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(name).NotTo(BeEmpty())
				pushKey = types.NamespacedName{Namespace: ns, Name: name}
				var current corev1.Secret
				g.Expect(hubClient.Get(ctx, pushKey, &current)).To(Succeed())
				g.Expect(bytes.Equal(current.Data[corev1.DockerConfigJsonKey], previous)).To(BeFalse(),
					"waiting for updated registry data")
				push = current
			}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())
		}
		waitForHub()
		waitForCopy := func() {
			GinkgoHelper()
			Eventually(func(g Gomega) {
				for _, s := range spokes {
					var got corev1.Secret
					g.Expect(s.client.Get(ctx, pushKey, &got)).To(Succeed(), "spoke %s", s.name)
					g.Expect(got.Type).To(Equal(push.Type))
					g.Expect(bytes.Equal(got.Data[corev1.DockerConfigJsonKey], push.Data[corev1.DockerConfigJsonKey])).
						To(BeTrue(), "waiting for matching registry data on spoke %s", s.name)
					g.Expect(got.Annotations[tenantsync.AnnotationSourceSecretUID]).To(Equal(string(push.UID)))
					g.Expect(got.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue))
				}
			}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())
			for _, s := range spokes {
				err := s.client.Get(ctx, unusedKey, &corev1.Secret{})
				Expect(apierrors.IsNotFound(err)).To(BeTrue(), "spoke %s must exclude unreferenced Secret: %v", s.name, err)
			}
		}
		By("waiting for the installed tenant-sync CronJob to copy the push credential")
		waitForCopy()

		By("rotating the hub credential and waiting for every spoke to converge")
		if managed {
			patch := crclient.RawPatch(types.MergePatchType, []byte(`{"spec":{"credentials":{"regenerate-token":true}}}`))
			Expect(hubClient.Patch(ctx, repo, patch)).To(Succeed())
		} else {
			rotated := push.DeepCopy()
			rotated.Data[corev1.DockerConfigJsonKey] = []byte(`{"auths":{"rotated.invalid":{}}}`)
			Expect(hubClient.Update(ctx, rotated)).To(Succeed())
		}
		waitForHub()
		waitForCopy()

		By("removing the source and waiting for cleanup inside the existing tenant")
		if managed {
			Expect(hubClient.Delete(ctx, repo)).To(Succeed())
		} else {
			Expect(hubClient.Delete(ctx, &push)).To(Succeed())
		}
		Eventually(func(g Gomega) {
			for _, s := range spokes {
				g.Expect(s.client.Get(ctx, types.NamespacedName{Name: ns}, &corev1.Namespace{})).To(Succeed())
				err := s.client.Get(ctx, pushKey, &corev1.Secret{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "spoke %s still has push Secret: %v", s.name, err)
			}
		}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())
	})

	// #10720 / #10859: tenant-sync-sa RoleBinding + bind grants (not multikueue-sa).
	It("checks tenant-sync-sa RoleBinding and Secret permissions and denies Job and PipelineRun creation", func() {
		ctx := context.Background()
		tenantNS := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, tenantNS)
		createHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)
		waitManagedNamespaceLocalQueueAndRoleBinding(ctx, tenantNS, tenantSyncTestLocalQueue)

		rbName := tenantsync.MultiKueueWorkloadRoleBindingName
		crName := tenantsync.MultiKueueWorkloadClusterRoleName
		By("asserting tenant-sync-sa can manage the fixed RoleBinding and bind that ClusterRole")
		for _, s := range spokes {
			createOK, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
				"create", "rbac.authorization.k8s.io", "rolebindings", tenantNS, "")
			Expect(err).NotTo(HaveOccurred(), "spoke %s tenant-sync-sa create RoleBinding", s.name)
			Expect(createOK).To(BeTrue(),
				"spoke %s tenant-sync-sa must create RoleBindings in %s", s.name, tenantNS)

			// RoleBindings are not resourceNames-scoped: pipeline identity sync
			// manages hub-selected bindings in addition to multikueue-sa-workload.
			// Pin that intentional blast radius with an arbitrary other name.
			for _, verb := range []string{"get", "patch", "delete"} {
				ok, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
					verb, "rbac.authorization.k8s.io", "rolebindings", tenantNS, rbName)
				Expect(err).NotTo(HaveOccurred(), "spoke %s tenant-sync-sa %s RoleBinding", s.name, verb)
				Expect(ok).To(BeTrue(),
					"spoke %s tenant-sync-sa must %s RoleBinding %s in %s", s.name, verb, rbName, tenantNS)

				otherOK, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
					verb, "rbac.authorization.k8s.io", "rolebindings", tenantNS, "other-rolebinding")
				Expect(err).NotTo(HaveOccurred(), "spoke %s tenant-sync-sa %s other RoleBinding", s.name, verb)
				Expect(otherOK).To(BeTrue(),
					"spoke %s tenant-sync-sa must %s RoleBinding other-rolebinding (unscoped RoleBinding rules)",
					s.name, verb)
			}

			crGetOK, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
				"get", "rbac.authorization.k8s.io", "clusterroles", "", crName)
			Expect(err).NotTo(HaveOccurred(), "spoke %s tenant-sync-sa get ClusterRole", s.name)
			Expect(crGetOK).To(BeTrue(),
				"spoke %s tenant-sync-sa must get ClusterRole %s (RoleBinding deps preflight)", s.name, crName)

			bindOK, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
				"bind", "rbac.authorization.k8s.io", "clusterroles", "", crName)
			Expect(err).NotTo(HaveOccurred(), "spoke %s tenant-sync-sa bind ClusterRole", s.name)
			Expect(bindOK).To(BeTrue(),
				"spoke %s tenant-sync-sa must bind ClusterRole %s", s.name, crName)

			otherBind, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
				"bind", "rbac.authorization.k8s.io", "clusterroles", "", "cluster-admin")
			Expect(err).NotTo(HaveOccurred(), "spoke %s tenant-sync-sa bind other ClusterRole", s.name)
			Expect(otherBind).To(BeFalse(),
				"spoke %s tenant-sync-sa must not bind ClusterRole cluster-admin", s.name)

			saGetOK, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
				"get", "", "serviceaccounts",
				tenantsync.MultiKueueServiceAccountNamespace,
				tenantsync.MultiKueueServiceAccountName)
			Expect(err).NotTo(HaveOccurred(), "spoke %s tenant-sync-sa get worker SA", s.name)
			Expect(saGetOK).To(BeTrue(),
				"spoke %s tenant-sync-sa must get ServiceAccount %s/%s (deps preflight)",
				s.name, tenantsync.MultiKueueServiceAccountNamespace, tenantsync.MultiKueueServiceAccountName)

			By("asserting tenant-sync-sa can sync registry Secrets in the tenant namespace")
			for _, verb := range []string{"get", "list", "create", "patch", "delete"} {
				allowed, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
					verb, "", "secrets", tenantNS, "")
				Expect(err).NotTo(HaveOccurred(), "spoke %s tenant-sync-sa %s secrets", s.name, verb)
				Expect(allowed).To(BeTrue(),
					"spoke %s tenant-sync-sa must %s secrets in %s", s.name, verb, tenantNS)
			}

			// The ClusterRoleBinding currently grants Secret access across namespaces.
			// TODO(CWE-250): Test denial in an unclaimed namespace once grants are tenant-scoped.
			By("asserting tenant-sync-sa cannot use extra Secret verbs or create Jobs or PipelineRuns")
			for _, check := range []struct {
				verb, group, resource string
			}{
				{"update", "", "secrets"},
				{"deletecollection", "", "secrets"},
				{"watch", "", "secrets"},
				{"create", "batch", "jobs"},
				{"create", "tekton.dev", "pipelineruns"},
			} {
				allowed, err := spokeServiceAccountCan(ctx, s, tenantSyncSpokeSAName,
					check.verb, check.group, check.resource, tenantNS, "")
				Expect(err).NotTo(HaveOccurred(),
					"spoke %s tenant-sync-sa %s %s", s.name, check.verb, check.resource)
				Expect(allowed).To(BeFalse(),
					"spoke %s tenant-sync-sa must not %s %s in %s",
					s.name, check.verb, check.resource, tenantNS)
			}
		}
	})

	// #10720 AC1: PipelineRun in a synced tenant (not multikueue-smoke) dispatches to a spoke.
	It("schedules a PipelineRun from a synced tenant onto a spoke", func() {
		ctx := context.Background()
		tenantNS := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, tenantNS)
		createHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)
		waitManagedNamespaceLocalQueueAndRoleBinding(ctx, tenantNS, tenantSyncTestLocalQueue)

		pr, err := loadSmokePipelineRun()
		Expect(err).NotTo(HaveOccurred())
		pr.Namespace = tenantNS
		Expect(hubClient.Create(ctx, pr)).To(Succeed())
		prName := pr.Name
		Expect(prName).NotTo(BeEmpty())
		DeferCleanup(func(ctx context.Context) {
			Expect(deletePipelineRunIn(ctx, tenantNS, prName)).To(Succeed())
		})

		Eventually(func(g Gomega) {
			got := &pipelinev1.PipelineRun{}
			g.Expect(hubClient.Get(ctx, types.NamespacedName{
				Namespace: tenantNS, Name: prName,
			}, got)).To(Succeed())
			g.Expect(got.Spec.ManagedBy).NotTo(BeNil())
			g.Expect(*got.Spec.ManagedBy).To(Equal(multiKueueManagedBy))
		}).WithTimeout(2 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())

		Eventually(func(g Gomega) {
			var list kueuev1beta2.WorkloadList
			g.Expect(hubClient.List(ctx, &list, crclient.InNamespace(tenantNS))).To(Succeed())
			wl := workloadForPipelineRun(&list, prName)
			g.Expect(wl).NotTo(BeNil())
			g.Expect(conditionIsTrue(wl.Status.Conditions, kueuev1beta2.WorkloadAdmitted)).To(BeTrue())
		}).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		Eventually(func(g Gomega) {
			bySpoke, hub := pipelineRunPodCountsIn(g, tenantNS, prName)
			spokesWithPods := 0
			for _, n := range bySpoke {
				if n > 0 {
					spokesWithPods++
				}
			}
			g.Expect(spokesWithPods).To(Equal(1), "pod counts=%v", bySpoke)
			g.Expect(hub).To(BeNumerically("==", 0))
		}).WithTimeout(7*time.Minute + 30*time.Second).WithPolling(5 * time.Second).Should(Succeed())

		Eventually(func(g Gomega) {
			got := &pipelinev1.PipelineRun{}
			g.Expect(hubClient.Get(ctx, types.NamespacedName{
				Namespace: tenantNS, Name: prName,
			}, got)).To(Succeed())
			g.Expect(pipelineRunFailed(got)).NotTo(BeTrue())
			g.Expect(pipelineRunSucceeded(got)).To(BeTrue())
		}).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
	})

	// #10709 ACs 3–4: LQ delete GCs managed spoke copies (unmanaged left alone);
	// hub Namespace delete removes managed spoke Namespaces. Label removal does
	// not delete a managed spoke copy while the hub Namespace still exists.
	It("GCs managed LocalQueues and Namespaces; preserves unmanaged queues and unlabeled managed NS", func() {
		ctx := context.Background()
		tenantNS := uniqueTenantSyncNS()
		createHubTenantNamespace(ctx, tenantNS)
		createHubLocalQueue(ctx, tenantNS, tenantSyncTestLocalQueue)
		waitManagedNamespaceLocalQueueAndRoleBinding(ctx, tenantNS, tenantSyncTestLocalQueue)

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

	// #10720 AC2: syncer copies the annotated PaC git-auth Secret hub→spoke.
	// Kind stand-in: pre-created Secret + annotation (not a real PaC webhook).
	It("syncs a PaC git-auth Secret to the spoke for an annotated MultiKueue PipelineRun", func() {
		ctx := context.Background()
		secretName := fmt.Sprintf("pac-git-auth-%d", time.Now().UnixNano())
		hubSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: smokeNamespace,
			},
			Type: corev1.SecretTypeBasicAuth,
			StringData: map[string]string{
				"username": "syncer-smoke-user",
				"password": "syncer-smoke-token",
			},
		}
		Expect(hubClient.Create(ctx, hubSecret)).To(Succeed())
		DeferCleanup(func() {
			_ = crclient.IgnoreNotFound(hubClient.Delete(context.Background(), hubSecret))
			for _, s := range spokes {
				_ = crclient.IgnoreNotFound(s.client.Delete(context.Background(), &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: smokeNamespace},
				}))
			}
		})

		pr, err := loadSmokePipelineRun()
		Expect(err).NotTo(HaveOccurred())
		if pr.Annotations == nil {
			pr.Annotations = map[string]string{}
		}
		pr.Annotations[pacGitAuthSecretAnnotation] = secretName
		Expect(hubClient.Create(ctx, pr)).To(Succeed())
		prName := pr.Name
		Expect(prName).NotTo(BeEmpty())
		DeferCleanup(func(ctx context.Context) {
			Expect(deletePipelineRun(ctx, prName)).To(Succeed())
		})

		var winner string
		Eventually(func(g Gomega) {
			bySpoke, hubPods := pipelineRunPodCounts(g, prName)
			g.Expect(hubPods).To(BeNumerically("==", 0))
			found := make([]string, 0, 1)
			for name, n := range bySpoke {
				if n > 0 {
					found = append(found, name)
				}
			}
			g.Expect(found).To(HaveLen(1), "pod counts=%v", bySpoke)
			winner = found[0]
		}).WithTimeout(7*time.Minute + 30*time.Second).WithPolling(5 * time.Second).Should(Succeed())

		var spokeClient crclient.Client
		for i := range spokes {
			if spokes[i].name == winner {
				spokeClient = spokes[i].client
				break
			}
		}
		Expect(spokeClient).NotTo(BeNil(), "winner spoke %s", winner)

		Eventually(func(g Gomega) {
			got := &corev1.Secret{}
			g.Expect(spokeClient.Get(ctx, types.NamespacedName{
				Name: secretName, Namespace: smokeNamespace,
			}, got)).To(Succeed(), "spoke %s missing synced Secret", winner)
			g.Expect(got.Type).To(Equal(corev1.SecretTypeBasicAuth))
			g.Expect(string(got.Data["username"])).To(Equal("syncer-smoke-user"))
			g.Expect(string(got.Data["password"])).To(Equal("syncer-smoke-token"))
		}).WithTimeout(2 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())

		By("asserting the PaC git-auth Secret is absent on idle (non-executing) spokes")
		for _, s := range spokes {
			if s.name == winner {
				continue
			}
			err := s.client.Get(ctx, types.NamespacedName{
				Name: secretName, Namespace: smokeNamespace,
			}, &corev1.Secret{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue(),
				"spoke %s must not have Secret/%s (only executing spoke %s): %v",
				s.name, secretName, winner, err)
		}

		GinkgoWriter.Printf("  synced Secret/%s to spoke %s for PipelineRun %s\n",
			secretName, winner, prName)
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
	waitManagedNamespaceLocalQueueAndRoleBinding(ctx, namespace, localQueue)
}

func waitManagedNamespaceLocalQueueAndRoleBinding(ctx context.Context, namespace, localQueue string) {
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

			gotRB := &rbacv1.RoleBinding{}
			g.Expect(s.client.Get(ctx, types.NamespacedName{
				Name: tenantsync.MultiKueueWorkloadRoleBindingName, Namespace: namespace,
			}, gotRB)).To(Succeed(), "spoke %s missing MultiKueue RoleBinding", s.name)
			g.Expect(gotRB.Annotations[tenantsync.AnnotationManagedBy]).To(Equal(tenantsync.ManagedByValue),
				"spoke %s RoleBinding managed-by", s.name)
			g.Expect(gotRB.RoleRef.Name).To(Equal(tenantsync.MultiKueueWorkloadClusterRoleName))
			g.Expect(gotRB.Subjects).To(Equal([]rbacv1.Subject{{
				Kind:      rbacv1.ServiceAccountKind,
				Name:      tenantsync.MultiKueueServiceAccountName,
				Namespace: tenantsync.MultiKueueServiceAccountNamespace,
			}}))
		}
	}).WithTimeout(tenantSyncScheduleWait).WithPolling(5 * time.Second).Should(Succeed())
}

// tenantSyncSpokeSAName is the Kind bootstrap sync identity
// (dependencies/multicluster-local/rbac/tenant-sync-sa.yaml).
const tenantSyncSpokeSAName = "tenant-sync-sa"

// spokeSACan runs a SelfSubjectAccessReview as kueue-system/multikueue-sa on a spoke.
func spokeSACan(ctx context.Context, s spokeTarget, verb, group, resource, namespace string) (bool, error) {
	return spokeServiceAccountCan(ctx, s, tenantsync.MultiKueueServiceAccountName,
		verb, group, resource, namespace, "")
}

// spokeServiceAccountCan runs a SelfSubjectAccessReview as kueue-system/<saName>.
// name is optional (empty for create / un-named checks; set for resourceNames rules).
func spokeServiceAccountCan(
	ctx context.Context, s spokeTarget, saName, verb, group, resource, namespace, name string,
) (bool, error) {
	return impersonatedSACan(ctx, s.context, "spoke "+s.name,
		tenantsync.MultiKueueServiceAccountNamespace, saName,
		verb, group, resource, namespace, name)
}

// hubServiceAccountCan runs a SelfSubjectAccessReview as <ns>/<sa> on the hub.
func hubServiceAccountCan(
	ctx context.Context, saNS, saName, verb, group, resource, namespace, name string,
) (bool, error) {
	return impersonatedSACan(ctx, defaultHubContext, "hub",
		saNS, saName, verb, group, resource, namespace, name)
}

func impersonatedSACan(
	ctx context.Context, kubeContext, label, saNS, saName, verb, group, resource, namespace, name string,
) (bool, error) {
	restCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext},
	).ClientConfig()
	if err != nil {
		return false, fmt.Errorf("%s rest config: %w", label, err)
	}
	impCfg := rest.CopyConfig(restCfg)
	impCfg.Impersonate.UserName = "system:serviceaccount:" + saNS + ":" + saName
	impKube, err := kubernetes.NewForConfig(impCfg)
	if err != nil {
		return false, fmt.Errorf("%s impersonating %s/%s: %w", label, saNS, saName, err)
	}
	sar := &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: namespace,
				Verb:      verb,
				Group:     group,
				Resource:  resource,
				Name:      name,
			},
		},
	}
	out, err := impKube.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, sar, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("%s SelfSubjectAccessReview as %s/%s: %w", label, saNS, saName, err)
	}
	return out.Status.Allowed, nil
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
	return pipelineRunPodCountsIn(g, smokeNamespace, pipelineRunName)
}

func pipelineRunPodCountsIn(g Gomega, namespace, pipelineRunName string) (bySpoke map[string]int, hubPods int) {
	listOpts := []crclient.ListOption{
		crclient.InNamespace(namespace),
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
