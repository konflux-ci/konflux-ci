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

package rbac

import (
	"context"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	securityv1 "github.com/openshift/api/security/v1"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/buildservice"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/integrationservice"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	operatorrbac "github.com/konflux-ci/konflux-ci/operator/internal/rbac"
	"github.com/konflux-ci/konflux-ci/operator/pkg/clusterinfo"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	adminBatchClusterRole            = "konflux-admin-user-actions-batch"
	adminCoreClusterRole             = "konflux-admin-user-actions-core"
	kueueVisibilityClusterRole       = "konflux-kueue-visibility"
	releaserBotClusterRole           = "konflux-releaser-bot-actions"
	selfAccessClusterRole            = "konflux-self-access-reviewer"
	pipelinesRunnerClusterRoleName   = "appstudio-pipelines-runner"
	integrationRunnerClusterRoleName = "konflux-integration-runner"
	integrationRunnerJobsRoleName    = "konflux-integration-runner-jobs"
	pipelinesSCCName                 = "appstudio-pipelines-scc"
)

// rbacMockDiscoveryClient implements clusterinfo.DiscoveryClient for testing.
type rbacMockDiscoveryClient struct {
	resources     map[string]*metav1.APIResourceList
	serverVersion *version.Info
}

func (m *rbacMockDiscoveryClient) ServerResourcesForGroupVersion(groupVersion string) (*metav1.APIResourceList, error) {
	if list, ok := m.resources[groupVersion]; ok {
		return list, nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: groupVersion}, "")
}

func (m *rbacMockDiscoveryClient) ServerVersion() (*version.Info, error) {
	if m.serverVersion == nil {
		return &version.Info{GitVersion: "v1.29.0"}, nil
	}
	return m.serverVersion, nil
}

func alwaysAppliedRBACClusterRoles() []client.Object {
	names, err := operatorrbac.EmbeddedClusterRoles(manifests.RBAC)
	Expect(err).NotTo(HaveOccurred())
	children := make([]client.Object, 0, len(names))
	for _, name := range names {
		if name == integrationRunnerJobsRoleName {
			continue // spoke-only; cleaned separately when created
		}
		children = append(children, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}})
	}
	return children
}

