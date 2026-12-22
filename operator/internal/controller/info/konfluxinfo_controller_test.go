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

package info

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	configv1 "github.com/openshift/api/config/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	"github.com/konflux-ci/konflux-ci/operator/pkg/clusterinfo"
)

const (
	infoRoleName        = "konflux-public-info-view-role"
	infoRoleBindingName = "konflux-public-info-view-rb"
)

var _ = Describe("KonfluxInfo Controller", func() {
	// startManager starts a per-test manager with the given ClusterInfo,
	// returns a function to stop it, and registers that function for cleanup.
	// A per-test manager is needed because the OpenShift tests require a different
	// ClusterInfo than the default (nil) tests.
	startManager := func(clusterInfo *clusterinfo.Info) func() {
		mgrCtx, mgrCancel := context.WithCancel(testEnv.Ctx)
		mgr := testutil.NewTestManager(testEnv)
		Expect((&KonfluxInfoReconciler{
			Client:      mgr.GetClient(),
			Scheme:      mgr.GetScheme(),
			ObjectStore: objectStore,
			ClusterInfo: clusterInfo,
		}).SetupWithManager(mgr)).To(Succeed())
		waitForStop := testutil.StartManagerWithContext(mgrCtx, mgr)
		stopManager := func() {
			mgrCancel()
			waitForStop()
		}
		DeferCleanup(stopManager)
		return stopManager
	}

	Context("When reconciling a resource", func() {
		It("should successfully reconcile the resource", func(ctx context.Context) {
			startManager(nil)

			infoRes := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, infoRes)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, infoRes)

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxInfo{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, updated)).To(Succeed())
				readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
				g.Expect(readyCond).NotTo(BeNil())
				g.Expect(readyCond.Status).To(Equal(metav1.ConditionTrue))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("verifying the konflux-info namespace was created")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "konflux-info"}, &corev1.Namespace{})).To(Succeed())
		})
	})

	Context("Banner override", func() {
		expectBannerContent := func(ctx context.Context, want []konfluxv1alpha1.BannerItem) {
			Eventually(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: infoNamespace, Name: bannerConfigMapName}, cm)).To(Succeed())
				g.Expect(cm.Data).To(HaveKey("banner-content.yaml"))
				var got []konfluxv1alpha1.BannerItem
				g.Expect(yaml.Unmarshal([]byte(cm.Data["banner-content.yaml"]), &got)).To(Succeed())
				g.Expect(got).To(Equal(want))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		}

		It("prepends the override across configured banner updates and restores the list when cleared", func(ctx context.Context) {
			startManager(nil)

			override := konfluxv1alpha1.BannerItem{Summary: "Konflux is degraded", Type: "warning"}
			welcome := konfluxv1alpha1.BannerItem{Summary: "Welcome to Konflux", Type: "info"}
			maintenance := konfluxv1alpha1.BannerItem{Summary: "Scheduled maintenance", Type: "warning"}
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					Banner:         &konfluxv1alpha1.Banner{Items: &[]konfluxv1alpha1.BannerItem{welcome, maintenance}},
					BannerOverride: &override,
				},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)
			expectBannerContent(ctx, []konfluxv1alpha1.BannerItem{override, welcome, maintenance})

			By("updating the configured list with the override still active")
			updatedMaintenance := konfluxv1alpha1.BannerItem{Summary: "Maintenance window extended", Type: "warning"}
			configured := []konfluxv1alpha1.BannerItem{updatedMaintenance, welcome}
			updated := cr.DeepCopy()
			updated.Spec.Banner.Items = &configured
			Expect(k8sClient.Patch(ctx, updated, client.MergeFrom(cr))).To(Succeed())
			expectBannerContent(ctx, []konfluxv1alpha1.BannerItem{override, updatedMaintenance, welcome})

			By("clearing the override")
			Expect(k8sClient.Patch(ctx, cr, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"bannerOverride":null}}`)))).To(Succeed())
			expectBannerContent(ctx, configured)
		})

		It("recreates the active override after a restart and renders an empty list when cleared", func(ctx context.Context) {
			stopManager := startManager(nil)

			override := konfluxv1alpha1.BannerItem{Summary: "Service disruption in progress", Type: "danger"}
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec:       konfluxv1alpha1.KonfluxInfoSpec{BannerOverride: &override},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)
			expectBannerContent(ctx, []konfluxv1alpha1.BannerItem{override})

			By("restarting the manager with the override persisted in the API")
			stopManager()
			Expect(k8sClient.Delete(ctx, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: infoNamespace, Name: bannerConfigMapName},
			})).To(Succeed())
			startManager(nil)
			expectBannerContent(ctx, []konfluxv1alpha1.BannerItem{override})

			By("clearing the override without a configured list")
			Expect(k8sClient.Patch(ctx, cr, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"bannerOverride":null}}`)))).To(Succeed())
			expectBannerContent(ctx, []konfluxv1alpha1.BannerItem{})
		})
	})

	Context("Banner validation", func() {
		bannerCR := func(item konfluxv1alpha1.BannerItem) *konfluxv1alpha1.KonfluxInfo {
			return &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					Banner: &konfluxv1alpha1.Banner{Items: &[]konfluxv1alpha1.BannerItem{item}},
				},
			}
		}

		DescribeTable("rejects banners that konflux-ui would skip",
			func(ctx context.Context, item konfluxv1alpha1.BannerItem, message string) {
				cr := bannerCR(item)
				err := k8sClient.Create(ctx, cr)
				DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)
				Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected validation failure, got: %v", err)
				Expect(err.Error()).To(ContainSubstring(message))
			},
			Entry("start time without a leading zero", konfluxv1alpha1.BannerItem{
				Summary: "Planned maintenance", Type: "warning", DayOfWeek: ptr.To(1), StartTime: "9:00", EndTime: "11:00",
			}, "spec.banner.items[0].startTime"),
			Entry("end time after 23:59", konfluxv1alpha1.BannerItem{
				Summary: "Planned maintenance", Type: "warning", DayOfWeek: ptr.To(1), StartTime: "09:00", EndTime: "24:00",
			}, "spec.banner.items[0].endTime"),
			Entry("year before 1970", konfluxv1alpha1.BannerItem{
				Summary: "Holiday notice", Type: "info", Year: ptr.To(26), Month: ptr.To(12), DayOfMonth: ptr.To(24),
				StartTime: "00:00", EndTime: "23:59",
			}, "spec.banner.items[0].year"),
			Entry("weekly banner without times", konfluxv1alpha1.BannerItem{
				Summary: "Weekly maintenance", Type: "info", DayOfWeek: ptr.To(2),
			}, "startTime and endTime are required when year, month, dayOfWeek or dayOfMonth is set"),
			Entry("monthly banner without an end time", konfluxv1alpha1.BannerItem{
				Summary: "Monthly maintenance", Type: "info", DayOfMonth: ptr.To(15), StartTime: "09:00",
			}, "startTime and endTime are required when year, month, dayOfWeek or dayOfMonth is set"),
			Entry("year and month without dayOfMonth", konfluxv1alpha1.BannerItem{
				Summary: "Cluster upgrade", Type: "info", Year: ptr.To(2026), Month: ptr.To(12), StartTime: "09:00", EndTime: "12:00",
			}, "dayOfMonth is required when year or month is set"),
		)

		It("rejects a banner override that konflux-ui would skip", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					BannerOverride: &konfluxv1alpha1.BannerItem{
						Summary: "Incident: builds are delayed", Type: "danger", StartTime: "9:30", EndTime: "18:00",
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected validation failure, got: %v", err)
			Expect(err.Error()).To(ContainSubstring("spec.bannerOverride.startTime"))
		})

		DescribeTable("accepts banners that konflux-ui accepts",
			func(ctx context.Context, item konfluxv1alpha1.BannerItem) {
				cr := bannerCR(item)
				Expect(k8sClient.Create(ctx, cr)).To(Succeed())
				DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)
			},
			Entry("without a schedule", konfluxv1alpha1.BannerItem{Summary: "Welcome to Konflux", Type: "info"}),
			Entry("with times only", konfluxv1alpha1.BannerItem{
				Summary: "New feature available", Type: "info", StartTime: "08:00", EndTime: "20:00",
			}),
			Entry("weekly", konfluxv1alpha1.BannerItem{
				Summary: "Weekly maintenance", Type: "info", DayOfWeek: ptr.To(1), StartTime: "09:00", EndTime: "11:00",
			}),
			Entry("on Sundays without times, as konflux-ui allows", konfluxv1alpha1.BannerItem{
				Summary: "Sunday notice", Type: "info", DayOfWeek: ptr.To(0),
			}),
			Entry("monthly", konfluxv1alpha1.BannerItem{
				Summary: "Monthly maintenance", Type: "info", DayOfMonth: ptr.To(15), StartTime: "14:00", EndTime: "18:00",
			}),
			Entry("on a date", konfluxv1alpha1.BannerItem{
				Summary: "Security patch", Type: "danger", Year: ptr.To(2026), Month: ptr.To(3), DayOfMonth: ptr.To(15),
				StartTime: "00:00", EndTime: "23:59",
			}),
		)

		It("treats an empty time as unset", func(ctx context.Context) {
			cr := bannerCR(konfluxv1alpha1.BannerItem{Summary: "Welcome to Konflux", Type: "info"})
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			By("accepting empty times on a banner without a schedule")
			Expect(k8sClient.Patch(ctx, cr, client.RawPatch(types.MergePatchType, []byte(
				`{"spec":{"banner":{"items":[{"summary":"Welcome to Konflux","type":"info","startTime":"","endTime":""}]}}}`,
			)))).To(Succeed())

			By("rejecting an empty time on a scheduled banner")
			err := k8sClient.Patch(ctx, cr, client.RawPatch(types.MergePatchType, []byte(
				`{"spec":{"banner":{"items":[{"summary":"Planned maintenance","type":"warning","dayOfWeek":1,"startTime":"","endTime":"11:00"}]}}}`,
			)))
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected validation failure, got: %v", err)
			Expect(err.Error()).To(ContainSubstring("startTime and endTime are required"))
		})
	})

	Context("KFP Git URL", func() {
		It("reconciles the repository URL and removes the key when cleared", func(ctx context.Context) {
			startManager(nil)

			const repositoryURL = "https://gitlab.example.com/security/known-false-positives.git"
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							KFPGitURL:         repositoryURL,
							DefaultOIDCIssuer: "https://oidc.example.com",
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			By("preserving the URL in the CR and writing the existing ConfigMap key")
			cmNN := types.NamespacedName{Name: clusterConfigMapName, Namespace: infoNamespace}
			Eventually(func(g Gomega) {
				stored := &konfluxv1alpha1.KonfluxInfo{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, stored)).To(Succeed())
				g.Expect(stored.Spec.GetClusterConfigData().KFPGitURL).To(Equal(repositoryURL))
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
				g.Expect(cm.Data).To(HaveKeyWithValue("kfp-git-url", repositoryURL))
				g.Expect(cm.Data).NotTo(HaveKey("kfpGitUrl"))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("updating and then clearing the repository URL")
			for _, repositoryURL := range []string{"https://gitlab.example.com/security/updated-false-positives.git", ""} {
				Eventually(func(g Gomega) {
					stored := &konfluxv1alpha1.KonfluxInfo{}
					g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: CRName}, stored)).To(Succeed())
					stored.Spec.ClusterConfig.Data.KFPGitURL = repositoryURL
					g.Expect(k8sClient.Update(ctx, stored)).To(Succeed())
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				Eventually(func(g Gomega) {
					cm := &corev1.ConfigMap{}
					g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
					if repositoryURL == "" {
						g.Expect(cm.Data).NotTo(HaveKey("kfp-git-url"))
					} else {
						g.Expect(cm.Data).To(HaveKeyWithValue("kfp-git-url", repositoryURL))
					}
					g.Expect(cm.Data).To(HaveKeyWithValue("defaultOIDCIssuer", "https://oidc.example.com"))
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			}
		})

		DescribeTable("rejects repository URLs containing credentials, query parameters, or fragments",
			func(ctx context.Context, repositoryURL string) {
				cr := &konfluxv1alpha1.KonfluxInfo{
					ObjectMeta: metav1.ObjectMeta{Name: CRName},
					Spec: konfluxv1alpha1.KonfluxInfoSpec{
						ClusterConfig: &konfluxv1alpha1.ClusterConfig{
							Data: &konfluxv1alpha1.ClusterConfigData{KFPGitURL: repositoryURL},
						},
					},
				}
				err := k8sClient.Create(ctx, cr)
				DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)
				Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected validation failure, got: %v", err)
				Expect(err.Error()).To(ContainSubstring("kfpGitUrl"))
				Expect(err.Error()).To(ContainSubstring("URL must not contain credentials (userinfo), query parameters, or fragments."))
			},
			Entry("username and password", "https://user:password@gitlab.example.com/security/known-false-positives.git"),
			Entry("token", "https://token@gitlab.example.com/security/known-false-positives.git"),
			Entry("SSH address", "git@gitlab.example.com:security/known-false-positives.git"),
			Entry("query token", "https://gitlab.example.com/security/known-false-positives.git?private_token=secret"),
			Entry("fragment token", "https://gitlab.example.com/security/known-false-positives.git#access_token=secret"),
			Entry("bare query delimiter", "https://gitlab.example.com/security/known-false-positives.git?"),
			Entry("bare fragment delimiter", "https://gitlab.example.com/security/known-false-positives.git#"),
		)
	})

	Context("Proxy URL credential validation (CEL)", func() {
		It("should reject httpProxy containing credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							HTTPProxy: "http://user:pass@proxy.example.com:3128",
						},
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must not contain credentials"))
		})

		It("should reject packageRegistryProxyNpmUrl containing credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							PackageRegistryProxyNpmURL: "https://token@registry.npmjs.org",
						},
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must not contain credentials"))
		})

		It("should reject packageRegistryProxyYarnUrl containing credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							PackageRegistryProxyYarnURL: "https://user:secret@yarn.example.com",
						},
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must not contain credentials"))
		})

		It("should reject packageRegistryProxyGomodUrl containing credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							PackageRegistryProxyGomodURL: "https://token@go-proxy.example.com",
						},
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must not contain credentials"))
		})

		It("should reject packageRegistryProxyPipUrl containing credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							PackageRegistryProxyPipURL: "https://user:pass@pypi.example.com",
						},
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must not contain credentials"))
		})

		It("should reject packageRegistryProxyPnpmUrl containing credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							PackageRegistryProxyPnpmURL: "https://admin:secret@pnpm.example.com",
						},
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must not contain credentials"))
		})

		It("should reject packageRegistryProxyBundlerUrl containing credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							PackageRegistryProxyBundlerURL: "https://user:pass@rubygems.example.com",
						},
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must not contain credentials"))
		})

		It("should reject packageRegistryProxyCargoUrl containing credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							PackageRegistryProxyCargoURL: "https://user:pass@crates.example.com",
						},
					},
				},
			}
			err := k8sClient.Create(ctx, cr)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("must not contain credentials"))
		})

		It("should allow proxy URLs without credentials", func(ctx context.Context) {
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
				Spec: konfluxv1alpha1.KonfluxInfoSpec{
					ClusterConfig: &konfluxv1alpha1.ClusterConfig{
						Data: &konfluxv1alpha1.ClusterConfigData{
							HTTPProxy:                      "squid.caching.svc.cluster.local:3128",
							PackageRegistryProxyNpmURL:     "https://npm-proxy.internal.svc:8080",
							PackageRegistryProxyYarnURL:    "https://yarn-proxy.internal.svc:8080",
							PackageRegistryProxyGomodURL:   "https://go-proxy.internal.svc:8080",
							PackageRegistryProxyPipURL:     "https://pypi-proxy.internal.svc:8080",
							PackageRegistryProxyPnpmURL:    "https://pnpm-proxy.internal.svc:8080",
							PackageRegistryProxyBundlerURL: "https://rubygems-proxy.internal.svc:8080",
							PackageRegistryProxyCargoURL:   "https://cargo-proxy.internal.svc:8080",
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)
		})
	})

	Context("Self-healing", func() {
		DescribeTable("recreates ConfigMap when deleted",
			func(ctx context.Context, cmName string) {
				startManager(nil)

				cr := &konfluxv1alpha1.KonfluxInfo{
					ObjectMeta: metav1.ObjectMeta{Name: CRName},
				}
				Expect(k8sClient.Create(ctx, cr)).To(Succeed())
				DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

				cmNN := types.NamespacedName{Name: cmName, Namespace: infoNamespace}

				By("waiting for initial ConfigMap creation")
				Eventually(func(g Gomega) {
					g.Expect(k8sClient.Get(ctx, cmNN, &corev1.ConfigMap{})).To(Succeed())
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				By("deleting the ConfigMap")
				Expect(k8sClient.Delete(ctx, &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: cmNN.Name, Namespace: cmNN.Namespace},
				})).To(Succeed())

				By("verifying the ConfigMap is recreated with ownership labels")
				Eventually(func(g Gomega) {
					cm := &corev1.ConfigMap{}
					g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
					g.Expect(cm.Labels).To(HaveKey(constant.KonfluxOwnerLabel))
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			},
			Entry("info", infoConfigMapName),
			Entry("banner", bannerConfigMapName),
			Entry("cluster-config", clusterConfigMapName),
		)

		It("recreates Role when deleted", func(ctx context.Context) {
			startManager(nil)

			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			roleNN := types.NamespacedName{Name: infoRoleName, Namespace: infoNamespace}

			By("waiting for initial Role creation")
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, roleNN, &rbacv1.Role{})).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("deleting the Role")
			Expect(k8sClient.Delete(ctx, &rbacv1.Role{
				ObjectMeta: metav1.ObjectMeta{Name: roleNN.Name, Namespace: roleNN.Namespace},
			})).To(Succeed())

			By("verifying the Role is recreated with ownership labels")
			Eventually(func(g Gomega) {
				role := &rbacv1.Role{}
				g.Expect(k8sClient.Get(ctx, roleNN, role)).To(Succeed())
				g.Expect(role.Labels).To(HaveKey(constant.KonfluxOwnerLabel))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("recreates RoleBinding when deleted", func(ctx context.Context) {
			startManager(nil)

			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			rbNN := types.NamespacedName{Name: infoRoleBindingName, Namespace: infoNamespace}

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
		})
	})

	Context("Drift correction", func() {
		It("restores Namespace labels when stripped", func(ctx context.Context) {
			startManager(nil)

			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			nsNN := types.NamespacedName{Name: infoNamespace}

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

		DescribeTable("restores ConfigMap data when modified",
			func(ctx context.Context, cmName string) {
				startManager(nil)

				cr := &konfluxv1alpha1.KonfluxInfo{
					ObjectMeta: metav1.ObjectMeta{Name: CRName},
					Spec: konfluxv1alpha1.KonfluxInfoSpec{
						ClusterConfig: &konfluxv1alpha1.ClusterConfig{
							Data: &konfluxv1alpha1.ClusterConfigData{
								DefaultOIDCIssuer: "https://oidc.example.com",
							},
						},
					},
				}
				Expect(k8sClient.Create(ctx, cr)).To(Succeed())
				DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

				cmNN := types.NamespacedName{Name: cmName, Namespace: infoNamespace}

				By("waiting for initial ConfigMap creation")
				var originalKey string
				var originalValue string
				Eventually(func(g Gomega) {
					cm := &corev1.ConfigMap{}
					g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
					g.Expect(cm.Data).NotTo(BeEmpty())
					for k, v := range cm.Data {
						originalKey = k
						originalValue = v
						break
					}
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				By("modifying an existing ConfigMap data key")
				Eventually(func(g Gomega) {
					cm := &corev1.ConfigMap{}
					g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
					cm.Data[originalKey] = "tampered-content"
					g.Expect(k8sClient.Update(ctx, cm)).To(Succeed())
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

				By("verifying the ConfigMap data is restored")
				Eventually(func(g Gomega) {
					cm := &corev1.ConfigMap{}
					g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
					g.Expect(cm.Data).To(HaveKeyWithValue(originalKey, originalValue))
				}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			},
			Entry("info", infoConfigMapName),
			Entry("banner", bannerConfigMapName),
			Entry("cluster-config", clusterConfigMapName),
		)

		It("restores Role rules when modified", func(ctx context.Context) {
			startManager(nil)

			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			roleNN := types.NamespacedName{Name: infoRoleName, Namespace: infoNamespace}

			By("waiting for initial Role creation")
			var originalRules []rbacv1.PolicyRule
			Eventually(func(g Gomega) {
				role := &rbacv1.Role{}
				g.Expect(k8sClient.Get(ctx, roleNN, role)).To(Succeed())
				g.Expect(role.Rules).NotTo(BeEmpty())
				originalRules = role.Rules
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("modifying the Role rules")
			Eventually(func(g Gomega) {
				role := &rbacv1.Role{}
				g.Expect(k8sClient.Get(ctx, roleNN, role)).To(Succeed())
				role.Rules = []rbacv1.PolicyRule{{
					APIGroups: []string{""},
					Resources: []string{"pods"},
					Verbs:     []string{"delete"},
				}}
				g.Expect(k8sClient.Update(ctx, role)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("verifying the Role rules are restored")
			Eventually(func(g Gomega) {
				role := &rbacv1.Role{}
				g.Expect(k8sClient.Get(ctx, roleNN, role)).To(Succeed())
				g.Expect(role.Rules).To(Equal(originalRules))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("restores RoleBinding subjects when modified", func(ctx context.Context) {
			startManager(nil)

			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			rbNN := types.NamespacedName{Name: infoRoleBindingName, Namespace: infoNamespace}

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
		})
	})

	Context("OpenShift ClusterVersion watch", func() {
		It("should not include cluster version info in info.json without ClusterInfo", func(ctx context.Context) {
			startManager(nil)

			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			cmNN := types.NamespacedName{Name: infoConfigMapName, Namespace: infoNamespace}
			Eventually(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
				g.Expect(cm.Data).To(HaveKey("info.json"))

				var info map[string]interface{}
				g.Expect(json.Unmarshal([]byte(cm.Data["info.json"]), &info)).To(Succeed())
				g.Expect(info).NotTo(HaveKey("openshiftVersion"))
				g.Expect(info).NotTo(HaveKey("kubernetesVersion"))
				g.Expect(info).NotTo(HaveKey("clusterId"))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("should include cluster version info in info.json on OpenShift", func(ctx context.Context) {
			By("building OpenShift cluster info")
			mockDiscovery := &MockDiscoveryClient{
				resources: map[string]*metav1.APIResourceList{
					"config.openshift.io/v1": {
						APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}},
					},
				},
			}
			mockDiscovery.SetVersion("v1.29.0")
			openShiftClusterInfo, err := clusterinfo.DetectWithClient(mockDiscovery)
			Expect(err).NotTo(HaveOccurred())

			startManager(openShiftClusterInfo)

			By("creating the ClusterVersion resource")
			clusterVersion := &configv1.ClusterVersion{
				ObjectMeta: metav1.ObjectMeta{Name: "version"},
				Spec: configv1.ClusterVersionSpec{
					ClusterID: "test-cluster-id-12345",
				},
			}
			Expect(k8sClient.Create(ctx, clusterVersion)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, clusterVersion)

			clusterVersion.Status = configv1.ClusterVersionStatus{
				History: []configv1.UpdateHistory{
					{
						State:       configv1.CompletedUpdate,
						Version:     "4.15.0",
						StartedTime: metav1.Now(),
					},
				},
			}
			Expect(k8sClient.Status().Update(ctx, clusterVersion)).To(Succeed())

			By("creating the KonfluxInfo CR")
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			By("verifying info.json contains OpenShift version info")
			cmNN := types.NamespacedName{Name: infoConfigMapName, Namespace: infoNamespace}
			Eventually(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
				g.Expect(cm.Data).To(HaveKey("info.json"))

				var info map[string]interface{}
				g.Expect(json.Unmarshal([]byte(cm.Data["info.json"]), &info)).To(Succeed())
				g.Expect(info["kubernetesVersion"]).To(Equal("v1.29.0"))
				g.Expect(info["openshiftVersion"]).To(Equal("4.15.0"))
				g.Expect(info["clusterId"]).To(Equal("test-cluster-id-12345"))
				g.Expect(info).NotTo(HaveKey("imageProxy"), "imageProxy should be absent when no Ingress config exists")
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})
	})

	Context("OpenShift imageProxy", func() {
		It("should not include imageProxy in info.json without ClusterInfo", func(ctx context.Context) {
			startManager(nil)

			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			cmNN := types.NamespacedName{Name: infoConfigMapName, Namespace: infoNamespace}
			Eventually(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
				g.Expect(cm.Data).To(HaveKey("info.json"))

				var info map[string]interface{}
				g.Expect(json.Unmarshal([]byte(cm.Data["info.json"]), &info)).To(Succeed())
				g.Expect(info).NotTo(HaveKey("imageProxy"))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("should include imageProxy in info.json on OpenShift when ingress domain is available", func(ctx context.Context) {
			By("building OpenShift cluster info")
			mockDiscovery := &MockDiscoveryClient{
				resources: map[string]*metav1.APIResourceList{
					"config.openshift.io/v1": {
						APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}},
					},
				},
			}
			mockDiscovery.SetVersion("v1.29.0")
			openShiftClusterInfo, err := clusterinfo.DetectWithClient(mockDiscovery)
			Expect(err).NotTo(HaveOccurred())

			startManager(openShiftClusterInfo)

			By("creating the OpenShift Ingress config")
			ingressConfig := &configv1.Ingress{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
				Spec: configv1.IngressSpec{
					Domain: "apps.test-cluster.example.com",
				},
			}
			Expect(k8sClient.Create(ctx, ingressConfig)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, ingressConfig)

			By("creating the ClusterVersion resource")
			clusterVersion := &configv1.ClusterVersion{
				ObjectMeta: metav1.ObjectMeta{Name: "version"},
				Spec: configv1.ClusterVersionSpec{
					ClusterID: "test-cluster-id",
				},
			}
			Expect(k8sClient.Create(ctx, clusterVersion)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, clusterVersion)

			clusterVersion.Status = configv1.ClusterVersionStatus{
				History: []configv1.UpdateHistory{
					{State: configv1.CompletedUpdate, Version: "4.15.0", StartedTime: metav1.Now()},
				},
			}
			Expect(k8sClient.Status().Update(ctx, clusterVersion)).To(Succeed())

			By("creating the KonfluxInfo CR")
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			By("verifying info.json contains imageProxy")
			cmNN := types.NamespacedName{Name: infoConfigMapName, Namespace: infoNamespace}
			Eventually(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
				g.Expect(cm.Data).To(HaveKey("info.json"))

				var info map[string]interface{}
				g.Expect(json.Unmarshal([]byte(cm.Data["info.json"]), &info)).To(Succeed())

				imageProxy, ok := info["imageProxy"].(map[string]interface{})
				g.Expect(ok).To(BeTrue(), "imageProxy should be present in info.json")
				g.Expect(imageProxy["url"]).To(Equal("https://image-rbac-proxy.apps.test-cluster.example.com"))
				g.Expect(imageProxy["oauthPath"]).To(Equal("/oauth"))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("should add imageProxy after Ingress config is created (watch triggers re-reconcile)", func(ctx context.Context) {
			By("building OpenShift cluster info")
			mockDiscovery := &MockDiscoveryClient{
				resources: map[string]*metav1.APIResourceList{
					"config.openshift.io/v1": {
						APIResources: []metav1.APIResource{{Kind: "ClusterVersion"}},
					},
				},
			}
			mockDiscovery.SetVersion("v1.29.0")
			openShiftClusterInfo, err := clusterinfo.DetectWithClient(mockDiscovery)
			Expect(err).NotTo(HaveOccurred())

			startManager(openShiftClusterInfo)

			By("creating the ClusterVersion resource (no Ingress config yet)")
			clusterVersion := &configv1.ClusterVersion{
				ObjectMeta: metav1.ObjectMeta{Name: "version"},
				Spec: configv1.ClusterVersionSpec{
					ClusterID: "test-cluster-id",
				},
			}
			Expect(k8sClient.Create(ctx, clusterVersion)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, clusterVersion)

			clusterVersion.Status = configv1.ClusterVersionStatus{
				History: []configv1.UpdateHistory{
					{State: configv1.CompletedUpdate, Version: "4.15.0", StartedTime: metav1.Now()},
				},
			}
			Expect(k8sClient.Status().Update(ctx, clusterVersion)).To(Succeed())

			By("verifying Ingress 'cluster' does not exist (precondition)")
			ingressCheck := &configv1.Ingress{}
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: "cluster"}, ingressCheck))).
				To(BeTrue(), "Ingress 'cluster' should not exist at this point")

			By("creating the KonfluxInfo CR")
			cr := &konfluxv1alpha1.KonfluxInfo{
				ObjectMeta: metav1.ObjectMeta{Name: CRName},
			}
			Expect(k8sClient.Create(ctx, cr)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, cr)

			cmNN := types.NamespacedName{Name: infoConfigMapName, Namespace: infoNamespace}

			By("verifying info.json has no imageProxy (Ingress config does not exist)")
			Eventually(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())
				g.Expect(cm.Data).To(HaveKey("info.json"))

				var info map[string]interface{}
				g.Expect(json.Unmarshal([]byte(cm.Data["info.json"]), &info)).To(Succeed())
				g.Expect(info).NotTo(HaveKey("imageProxy"))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("creating the OpenShift Ingress config (triggers watch)")
			ingressConfig := &configv1.Ingress{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
				Spec: configv1.IngressSpec{
					Domain: "apps.late-cluster.example.com",
				},
			}
			Expect(k8sClient.Create(ctx, ingressConfig)).To(Succeed())
			DeferCleanup(testutil.DeleteAndWait, k8sClient, ingressConfig)

			By("verifying imageProxy appears after Ingress config is created")
			Eventually(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, cmNN, cm)).To(Succeed())

				var info map[string]interface{}
				g.Expect(json.Unmarshal([]byte(cm.Data["info.json"]), &info)).To(Succeed())

				imageProxy, ok := info["imageProxy"].(map[string]interface{})
				g.Expect(ok).To(BeTrue(), "imageProxy should appear after Ingress config is created")
				g.Expect(imageProxy["url"]).To(Equal("https://image-rbac-proxy.apps.late-cluster.example.com"))
				g.Expect(imageProxy["oauthPath"]).To(Equal("/oauth"))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})
	})
})
