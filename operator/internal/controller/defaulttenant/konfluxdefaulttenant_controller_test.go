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

package defaulttenant

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/internalregistry"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
)

const (
	integrationRunnerSA          = IntegrationRunnerServiceAccountName
	authMaintainerRoleBinding    = "authenticated-konflux-maintainer"
	integrationRunnerRoleBinding = "konflux-integration-runner"
)

func serviceAccountSecretNames(sa *corev1.ServiceAccount) []string {
	names := make([]string, 0, len(sa.Secrets))
	for _, ref := range sa.Secrets {
		names = append(names, ref.Name)
	}
	return names
}

var _ = Describe("KonfluxDefaultTenant Controller", func() {
	Context("When reconciling a resource", Ordered, func() {
		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			})).To(Succeed())

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
				g.Expect(readyCond).NotTo(BeNil())
				g.Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		AfterAll(func() {
			testutil.DeleteAndWait(ctx, k8sClient, &konfluxv1alpha1.KonfluxDefaultTenant{ObjectMeta: metav1.ObjectMeta{Name: CRName}})
		})

		It("should successfully reconcile the resource", func() {
			updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
			readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
			Expect(readyCond).NotTo(BeNil())
			Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
		})

		It("should create the default-tenant namespace", func() {
			ns := &corev1.Namespace{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: DefaultTenantNamespace}, ns)).To(Succeed())
			Expect(ns.Labels).To(HaveKeyWithValue("konflux-ci.dev/type", "tenant"))
		})

		It("should create the konflux-integration-runner ServiceAccount", func() {
			sa := &corev1.ServiceAccount{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      "konflux-integration-runner",
				Namespace: DefaultTenantNamespace,
			}, sa)).To(Succeed())
		})

		It("should create the RoleBindings", func() {
			rb := &rbacv1.RoleBinding{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      "konflux-integration-runner",
				Namespace: DefaultTenantNamespace,
			}, rb)).To(Succeed())
			Expect(rb.RoleRef.Name).To(Equal("konflux-integration-runner"))

			rbAuth := &rbacv1.RoleBinding{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      "authenticated-konflux-maintainer",
				Namespace: DefaultTenantNamespace,
			}, rbAuth)).To(Succeed())
			Expect(rbAuth.RoleRef.Name).To(Equal("konflux-maintainer-user-actions"))
			Expect(rbAuth.Subjects).To(HaveLen(1))
			Expect(rbAuth.Subjects[0].Kind).To(Equal("Group"))
			Expect(rbAuth.Subjects[0].Name).To(Equal("system:authenticated"))
		})

		It("should reconcile when registry source secret appears after default-tenant", func() {
			// Ensure target secret is absent before the source secret event.
			target := &corev1.Secret{}
			err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      RegistryCredentialsSecretName,
				Namespace: DefaultTenantNamespace,
			}, target)
			Expect(apierrors.IsNotFound(err)).To(BeTrue())

			registry := &konfluxv1alpha1.KonfluxInternalRegistry{
				ObjectMeta: metav1.ObjectMeta{Name: internalregistry.CRName},
			}
			Expect(k8sClient.Create(ctx, registry)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, registry)

			Expect(k8sClient.Create(ctx, &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: RegistrySourceSecretNamespace},
			})).To(Succeed())

			source := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      RegistrySourceSecretName,
					Namespace: RegistrySourceSecretNamespace,
				},
				Type: corev1.SecretTypeDockerConfigJson,
				Data: map[string][]byte{
					corev1.DockerConfigJsonKey: []byte(`{"auths":{"registry-service.kind-registry":{"auth":"abc"}}}`),
				},
			}
			Expect(k8sClient.Create(ctx, source)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, source)

			// Source secret watch should enqueue KonfluxDefaultTenant reconcile.
			Eventually(func(g Gomega) {
				got := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      RegistryCredentialsSecretName,
					Namespace: DefaultTenantNamespace,
				}, got)).To(Succeed())
				g.Expect(got.Data).To(HaveKey(corev1.DockerConfigJsonKey))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})
	})

	Context("Self-healing", func() {
		It("recreates ServiceAccount when deleted", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			saNN := types.NamespacedName{Name: integrationRunnerSA, Namespace: DefaultTenantNamespace}

			By("waiting for initial ServiceAccount creation")
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, saNN, &corev1.ServiceAccount{})).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("deleting the ServiceAccount")
			Expect(k8sClient.Delete(ctx, &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{Name: saNN.Name, Namespace: saNN.Namespace},
			})).To(Succeed())

			By("verifying the ServiceAccount is recreated with ownership labels")
			Eventually(func(g Gomega) {
				sa := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, sa)).To(Succeed())
				g.Expect(sa.Labels).To(HaveKey(constant.KonfluxOwnerLabel))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		DescribeTable("recreates RoleBinding when deleted",
			func(ctx context.Context, rbName string) {
				cr := &konfluxv1alpha1.KonfluxDefaultTenant{
					ObjectMeta: metav1.ObjectMeta{Name: CRName},
				}
				Expect(k8sClient.Create(ctx, cr)).To(Succeed())
				DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

				rbNN := types.NamespacedName{Name: rbName, Namespace: DefaultTenantNamespace}

				By("waiting for initial RoleBinding creation")
				Eventually(func(g Gomega) {
					g.Expect(k8sClient.Get(ctx, rbNN, &rbacv1.RoleBinding{})).To(Succeed())
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				By("deleting the RoleBinding")
				Expect(k8sClient.Delete(ctx, &rbacv1.RoleBinding{
					ObjectMeta: metav1.ObjectMeta{Name: rbNN.Name, Namespace: rbNN.Namespace},
				})).To(Succeed())

				By("verifying the RoleBinding is recreated with ownership labels")
				Eventually(func(g Gomega) {
					rb := &rbacv1.RoleBinding{}
					g.Expect(k8sClient.Get(ctx, rbNN, rb)).To(Succeed())
					g.Expect(rb.Labels).To(HaveKey(constant.KonfluxOwnerLabel))
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			},
			Entry("authenticated-konflux-maintainer", authMaintainerRoleBinding),
			Entry("konflux-integration-runner", integrationRunnerRoleBinding),
		)
	})

	Context("Drift correction", func() {
		It("restores Namespace labels when stripped", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			nsNN := types.NamespacedName{Name: DefaultTenantNamespace}

			By("waiting for initial Namespace creation with ownership labels")
			Eventually(func(g Gomega) {
				ns := &corev1.Namespace{}
				g.Expect(k8sClient.Get(ctx, nsNN, ns)).To(Succeed())
				g.Expect(ns.Labels).To(HaveKey(constant.KonfluxOwnerLabel))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("stripping ownership labels from the Namespace")
			Eventually(func(g Gomega) {
				ns := &corev1.Namespace{}
				g.Expect(k8sClient.Get(ctx, nsNN, ns)).To(Succeed())
				delete(ns.Labels, constant.KonfluxOwnerLabel)
				delete(ns.Labels, constant.KonfluxComponentLabel)
				g.Expect(k8sClient.Update(ctx, ns)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("verifying the Namespace labels are restored")
			Eventually(func(g Gomega) {
				ns := &corev1.Namespace{}
				g.Expect(k8sClient.Get(ctx, nsNN, ns)).To(Succeed())
				g.Expect(ns.Labels).To(HaveKey(constant.KonfluxOwnerLabel))
				g.Expect(ns.Labels).To(HaveKey(constant.KonfluxComponentLabel))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("restores ServiceAccount labels when stripped", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			saNN := types.NamespacedName{Name: integrationRunnerSA, Namespace: DefaultTenantNamespace}

			By("waiting for initial ServiceAccount creation with ownership labels")
			Eventually(func(g Gomega) {
				sa := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, sa)).To(Succeed())
				g.Expect(sa.Labels).To(HaveKey(constant.KonfluxOwnerLabel))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("stripping ownership labels from the ServiceAccount")
			Eventually(func(g Gomega) {
				sa := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, sa)).To(Succeed())
				delete(sa.Labels, constant.KonfluxOwnerLabel)
				delete(sa.Labels, constant.KonfluxComponentLabel)
				g.Expect(k8sClient.Update(ctx, sa)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("verifying the ServiceAccount labels are restored")
			Eventually(func(g Gomega) {
				sa := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, sa)).To(Succeed())
				g.Expect(sa.Labels).To(HaveKey(constant.KonfluxOwnerLabel))
				g.Expect(sa.Labels).To(HaveKey(constant.KonfluxComponentLabel))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		DescribeTable("restores RoleBinding subjects when modified",
			func(ctx context.Context, rbName string) {
				cr := &konfluxv1alpha1.KonfluxDefaultTenant{
					ObjectMeta: metav1.ObjectMeta{Name: CRName},
				}
				Expect(k8sClient.Create(ctx, cr)).To(Succeed())
				DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

				rbNN := types.NamespacedName{Name: rbName, Namespace: DefaultTenantNamespace}

				By("waiting for initial RoleBinding creation")
				var originalSubjects []rbacv1.Subject
				Eventually(func(g Gomega) {
					rb := &rbacv1.RoleBinding{}
					g.Expect(k8sClient.Get(ctx, rbNN, rb)).To(Succeed())
					g.Expect(rb.Subjects).NotTo(BeEmpty())
					originalSubjects = rb.Subjects
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				By("modifying the RoleBinding subjects")
				Eventually(func(g Gomega) {
					rb := &rbacv1.RoleBinding{}
					g.Expect(k8sClient.Get(ctx, rbNN, rb)).To(Succeed())
					rb.Subjects = []rbacv1.Subject{{
						Kind:     "User",
						Name:     "tampered-user",
						APIGroup: "rbac.authorization.k8s.io",
					}}
					g.Expect(k8sClient.Update(ctx, rb)).To(Succeed())
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				By("verifying the RoleBinding subjects are restored")
				Eventually(func(g Gomega) {
					rb := &rbacv1.RoleBinding{}
					g.Expect(k8sClient.Get(ctx, rbNN, rb)).To(Succeed())
					g.Expect(rb.Subjects).To(Equal(originalSubjects))
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			},
			Entry("authenticated-konflux-maintainer", authMaintainerRoleBinding),
			Entry("konflux-integration-runner", integrationRunnerRoleBinding),
		)

		It("restores Secret data when modified", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			registry := &konfluxv1alpha1.KonfluxInternalRegistry{
				ObjectMeta: metav1.ObjectMeta{Name: internalregistry.CRName},
			}
			Expect(k8sClient.Create(ctx, registry)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, registry)

			err := k8sClient.Create(ctx, &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: RegistrySourceSecretNamespace},
			})
			if !apierrors.IsAlreadyExists(err) {
				Expect(err).NotTo(HaveOccurred())
			}

			sourceData := []byte(`{"auths":{"registry-service.kind-registry":{"auth":"original-creds"}}}`)
			source := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      RegistrySourceSecretName,
					Namespace: RegistrySourceSecretNamespace,
				},
				Type: corev1.SecretTypeDockerConfigJson,
				Data: map[string][]byte{
					corev1.DockerConfigJsonKey: sourceData,
				},
			}
			Expect(k8sClient.Create(ctx, source)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, source)

			targetNN := types.NamespacedName{Name: RegistryCredentialsSecretName, Namespace: DefaultTenantNamespace}

			By("waiting for target Secret creation")
			Eventually(func(g Gomega) {
				got := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, targetNN, got)).To(Succeed())
				g.Expect(got.Data).To(HaveKey(corev1.DockerConfigJsonKey))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("modifying the target Secret data")
			Eventually(func(g Gomega) {
				got := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, targetNN, got)).To(Succeed())
				got.Data[corev1.DockerConfigJsonKey] = []byte(`{"auths":{"tampered.example.com":{"auth":"dGFtcGVyZWQ="}}}`)

				g.Expect(k8sClient.Update(ctx, got)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("verifying the Secret data is restored from source")
			Eventually(func(g Gomega) {
				got := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, targetNN, got)).To(Succeed())
				g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(Equal(sourceData))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("propagates source Secret update to target (credential rotation)", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			registry := &konfluxv1alpha1.KonfluxInternalRegistry{
				ObjectMeta: metav1.ObjectMeta{Name: internalregistry.CRName},
			}
			Expect(k8sClient.Create(ctx, registry)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, registry)

			err := k8sClient.Create(ctx, &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: RegistrySourceSecretNamespace},
			})
			if !apierrors.IsAlreadyExists(err) {
				Expect(err).NotTo(HaveOccurred())
			}

			initialData := []byte(`{"auths":{"registry-service.kind-registry":{"auth":"aW5pdGlhbA=="}}}`)
			source := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      RegistrySourceSecretName,
					Namespace: RegistrySourceSecretNamespace,
				},
				Type: corev1.SecretTypeDockerConfigJson,
				Data: map[string][]byte{
					corev1.DockerConfigJsonKey: initialData,
				},
			}
			Expect(k8sClient.Create(ctx, source)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, source)

			targetNN := types.NamespacedName{Name: RegistryCredentialsSecretName, Namespace: DefaultTenantNamespace}

			By("waiting for target Secret to be created with initial data")
			Eventually(func(g Gomega) {
				got := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, targetNN, got)).To(Succeed())
				g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(Equal(initialData))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("rotating the source Secret credentials")
			rotatedData := []byte(`{"auths":{"registry-service.kind-registry":{"auth":"cm90YXRlZA=="}}}`)
			Eventually(func(g Gomega) {
				src := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      RegistrySourceSecretName,
					Namespace: RegistrySourceSecretNamespace,
				}, src)).To(Succeed())
				src.Data[corev1.DockerConfigJsonKey] = rotatedData
				g.Expect(k8sClient.Update(ctx, src)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("verifying the target Secret is updated with rotated credentials")
			Eventually(func(g Gomega) {
				got := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, targetNN, got)).To(Succeed())
				g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(Equal(rotatedData))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})
	})

	Context("LocalQueue opt-in", Ordered, func() {
		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, &tenantsync.ClusterQueue{
				TypeMeta: metav1.TypeMeta{
					APIVersion: tenantsync.GroupVersion.String(),
					Kind:       "ClusterQueue",
				},
				ObjectMeta: metav1.ObjectMeta{Name: DefaultLocalQueueClusterQueue},
			})).To(Succeed())
			DeferCleanup(func() {
				_ = k8sClient.Delete(ctx, &tenantsync.ClusterQueue{
					ObjectMeta: metav1.ObjectMeta{Name: DefaultLocalQueueClusterQueue},
				})
			})

			enabled := true
			Expect(k8sClient.Create(ctx, &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
					LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
						Enabled: &enabled,
					},
				},
			})).To(Succeed())

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
				g.Expect(readyCond).NotTo(BeNil())
				g.Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		AfterAll(func() {
			testutil.DeleteAndWait(ctx, k8sClient, &konfluxv1alpha1.KonfluxDefaultTenant{ObjectMeta: metav1.ObjectMeta{Name: CRName}})
		})

		It("creates the default LocalQueue in default-tenant", func() {
			Eventually(func(g Gomega) {
				lq := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      DefaultLocalQueueName,
					Namespace: DefaultTenantNamespace,
				}, lq)).To(Succeed())
				g.Expect(lq.Spec.ClusterQueue).To(Equal(DefaultLocalQueueClusterQueue))

				dt := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, dt)).To(Succeed())
				lqCond := meta.FindStatusCondition(dt.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)
				g.Expect(lqCond).NotTo(BeNil())
				g.Expect(lqCond.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(lqCond.Reason).To(Equal(condition.ReasonLocalQueueProvisioned))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("recreates the owned LocalQueue after deletion", func() {
			var deletedUID types.UID
			Eventually(func(g Gomega) {
				lq := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      DefaultLocalQueueName,
					Namespace: DefaultTenantNamespace,
				}, lq)).To(Succeed())
				deletedUID = lq.UID
				g.Expect(k8sClient.Delete(ctx, lq)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				lq := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      DefaultLocalQueueName,
					Namespace: DefaultTenantNamespace,
				}, lq)).To(Succeed())
				g.Expect(lq.UID).NotTo(Equal(deletedUID))
				g.Expect(lq.Spec.ClusterQueue).To(Equal(DefaultLocalQueueClusterQueue))
				g.Expect(lq.GetOwnerReferences()).NotTo(BeEmpty())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("replaces an owned LocalQueue when clusterQueue changes", func() {
			const newCQ = "replacement-cluster-queue"
			Expect(k8sClient.Create(ctx, &tenantsync.ClusterQueue{
				TypeMeta: metav1.TypeMeta{
					APIVersion: tenantsync.GroupVersion.String(),
					Kind:       "ClusterQueue",
				},
				ObjectMeta: metav1.ObjectMeta{Name: newCQ},
			})).To(Succeed())
			DeferCleanup(func() {
				_ = k8sClient.Delete(ctx, &tenantsync.ClusterQueue{
					ObjectMeta: metav1.ObjectMeta{Name: newCQ},
				})
			})

			var oldUID types.UID
			Eventually(func(g Gomega) {
				lq := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      DefaultLocalQueueName,
					Namespace: DefaultTenantNamespace,
				}, lq)).To(Succeed())
				oldUID = lq.UID
				g.Expect(lq.Spec.ClusterQueue).To(Equal(DefaultLocalQueueClusterQueue))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				dt := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, dt)).To(Succeed())
				g.Expect(dt.Spec.LocalQueue).NotTo(BeNil())
				dt.Spec.LocalQueue.ClusterQueue = newCQ
				g.Expect(k8sClient.Update(ctx, dt)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				lq := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      DefaultLocalQueueName,
					Namespace: DefaultTenantNamespace,
				}, lq)).To(Succeed())
				g.Expect(lq.Spec.ClusterQueue).To(Equal(newCQ))
				g.Expect(lq.UID).NotTo(Equal(oldUID))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("removes the owned LocalQueue when opt-in is disabled", func() {
			Eventually(func(g Gomega) {
				dt := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, dt)).To(Succeed())
				dt.Spec.LocalQueue = nil
				g.Expect(k8sClient.Update(ctx, dt)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				lq := &tenantsync.LocalQueue{}
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      DefaultLocalQueueName,
					Namespace: DefaultTenantNamespace,
				}, lq)
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "owned LocalQueue should be cleaned up")

				dt := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, dt)).To(Succeed())
				g.Expect(meta.FindStatusCondition(dt.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)).
					To(BeNil(), "opt-out must clear LocalQueueProvisioned")
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})
	})

	Context("LocalQueue failed rename", Ordered, func() {
		const (
			renameFailureSourceCQ     = "failed-rename-source-cq"
			renameFailureMissingCQ    = "failed-rename-missing-cq"
			renameFailureOldQueue     = "failed-rename-old-queue"
			renameFailureMissingQueue = "failed-rename-missing-target-queue"
			renameFailureConflictQ    = "failed-rename-conflict-queue"
		)

		BeforeAll(func() {
			Expect(k8sClient.Create(ctx, &tenantsync.ClusterQueue{
				TypeMeta: metav1.TypeMeta{
					APIVersion: tenantsync.GroupVersion.String(),
					Kind:       "ClusterQueue",
				},
				ObjectMeta: metav1.ObjectMeta{Name: renameFailureSourceCQ},
			})).To(Succeed())
			DeferCleanup(func() {
				_ = k8sClient.Delete(ctx, &tenantsync.ClusterQueue{
					ObjectMeta: metav1.ObjectMeta{Name: renameFailureSourceCQ},
				})
			})

			enabled := true
			Expect(k8sClient.Create(ctx, &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
					LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
						Enabled:      &enabled,
						Name:         renameFailureOldQueue,
						ClusterQueue: renameFailureSourceCQ,
					},
				},
			})).To(Succeed())

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
				g.Expect(readyCond).NotTo(BeNil())
				g.Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		AfterAll(func() {
			testutil.DeleteAndWait(ctx, k8sClient, &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			})
			_ = k8sClient.Delete(ctx, desiredLocalQueue(renameFailureOldQueue, renameFailureSourceCQ))
			_ = k8sClient.Delete(ctx, desiredLocalQueue(renameFailureConflictQ, renameFailureSourceCQ))
		})

		It("preserves the working queue when the renamed queue target ClusterQueue is missing", func() {
			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				g.Expect(updated.Spec.LocalQueue).NotTo(BeNil())
				updated.Spec.LocalQueue.Name = renameFailureMissingQueue
				updated.Spec.LocalQueue.ClusterQueue = renameFailureMissingCQ
				g.Expect(k8sClient.Update(ctx, updated)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				lqCond := meta.FindStatusCondition(updated.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)
				g.Expect(lqCond).NotTo(BeNil())
				g.Expect(lqCond.Status).To(Equal(metav1.ConditionFalse))
				g.Expect(lqCond.Reason).To(Equal(condition.ReasonLocalQueueClusterQueueMissing))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Consistently(func(g Gomega) {
				oldQueue := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      renameFailureOldQueue,
					Namespace: DefaultTenantNamespace,
				}, oldQueue)).To(Succeed())
				g.Expect(oldQueue.Spec.ClusterQueue).To(Equal(renameFailureSourceCQ))
			}).WithTimeout(3 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())

			missingQueue := &tenantsync.LocalQueue{}
			err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      renameFailureMissingQueue,
				Namespace: DefaultTenantNamespace,
			}, missingQueue)
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "missing-target LocalQueue should not be created")
		})

		It("preserves the working queue when the renamed name conflicts with an unmanaged queue", func() {
			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				g.Expect(updated.Spec.LocalQueue).NotTo(BeNil())
				updated.Spec.LocalQueue.Name = renameFailureOldQueue
				updated.Spec.LocalQueue.ClusterQueue = renameFailureSourceCQ
				g.Expect(k8sClient.Update(ctx, updated)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				lqCond := meta.FindStatusCondition(updated.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)
				g.Expect(lqCond).NotTo(BeNil())
				g.Expect(lqCond.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(lqCond.Reason).To(Equal(condition.ReasonLocalQueueProvisioned))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			unmanaged := desiredLocalQueue(renameFailureConflictQ, renameFailureSourceCQ)
			unmanaged.SetLabels(map[string]string{"managed-by": "administrator"})
			Expect(k8sClient.Create(ctx, unmanaged)).To(Succeed())

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				g.Expect(updated.Spec.LocalQueue).NotTo(BeNil())
				updated.Spec.LocalQueue.Name = renameFailureConflictQ
				g.Expect(k8sClient.Update(ctx, updated)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				lqCond := meta.FindStatusCondition(updated.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)
				g.Expect(lqCond).NotTo(BeNil())
				g.Expect(lqCond.Status).To(Equal(metav1.ConditionFalse))
				g.Expect(lqCond.Reason).To(Equal(condition.ReasonLocalQueueConflict))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Consistently(func(g Gomega) {
				oldQueue := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      renameFailureOldQueue,
					Namespace: DefaultTenantNamespace,
				}, oldQueue)).To(Succeed())
				g.Expect(oldQueue.Spec.ClusterQueue).To(Equal(renameFailureSourceCQ))

				conflictQueue := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      renameFailureConflictQ,
					Namespace: DefaultTenantNamespace,
				}, conflictQueue)).To(Succeed())
				g.Expect(conflictQueue.GetOwnerReferences()).To(BeEmpty())
				g.Expect(conflictQueue.Labels).NotTo(HaveKey(constant.KonfluxOwnerLabel))
			}).WithTimeout(3 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())
		})
	})

	Context("LocalQueue unmanaged conflict", Ordered, func() {
		const adminCQ = "admin-managed-cq"

		BeforeAll(func() {
			unmanaged := desiredLocalQueue(DefaultLocalQueueName, adminCQ)
			Expect(k8sClient.Create(ctx, unmanaged)).To(Succeed())

			enabled := true
			Expect(k8sClient.Create(ctx, &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
					LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled},
				},
			})).To(Succeed())

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
				g.Expect(readyCond).NotTo(BeNil())
				g.Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		AfterAll(func() {
			testutil.DeleteAndWait(ctx, k8sClient, &konfluxv1alpha1.KonfluxDefaultTenant{ObjectMeta: metav1.ObjectMeta{Name: CRName}})
			_ = k8sClient.Delete(ctx, desiredLocalQueue(DefaultLocalQueueName, adminCQ))
		})

		It("does not adopt a pre-existing unmanaged LocalQueue", func() {
			Consistently(func(g Gomega) {
				lq := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      DefaultLocalQueueName,
					Namespace: DefaultTenantNamespace,
				}, lq)).To(Succeed())
				g.Expect(lq.Spec.ClusterQueue).To(Equal(adminCQ))
				g.Expect(lq.GetOwnerReferences()).To(BeEmpty())
				g.Expect(lq.GetLabels()).NotTo(HaveKey(constant.KonfluxOwnerLabel))

				dt := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, dt)).To(Succeed())
				lqCond := meta.FindStatusCondition(dt.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)
				g.Expect(lqCond).NotTo(BeNil())
				g.Expect(lqCond.Status).To(Equal(metav1.ConditionFalse))
				g.Expect(lqCond.Reason).To(Equal(condition.ReasonLocalQueueConflict))
				readyCond := meta.FindStatusCondition(dt.Status.Conditions, condition.TypeReady)
				g.Expect(readyCond).NotTo(BeNil())
				g.Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			}).WithTimeout(3 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())
		})

		It("does not delete the unmanaged LocalQueue when opt-in is disabled", func() {
			Eventually(func(g Gomega) {
				dt := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, dt)).To(Succeed())
				dt.Spec.LocalQueue = nil
				g.Expect(k8sClient.Update(ctx, dt)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Consistently(func(g Gomega) {
				lq := &tenantsync.LocalQueue{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      DefaultLocalQueueName,
					Namespace: DefaultTenantNamespace,
				}, lq)).To(Succeed())
				g.Expect(lq.Spec.ClusterQueue).To(Equal(adminCQ))
				g.Expect(lq.GetOwnerReferences()).To(BeEmpty())
			}).WithTimeout(3 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())
		})
	})

	Context("Internal registry ServiceAccount secret attachment", func() {
		It("does not attach regcred-internal-registry when KonfluxInternalRegistry is absent", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			saNN := types.NamespacedName{Name: integrationRunnerSA, Namespace: DefaultTenantNamespace}

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
				g.Expect(readyCond).NotTo(BeNil())
				g.Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))

				sa := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, sa)).To(Succeed())
				g.Expect(serviceAccountSecretNames(sa)).NotTo(ContainElement(RegistryCredentialsSecretName))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("restores regcred-internal-registry on konflux-integration-runner when stripped", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			registry := &konfluxv1alpha1.KonfluxInternalRegistry{
				ObjectMeta: metav1.ObjectMeta{Name: internalregistry.CRName},
			}
			Expect(k8sClient.Create(ctx, registry)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, registry)

			saNN := types.NamespacedName{Name: integrationRunnerSA, Namespace: DefaultTenantNamespace}

			By("waiting for regcred-internal-registry to be attached to konflux-integration-runner")
			Eventually(func(g Gomega) {
				sa := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, sa)).To(Succeed())
				g.Expect(serviceAccountSecretNames(sa)).To(ContainElement(RegistryCredentialsSecretName))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("stripping regcred-internal-registry from konflux-integration-runner")
			sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: saNN.Name, Namespace: saNN.Namespace}}
			testutil.UpdateWithRetry(ctx, k8sClient, sa, func() {
				sa.Secrets = nil
			})

			By("verifying regcred-internal-registry is restored by the controller")
			Eventually(func(g Gomega) {
				got := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, got)).To(Succeed())
				g.Expect(serviceAccountSecretNames(got)).To(ContainElement(RegistryCredentialsSecretName))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("attaches on enable, removes cleanly on disable while preserving other secrets, and re-attaches on re-enable", func(ctx context.Context) {
			const userSecretName = "user-registry-secret"

			cr := &konfluxv1alpha1.KonfluxDefaultTenant{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			saNN := types.NamespacedName{Name: integrationRunnerSA, Namespace: DefaultTenantNamespace}
			targetSecretNN := types.NamespacedName{Name: RegistryCredentialsSecretName, Namespace: DefaultTenantNamespace}

			By("waiting for konflux-integration-runner without regcred-internal-registry")
			Eventually(func(g Gomega) {
				sa := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, sa)).To(Succeed())
				g.Expect(serviceAccountSecretNames(sa)).NotTo(ContainElement(RegistryCredentialsSecretName))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("attaching an externally managed secret to konflux-integration-runner")
			sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: saNN.Name, Namespace: saNN.Namespace}}
			testutil.UpdateWithRetry(ctx, k8sClient, sa, func() {
				for _, ref := range sa.Secrets {
					if ref.Name == userSecretName {
						return
					}
				}
				sa.Secrets = append(sa.Secrets, corev1.ObjectReference{Name: userSecretName})
			})
			DeferCleanup(func(ctx context.Context) {
				current := &corev1.ServiceAccount{}
				if err := k8sClient.Get(ctx, saNN, current); err != nil {
					if apierrors.IsNotFound(err) {
						return
					}
					Expect(err).NotTo(HaveOccurred())
				}
				testutil.UpdateWithRetry(ctx, k8sClient, current, func() {
					filtered := make([]corev1.ObjectReference, 0, len(current.Secrets))
					for _, ref := range current.Secrets {
						if ref.Name != userSecretName {
							filtered = append(filtered, ref)
						}
					}
					current.Secrets = filtered
				})
			})

			err := k8sClient.Create(ctx, &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: RegistrySourceSecretNamespace},
			})
			if !apierrors.IsAlreadyExists(err) {
				Expect(err).NotTo(HaveOccurred())
			}

			source := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      RegistrySourceSecretName,
					Namespace: RegistrySourceSecretNamespace,
				},
				Type: corev1.SecretTypeDockerConfigJson,
				Data: map[string][]byte{
					corev1.DockerConfigJsonKey: []byte(`{"auths":{"registry-service.kind-registry":{"auth":"abc"}}}`),
				},
			}
			Expect(k8sClient.Create(ctx, source)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, source)

			By("enabling internal registry by creating KonfluxInternalRegistry")
			registryKey := &konfluxv1alpha1.KonfluxInternalRegistry{
				ObjectMeta: metav1.ObjectMeta{Name: internalregistry.CRName},
			}
			Expect(k8sClient.Create(ctx, registryKey.DeepCopy())).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, registryKey.DeepCopy())

			Eventually(func(g Gomega) {
				gotSA := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, gotSA)).To(Succeed())
				names := serviceAccountSecretNames(gotSA)
				g.Expect(names).To(ContainElement(RegistryCredentialsSecretName))
				g.Expect(names).To(ContainElement(userSecretName))

				gotSecret := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, targetSecretNN, gotSecret)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("disabling internal registry by deleting KonfluxInternalRegistry")
			testutil.DeleteAndWait(ctx, k8sClient, registryKey.DeepCopy())

			Eventually(func(g Gomega) {
				gotSA := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, gotSA)).To(Succeed())
				names := serviceAccountSecretNames(gotSA)
				g.Expect(names).NotTo(ContainElement(RegistryCredentialsSecretName))
				g.Expect(names).To(ContainElement(userSecretName))

				err := k8sClient.Get(ctx, targetSecretNN, &corev1.Secret{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "expected target secret to be cleaned up, got err: %v", err)
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("re-enabling internal registry by recreating KonfluxInternalRegistry")
			Expect(k8sClient.Create(ctx, registryKey.DeepCopy())).To(Succeed())

			Eventually(func(g Gomega) {
				gotSA := &corev1.ServiceAccount{}
				g.Expect(k8sClient.Get(ctx, saNN, gotSA)).To(Succeed())
				names := serviceAccountSecretNames(gotSA)
				g.Expect(names).To(ContainElement(RegistryCredentialsSecretName))
				g.Expect(names).To(ContainElement(userSecretName))

				gotSecret := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, targetSecretNN, gotSecret)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})
	})
})