var _ = Describe("KonfluxRBAC Controller", func() {
	startManagerWithClusterInfo := func(clusterInfo *clusterinfo.Info) {
		mgrCtx, mgrCancel := context.WithCancel(testEnv.Ctx)
		mgr := testutil.NewTestManager(testEnv)
		Expect((&KonfluxRBACReconciler{
			Client:      mgr.GetClient(),
			Scheme:      mgr.GetScheme(),
			ObjectStore: objectStore,
			ClusterInfo: clusterInfo,
		}).SetupWithManager(mgr)).To(Succeed())
		waitForStop := testutil.StartManagerWithContext(mgrCtx, mgr)
		DeferCleanup(func() {
			mgrCancel()
			waitForStop()
		})
	}

	newRBAC := func(installType ...konfluxv1alpha1.InstallationType) *konfluxv1alpha1.KonfluxRBAC {
		cr := &konfluxv1alpha1.KonfluxRBAC{
			ObjectMeta: metav1.ObjectMeta{Name: CRName},
		}
		if len(installType) > 0 {
			cr.Spec.InstallationType = installType[0]
		}
		return cr
	}

	waitRBACReady := func(ctx context.Context) {
		Eventually(func(g Gomega) {
			cr := &konfluxv1alpha1.KonfluxRBAC{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, cr)).To(Succeed())
			g.Expect(condition.IsConditionTrue(cr, condition.TypeReady)).To(BeTrue())
		}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
	}

	Context("When reconciling a resource", func() {
		It("should successfully reconcile the resource", func(ctx context.Context) {
			startManagerWithClusterInfo(nil)

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, alwaysAppliedRBACClusterRoles()...)

			waitRBACReady(ctx)

			By("verifying representative ClusterRoles were created")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: adminBatchClusterRole}, &rbacv1.ClusterRole{})).To(Succeed())
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: releaserBotClusterRole}, &rbacv1.ClusterRole{})).To(Succeed())
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: selfAccessClusterRole}, &rbacv1.ClusterRole{})).To(Succeed())
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesRunnerClusterRoleName}, &rbacv1.ClusterRole{})).To(Succeed())
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerClusterRoleName}, &rbacv1.ClusterRole{})).To(Succeed())

			By("verifying spoke-only jobs ClusterRole is not created when installationType defaults to standard")
			err := k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerJobsRoleName}, &rbacv1.ClusterRole{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})
	})

	Context("Runner ClusterRoles", func() {
		It("creates hub runner ClusterRoles on standard installation", func(ctx context.Context) {
			startManagerWithClusterInfo(nil)

			rbacRes := newRBAC(konfluxv1alpha1.InstallationTypeStandard)
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, alwaysAppliedRBACClusterRoles()...)

			waitRBACReady(ctx)

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesRunnerClusterRoleName}, &rbacv1.ClusterRole{})).To(Succeed())
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerClusterRoleName}, &rbacv1.ClusterRole{})).To(Succeed())
			err := k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerJobsRoleName}, &rbacv1.ClusterRole{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue())
		})

		It("creates spoke-only jobs ClusterRole when installationType is spoke", func(ctx context.Context) {
			startManagerWithClusterInfo(nil)

			rbacRes := newRBAC(konfluxv1alpha1.InstallationTypeSpoke)
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			children := append(alwaysAppliedRBACClusterRoles(),
				&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: integrationRunnerJobsRoleName}},
			)
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, children...)

			waitRBACReady(ctx)

			Eventually(func(g Gomega) {
				cr := &rbacv1.ClusterRole{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerJobsRoleName}, cr)).To(Succeed())
				g.Expect(cr.Labels).To(HaveKeyWithValue(constant.KonfluxOwnerLabel, CRName))
				g.Expect(cr.Labels).To(HaveKeyWithValue(constant.KonfluxComponentLabel, string(manifests.RBAC)))
				g.Expect(cr.Labels).To(HaveKeyWithValue(constant.InstallationTypesLabel, "spoke"))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("keeps spoke-only jobs ClusterRole without a parent Konflux CR", func(ctx context.Context) {
			startManagerWithClusterInfo(nil)

			rbacRes := newRBAC(konfluxv1alpha1.InstallationTypeSpoke)
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			children := append(alwaysAppliedRBACClusterRoles(),
				&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: integrationRunnerJobsRoleName}},
			)
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, children...)

			waitRBACReady(ctx)

			By("forcing another reconcile while no parent Konflux exists")
			Eventually(func(g Gomega) {
				current := &konfluxv1alpha1.KonfluxRBAC{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, current)).To(Succeed())
				if current.Annotations == nil {
					current.Annotations = map[string]string{}
				}
				current.Annotations["test.konflux-ci.dev/requeue"] = time.Now().Format(time.RFC3339Nano)
				g.Expect(k8sClient.Update(ctx, current)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			waitRBACReady(ctx)

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerJobsRoleName}, &rbacv1.ClusterRole{})).To(Succeed())
		})

		It("removes spoke-only jobs ClusterRole when switching from spoke to standard", func(ctx context.Context) {
			startManagerWithClusterInfo(nil)

			rbacRes := newRBAC(konfluxv1alpha1.InstallationTypeSpoke)
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			children := append(alwaysAppliedRBACClusterRoles(),
				&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: integrationRunnerJobsRoleName}},
			)
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, children...)

			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerJobsRoleName}, &rbacv1.ClusterRole{})).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("switching KonfluxRBAC Spec.installationType to standard")
			Eventually(func(g Gomega) {
				current := &konfluxv1alpha1.KonfluxRBAC{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, current)).To(Succeed())
				current.Spec.InstallationType = konfluxv1alpha1.InstallationTypeStandard
				g.Expect(k8sClient.Update(ctx, current)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerJobsRoleName}, &rbacv1.ClusterRole{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesRunnerClusterRoleName}, &rbacv1.ClusterRole{})).To(Succeed())
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: integrationRunnerClusterRoleName}, &rbacv1.ClusterRole{})).To(Succeed())
		})
	})

	Context("OpenShift SecurityContextConstraints", func() {
		sccExists := func() bool {
			return k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, &securityv1.SecurityContextConstraints{}) == nil
		}

		It("creates SCC when running on OpenShift", func(ctx context.Context) {
			openShiftClusterInfo, err := clusterinfo.DetectWithClient(&rbacMockDiscoveryClient{
				resources: map[string]*metav1.APIResourceList{
					"config.openshift.io/v1": {
						APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}},
					},
				},
				serverVersion: &version.Info{GitVersion: "v1.29.0"},
			})
			Expect(err).NotTo(HaveOccurred())
			startManagerWithClusterInfo(openShiftClusterInfo)

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, append(alwaysAppliedRBACClusterRoles(),
				&securityv1.SecurityContextConstraints{ObjectMeta: metav1.ObjectMeta{Name: pipelinesSCCName}},
			)...)

			Eventually(sccExists).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(BeTrue())
		})

		It("does not create SCC when not running on OpenShift", func(ctx context.Context) {
			defaultClusterInfo, err := clusterinfo.DetectWithClient(&rbacMockDiscoveryClient{
				resources:     map[string]*metav1.APIResourceList{},
				serverVersion: &version.Info{GitVersion: "v1.29.0"},
			})
			Expect(err).NotTo(HaveOccurred())
			startManagerWithClusterInfo(defaultClusterInfo)

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, alwaysAppliedRBACClusterRoles()...)

			waitRBACReady(ctx)
			Expect(sccExists()).To(BeFalse())
		})

		It("does not create SCC when ClusterInfo is nil", func(ctx context.Context) {
			startManagerWithClusterInfo(nil)

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, alwaysAppliedRBACClusterRoles()...)

			waitRBACReady(ctx)
			Expect(sccExists()).To(BeFalse())
		})

		It("recreates SCC when deleted on OpenShift", func(ctx context.Context) {
			openShiftClusterInfo, err := clusterinfo.DetectWithClient(&rbacMockDiscoveryClient{
				resources: map[string]*metav1.APIResourceList{
					"config.openshift.io/v1": {
						APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}},
					},
				},
				serverVersion: &version.Info{GitVersion: "v1.29.0"},
			})
			Expect(err).NotTo(HaveOccurred())
			startManagerWithClusterInfo(openShiftClusterInfo)

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, append(alwaysAppliedRBACClusterRoles(),
				&securityv1.SecurityContextConstraints{ObjectMeta: metav1.ObjectMeta{Name: pipelinesSCCName}},
			)...)

			Eventually(sccExists).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(BeTrue())

			Expect(k8sClient.Delete(ctx, &securityv1.SecurityContextConstraints{
				ObjectMeta: metav1.ObjectMeta{Name: pipelinesSCCName},
			})).To(Succeed())

			Eventually(func(g Gomega) {
				scc := &securityv1.SecurityContextConstraints{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, scc)).To(Succeed())
				g.Expect(scc.Labels).To(HaveKeyWithValue(constant.KonfluxOwnerLabel, CRName))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("restores SCC fields when modified on OpenShift", func(ctx context.Context) {
			openShiftClusterInfo, err := clusterinfo.DetectWithClient(&rbacMockDiscoveryClient{
				resources: map[string]*metav1.APIResourceList{
					"config.openshift.io/v1": {
						APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}},
					},
				},
				serverVersion: &version.Info{GitVersion: "v1.29.0"},
			})
			Expect(err).NotTo(HaveOccurred())
			startManagerWithClusterInfo(openShiftClusterInfo)

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, append(alwaysAppliedRBACClusterRoles(),
				&securityv1.SecurityContextConstraints{ObjectMeta: metav1.ObjectMeta{Name: pipelinesSCCName}},
			)...)

			var originalPriority *int32
			var originalReadOnly bool
			Eventually(func(g Gomega) {
				scc := &securityv1.SecurityContextConstraints{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, scc)).To(Succeed())
				g.Expect(scc.Priority).NotTo(BeNil())
				originalPriority = scc.Priority
				originalReadOnly = scc.ReadOnlyRootFilesystem
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				scc := &securityv1.SecurityContextConstraints{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, scc)).To(Succeed())
				drifted := int32(99)
				scc.Priority = &drifted
				scc.ReadOnlyRootFilesystem = !originalReadOnly
				g.Expect(k8sClient.Update(ctx, scc)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				scc := &securityv1.SecurityContextConstraints{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, scc)).To(Succeed())
				g.Expect(scc.Priority).NotTo(BeNil())
				g.Expect(*scc.Priority).To(Equal(*originalPriority))
				g.Expect(scc.ReadOnlyRootFilesystem).To(Equal(originalReadOnly))
				g.Expect(scc.Labels).To(HaveKeyWithValue(constant.KonfluxOwnerLabel, CRName))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("does not recreate SCC when deleted on non-OpenShift", func(ctx context.Context) {
			startManagerWithClusterInfo(nil)

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			scc := &securityv1.SecurityContextConstraints{
				ObjectMeta: metav1.ObjectMeta{Name: pipelinesSCCName},
			}
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, append(alwaysAppliedRBACClusterRoles(), scc)...)
			waitRBACReady(ctx)

			Expect(k8sClient.Create(ctx, scc)).To(Succeed())

			Expect(k8sClient.Delete(ctx, scc)).To(Succeed())
			Eventually(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, &securityv1.SecurityContextConstraints{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			// No Owns(SCC) watch on non-OpenShift, so the object stays gone.
			Consistently(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, &securityv1.SecurityContextConstraints{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}).WithTimeout(2 * time.Second).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})
	})

	Context("Self-healing", func() {
		DescribeTable("recreates ClusterRole when deleted",
			func(ctx context.Context, roleName string) {
				startManagerWithClusterInfo(nil)

				rbacRes := newRBAC()
				Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
				testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, alwaysAppliedRBACClusterRoles()...)

				crNN := types.NamespacedName{Name: roleName}

				Eventually(func(g Gomega) {
					g.Expect(k8sClient.Get(ctx, crNN, &rbacv1.ClusterRole{})).To(Succeed())
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				Expect(k8sClient.Delete(ctx, &rbacv1.ClusterRole{
					ObjectMeta: metav1.ObjectMeta{Name: crNN.Name},
				})).To(Succeed())

				Eventually(func(g Gomega) {
					cr := &rbacv1.ClusterRole{}
					g.Expect(k8sClient.Get(ctx, crNN, cr)).To(Succeed())
					g.Expect(cr.Labels).To(HaveKeyWithValue(constant.KonfluxOwnerLabel, CRName))
					g.Expect(cr.Labels).To(HaveKeyWithValue(constant.KonfluxComponentLabel, string(manifests.RBAC)))
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			},
			Entry("admin-user-actions-core", adminCoreClusterRole),
			Entry("kueue-visibility", kueueVisibilityClusterRole),
			Entry("releaser-bot-actions", releaserBotClusterRole),
			Entry("self-access-reviewer", selfAccessClusterRole),
			Entry("appstudio-pipelines-runner", pipelinesRunnerClusterRoleName),
			Entry("konflux-integration-runner", integrationRunnerClusterRoleName),
		)
	})

	Context("Drift correction", func() {
		DescribeTable("restores ClusterRole rules when modified",
			func(ctx context.Context, roleName string) {
				startManagerWithClusterInfo(nil)

				rbacRes := newRBAC()
				Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
				testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, alwaysAppliedRBACClusterRoles()...)

				crNN := types.NamespacedName{Name: roleName}

				var originalRules []rbacv1.PolicyRule
				Eventually(func(g Gomega) {
					cr := &rbacv1.ClusterRole{}
					g.Expect(k8sClient.Get(ctx, crNN, cr)).To(Succeed())
					g.Expect(cr.Rules).NotTo(BeEmpty())
					originalRules = cr.Rules
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				Eventually(func(g Gomega) {
					cr := &rbacv1.ClusterRole{}
					g.Expect(k8sClient.Get(ctx, crNN, cr)).To(Succeed())
					cr.Rules = []rbacv1.PolicyRule{{
						APIGroups: []string{""},
						Resources: []string{"pods"},
						Verbs:     []string{"delete"},
					}}
					g.Expect(k8sClient.Update(ctx, cr)).To(Succeed())
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				Eventually(func(g Gomega) {
					cr := &rbacv1.ClusterRole{}
					g.Expect(k8sClient.Get(ctx, crNN, cr)).To(Succeed())
					g.Expect(cr.Rules).To(Equal(originalRules))
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			},
			Entry("admin-user-actions-core", adminCoreClusterRole),
			Entry("kueue-visibility", kueueVisibilityClusterRole),
			Entry("releaser-bot-actions", releaserBotClusterRole),
			Entry("self-access-reviewer", selfAccessClusterRole),
			Entry("appstudio-pipelines-runner", pipelinesRunnerClusterRoleName),
			Entry("konflux-integration-runner", integrationRunnerClusterRoleName),
		)
	})

	Context("Upgrade ownership adoption", func() {
		// embeddedRunnerDep returns a deep copy of a migratable RBAC manifest object
		// (GVK + spec) so ApplyOwned SSA works against envtest.
		embeddedRunnerDep := func(name string) client.Object {
			objects, err := objectStore.GetForComponent(manifests.RBAC)
			Expect(err).NotTo(HaveOccurred())
			for _, obj := range objects {
				if obj.GetName() == name {
					return obj
				}
			}
			Fail("embedded RBAC manifest missing " + name)
			return nil
		}

		seedOwnedBy := func(ctx context.Context, owner client.Object, component, fieldManager string, obj client.Object) {
			Expect(k8sClient.Create(ctx, owner)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, owner)
			// Refresh UID for SetControllerReference.
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(owner), owner)).To(Succeed())

			tc := tracking.NewClientWithOwnership(k8sClient, tracking.OwnershipConfig{
				Owner:             owner,
				OwnerLabelKey:     constant.KonfluxOwnerLabel,
				ComponentLabelKey: constant.KonfluxComponentLabel,
				Component:         component,
				FieldManager:      fieldManager,
			})
			Expect(tc.ApplyOwned(ctx, obj)).To(Succeed())
		}

		assertSoleRBACController := func(g Gomega, obj client.Object) {
			g.Expect(obj.GetLabels()).To(HaveKeyWithValue(constant.KonfluxOwnerLabel, CRName))
			g.Expect(obj.GetLabels()).To(HaveKeyWithValue(constant.KonfluxComponentLabel, string(manifests.RBAC)))
			var rbacControllers, foreignControllers int
			for _, ref := range obj.GetOwnerReferences() {
				if ref.Controller == nil || !*ref.Controller {
					continue
				}
				if ref.Kind == crKind && ref.Name == CRName {
					rbacControllers++
					continue
				}
				foreignControllers++
			}
			g.Expect(rbacControllers).To(Equal(1), "expected sole KonfluxRBAC controller owner")
			g.Expect(foreignControllers).To(Equal(0), "expected no legacy controller owners")
		}

		DescribeTable("naive ApplyOwned fails with dual controller owners",
			func(ctx context.Context, name string, owner client.Object, component, fieldManager string) {
				obj := embeddedRunnerDep(name)
				seedOwnedBy(ctx, owner, component, fieldManager, obj.DeepCopyObject().(client.Object))
				DeferCleanup(testutil.DeleteAndWait, k8sClient, obj)

				rbacOwner := &konfluxv1alpha1.KonfluxRBAC{ObjectMeta: metav1.ObjectMeta{Name: CRName}}
				Expect(k8sClient.Create(ctx, rbacOwner)).To(Succeed())
				DeferCleanup(testutil.DeleteAndWait, k8sClient, rbacOwner)
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, rbacOwner)).To(Succeed())

				tc := tracking.NewClientWithOwnership(k8sClient, tracking.OwnershipConfig{
					Owner:             rbacOwner,
					OwnerLabelKey:     constant.KonfluxOwnerLabel,
					ComponentLabelKey: constant.KonfluxComponentLabel,
					Component:         string(manifests.RBAC),
					FieldManager:      FieldManager,
				})
				err := tc.ApplyOwned(ctx, embeddedRunnerDep(name))
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("Only one reference can have Controller set"))
			},
			Entry("appstudio-pipelines-runner", pipelinesRunnerClusterRoleName,
				&konfluxv1alpha1.KonfluxBuildService{ObjectMeta: metav1.ObjectMeta{Name: buildservice.CRName}},
				string(manifests.BuildService), buildservice.FieldManager),
			Entry("konflux-integration-runner", integrationRunnerClusterRoleName,
				&konfluxv1alpha1.KonfluxIntegrationService{ObjectMeta: metav1.ObjectMeta{Name: integrationservice.CRName}},
				string(manifests.Integration), integrationservice.FieldManager),
			Entry("appstudio-pipelines-scc", pipelinesSCCName,
				&konfluxv1alpha1.KonfluxBuildService{ObjectMeta: metav1.ObjectMeta{Name: buildservice.CRName}},
				string(manifests.BuildService), buildservice.FieldManager),
		)

		DescribeTable("reconciler adopts allowlisted legacy-owned resources",
			func(ctx context.Context, name string, getLive func() client.Object, owner client.Object, component, fieldManager string, openShift bool) {
				obj := embeddedRunnerDep(name)
				seedOwnedBy(ctx, owner, component, fieldManager, obj.DeepCopyObject().(client.Object))
				DeferCleanup(testutil.DeleteAndWait, k8sClient, obj)

				var clusterInfo *clusterinfo.Info
				if openShift {
					var err error
					clusterInfo, err = clusterinfo.DetectWithClient(&rbacMockDiscoveryClient{
						resources: map[string]*metav1.APIResourceList{
							"config.openshift.io/v1": {
								APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}},
							},
						},
						serverVersion: &version.Info{GitVersion: "v1.29.0"},
					})
					Expect(err).NotTo(HaveOccurred())
				}
				startManagerWithClusterInfo(clusterInfo)

				rbacRes := newRBAC()
				Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
				children := alwaysAppliedRBACClusterRoles()
				if openShift {
					children = append(children, &securityv1.SecurityContextConstraints{
						ObjectMeta: metav1.ObjectMeta{Name: pipelinesSCCName},
					})
				}
				testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, children...)

				Eventually(func(g Gomega) {
					live := getLive()
					g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, live)).To(Succeed())
					assertSoleRBACController(g, live)
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				By("self-healing after delete post-adopt")
				toDelete := getLive()
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, toDelete)).To(Succeed())
				Expect(k8sClient.Delete(ctx, toDelete)).To(Succeed())
				Eventually(func(g Gomega) {
					live := getLive()
					g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, live)).To(Succeed())
					assertSoleRBACController(g, live)
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				if _, isClusterRole := getLive().(*rbacv1.ClusterRole); isClusterRole {
					By("self-healing after rule drift post-adopt")
					var originalRules []rbacv1.PolicyRule
					Eventually(func(g Gomega) {
						cr := &rbacv1.ClusterRole{}
						g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, cr)).To(Succeed())
						g.Expect(cr.Rules).NotTo(BeEmpty())
						originalRules = cr.Rules
					}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

					Eventually(func(g Gomega) {
						cr := &rbacv1.ClusterRole{}
						g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, cr)).To(Succeed())
						cr.Rules = []rbacv1.PolicyRule{{
							APIGroups: []string{""},
							Resources: []string{"pods"},
							Verbs:     []string{"delete"},
						}}
						g.Expect(k8sClient.Update(ctx, cr)).To(Succeed())
					}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

					Eventually(func(g Gomega) {
						cr := &rbacv1.ClusterRole{}
						g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, cr)).To(Succeed())
						g.Expect(cr.Rules).To(Equal(originalRules))
						assertSoleRBACController(g, cr)
					}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
				}
			},
			Entry("appstudio-pipelines-runner", pipelinesRunnerClusterRoleName,
				func() client.Object { return &rbacv1.ClusterRole{} },
				&konfluxv1alpha1.KonfluxBuildService{ObjectMeta: metav1.ObjectMeta{Name: buildservice.CRName}},
				string(manifests.BuildService), buildservice.FieldManager, false),
			Entry("konflux-integration-runner", integrationRunnerClusterRoleName,
				func() client.Object { return &rbacv1.ClusterRole{} },
				&konfluxv1alpha1.KonfluxIntegrationService{ObjectMeta: metav1.ObjectMeta{Name: integrationservice.CRName}},
				string(manifests.Integration), integrationservice.FieldManager, false),
			Entry("appstudio-pipelines-scc", pipelinesSCCName,
				func() client.Object { return &securityv1.SecurityContextConstraints{} },
				&konfluxv1alpha1.KonfluxBuildService{ObjectMeta: metav1.ObjectMeta{Name: buildservice.CRName}},
				string(manifests.BuildService), buildservice.FieldManager, true),
		)

		It("re-adopts when a child still has a stale KonfluxRBAC controller UID", func(ctx context.Context) {
			startManagerWithClusterInfo(nil)

			staleUID := types.UID("00000000-0000-0000-0000-0000000000ab")
			seed := embeddedRunnerDep(pipelinesRunnerClusterRoleName)
			seed.SetOwnerReferences([]metav1.OwnerReference{{
				APIVersion: konfluxv1alpha1.GroupVersion.String(),
				Kind:       crKind,
				Name:       CRName,
				UID:        staleUID,
				Controller: ptr.To(true),
			}})
			Expect(k8sClient.Create(ctx, seed)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, seed)

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, alwaysAppliedRBACClusterRoles()...)
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, rbacRes)).To(Succeed())
			Expect(rbacRes.UID).NotTo(Equal(staleUID))

			Eventually(func(g Gomega) {
				live := &rbacv1.ClusterRole{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesRunnerClusterRoleName}, live)).To(Succeed())
				assertSoleRBACController(g, live)
				var controllerUID types.UID
				for _, ref := range live.GetOwnerReferences() {
					if ref.Controller != nil && *ref.Controller && ref.Kind == crKind && ref.Name == CRName {
						controllerUID = ref.UID
					}
				}
				g.Expect(controllerUID).To(Equal(rbacRes.UID))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("adopts OpenShift SCC under the operator ServiceAccount and manager-role", func(ctx context.Context) {
			const (
				operatorNS   = "system"
				operatorSA   = "controller-manager"
				managerRole  = "manager-role"
				managerBind  = "manager-rolebinding"
				unrelatedSCC = "unrelated-test-scc"
			)

			By("installing the generated manager-role bound to the operator ServiceAccount")
			// Namespace need not be fully GC'd in DeferCleanup; envtest Stop wipes the apiserver.
			Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: operatorNS}})).To(Succeed())
			Expect(k8sClient.Create(ctx, &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{Name: operatorSA, Namespace: operatorNS},
			})).To(Succeed())

			roleBytes, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "rbac", "role.yaml"))
			Expect(err).NotTo(HaveOccurred())
			role := &rbacv1.ClusterRole{}
			Expect(yaml.Unmarshal(roleBytes, role)).To(Succeed())
			Expect(role.Name).To(Equal(managerRole))
			Expect(k8sClient.Create(ctx, role)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, role)

			Expect(k8sClient.Create(ctx, &rbacv1.ClusterRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: managerBind},
				RoleRef: rbacv1.RoleRef{
					APIGroup: rbacv1.GroupName,
					Kind:     "ClusterRole",
					Name:     managerRole,
				},
				Subjects: []rbacv1.Subject{{
					Kind:      rbacv1.ServiceAccountKind,
					Name:      operatorSA,
					Namespace: operatorNS,
				}},
			})).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, &rbacv1.ClusterRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: managerBind},
			})

			By("seeding a legacy Build-owned SCC (admin client)")
			seed := embeddedRunnerDep(pipelinesSCCName)
			seedOwnedBy(ctx,
				&konfluxv1alpha1.KonfluxBuildService{ObjectMeta: metav1.ObjectMeta{Name: buildservice.CRName}},
				string(manifests.BuildService), buildservice.FieldManager,
				seed.DeepCopyObject().(client.Object))
			DeferCleanup(testutil.DeleteAndWait, k8sClient, &securityv1.SecurityContextConstraints{
				ObjectMeta: metav1.ObjectMeta{Name: pipelinesSCCName},
			})
			pre := &securityv1.SecurityContextConstraints{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, pre)).To(Succeed())
			seedUID := pre.UID

			unrelated := &securityv1.SecurityContextConstraints{
				ObjectMeta: metav1.ObjectMeta{Name: unrelatedSCC},
				RunAsUser:  securityv1.RunAsUserStrategyOptions{Type: securityv1.RunAsUserStrategyMustRunAsRange},
				SELinuxContext: securityv1.SELinuxContextStrategyOptions{
					Type: securityv1.SELinuxStrategyMustRunAs,
				},
			}
			Expect(k8sClient.Create(ctx, unrelated)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, unrelated)

			By("starting KonfluxRBAC reconciler as the operator ServiceAccount")
			saCfg := rest.CopyConfig(testEnv.Cfg)
			saCfg.Impersonate = rest.ImpersonationConfig{
				UserName: "system:serviceaccount:" + operatorNS + ":" + operatorSA,
				Groups: []string{
					"system:serviceaccounts",
					"system:serviceaccounts:" + operatorNS,
					"system:authenticated",
				},
			}
			clusterInfo, err := clusterinfo.DetectWithClient(&rbacMockDiscoveryClient{
				resources: map[string]*metav1.APIResourceList{
					"config.openshift.io/v1": {
						APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}},
					},
				},
				serverVersion: &version.Info{GitVersion: "v1.29.0"},
			})
			Expect(err).NotTo(HaveOccurred())

			mgrCtx, mgrCancel := context.WithCancel(testEnv.Ctx)
			mgr := testutil.NewTestManagerWithConfig(saCfg)
			Expect((&KonfluxRBACReconciler{
				Client:      mgr.GetClient(),
				Scheme:      mgr.GetScheme(),
				ObjectStore: objectStore,
				ClusterInfo: clusterInfo,
			}).SetupWithManager(mgr)).To(Succeed())
			waitForStop := testutil.StartManagerWithContext(mgrCtx, mgr)
			DeferCleanup(func() {
				mgrCancel()
				waitForStop()
			})

			kubeSA, err := kubernetes.NewForConfig(saCfg)
			Expect(err).NotTo(HaveOccurred())
			assertSCCAccess := func(g Gomega, name, verb string, allowed bool) {
				GinkgoHelper()
				sar, err := kubeSA.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{
					Spec: authv1.SelfSubjectAccessReviewSpec{
						ResourceAttributes: &authv1.ResourceAttributes{
							Group:    securityv1.GroupName,
							Resource: "securitycontextconstraints",
							Name:     name,
							Verb:     verb,
						},
					},
				}, metav1.CreateOptions{})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(sar.Status.Allowed).To(Equal(allowed), "verb=%s name=%s", verb, name)
			}
			Eventually(func(g Gomega) {
				assertSCCAccess(g, pipelinesSCCName, "get", true)
				assertSCCAccess(g, pipelinesSCCName, "patch", true)
				assertSCCAccess(g, pipelinesSCCName, "delete", true)
				assertSCCAccess(g, unrelatedSCC, "get", false)
				assertSCCAccess(g, unrelatedSCC, "patch", false)
				assertSCCAccess(g, unrelatedSCC, "delete", false)
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			rbacRes := newRBAC()
			Expect(k8sClient.Create(ctx, rbacRes)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, rbacRes, append(
				alwaysAppliedRBACClusterRoles(),
				&securityv1.SecurityContextConstraints{ObjectMeta: metav1.ObjectMeta{Name: pipelinesSCCName}},
			)...)

			Eventually(func(g Gomega) {
				live := &securityv1.SecurityContextConstraints{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: pipelinesSCCName}, live)).To(Succeed())
				g.Expect(live.UID).To(Equal(seedUID), "adopt must not recreate the SCC")
				assertSoleRBACController(g, live)
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			waitRBACReady(ctx)
		})
	})
})
