/*
Copyright 2026 Konflux CI.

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

package ui

import (
	"context"
	"encoding/base64"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/clock"
	testclock "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/oauth2proxy"
)

const testMetricsOIDCIssuer = "https://issuer.example.test"

func testServiceAccountToken(issuer string) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"iss":%q}`, issuer)))
	return "eyJhbGciOiJub25lIn0." + payload + ".signature"
}

type fakeUIOIDCDiscovery struct {
	provider oauth2proxy.OIDCProviderConfig
	err      error
}

func (d fakeUIOIDCDiscovery) Discover(context.Context) (oauth2proxy.OIDCProviderConfig, error) {
	return d.provider, d.err
}

// fakeUITokenCreator is a test-local implementation of kubernetes.TokenCreator.
type fakeUITokenCreator struct {
	token             string
	expiresAt         time.Time
	calls             int
	err               error
	RecordedAudiences []string
}

func (f *fakeUITokenCreator) CreateScraperToken(
	_ context.Context,
	_ types.NamespacedName,
	_ time.Duration,
	audiences []string,
) (string, time.Time, error) {
	f.calls++
	f.RecordedAudiences = audiences
	if f.err != nil {
		return "", time.Time{}, f.err
	}
	return f.token, f.expiresAt, nil
}

const (
	uiMetricsReaderCRBName = "prometheus-konflux-ui-proxy-metrics-reader"
)

var uiClusterScopedMetricsChildren = []client.Object{
	&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: uiMetricsReaderCRBName}},
	&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "konflux-ui-proxy-metrics-reader"}},
	&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "dex"}},
	&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "dex"}},
	&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "konflux-proxy"}},
	&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "konflux-proxy"}},
	&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "konflux-proxy-namespace-lister"}},
	&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "konflux-proxy-namespace-lister"}},
}

func testUIWithComponentMetrics(metrics *konfluxv1alpha1.ComponentMetricsConfig) *konfluxv1alpha1.KonfluxUI {
	return &konfluxv1alpha1.KonfluxUI{
		ObjectMeta: metav1.ObjectMeta{Name: CRName},
		Spec: konfluxv1alpha1.KonfluxUISpec{
			ComponentMetrics: metrics,
		},
	}
}

var _ = Describe("UI Prometheus scrape token", func() {
	startManagerWithTokenCreator := func(
		tokenCreator kubernetes.TokenCreator,
		clk clock.Clock,
	) chan event.TypedGenericEvent[client.Object] {
		mgrCtx, mgrCancel := context.WithCancel(testEnv.Ctx)
		mgr := testutil.NewTestManager(testEnv)
		rotationEvents := make(chan event.TypedGenericEvent[client.Object], 1)
		oidcDiscovery := oauth2proxy.OIDCDiscovery(fakeUIOIDCDiscovery{
			provider: oauth2proxy.OIDCProviderConfig{
				IssuerURL: testMetricsOIDCIssuer,
			},
		})
		reconciler := &KonfluxUIReconciler{
			Client:               mgr.GetClient(),
			Scheme:               mgr.GetScheme(),
			ObjectStore:          objectStore,
			ClusterInfo:          nil,
			MetricsOIDCDiscovery: oidcDiscovery,
			TokenCreator:         tokenCreator,
			SecretReader:         mgr.GetAPIReader(),
			TokenRotationEvents:  rotationEvents,
		}
		if clk != nil {
			reconciler.Clock = clk
		}
		Expect(reconciler.SetupWithManager(mgr)).To(Succeed())
		waitForStop := testutil.StartManagerWithContext(mgrCtx, mgr)
		DeferCleanup(func() {
			mgrCancel()
			waitForStop()
		})
		return rotationEvents
	}

	BeforeEach(func(ctx context.Context) {
		_ = kubernetes.IgnoreScrapeTokenNotFound(k8sClient.Delete(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      kubernetes.ScrapeTokenSecretName,
				Namespace: uiNamespace,
			},
		}))
		_ = client.IgnoreNotFound(k8sClient.Delete(ctx, &konfluxv1alpha1.KonfluxUI{
			ObjectMeta: metav1.ObjectMeta{Name: CRName},
		}))
		sm := &unstructured.Unstructured{}
		sm.SetGroupVersionKind(schema.GroupVersionKind{
			Group: "monitoring.coreos.com", Version: "v1", Kind: "ServiceMonitor",
		})
		sm.SetNamespace(uiNamespace)
		sm.SetName(uiServiceMonitorName)
		_ = client.IgnoreNotFound(k8sClient.Delete(ctx, sm))
		_ = client.IgnoreNotFound(k8sClient.Delete(ctx, &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name:      kubernetes.MetricsScraperServiceAccountName,
				Namespace: uiNamespace,
			},
		}))
	})

	Context("when component metrics are enabled", func() {
		BeforeEach(func(ctx context.Context) {
			testutil.EnsureNamedMetricsTLSSecret(ctx, k8sClient, uiNamespace, uiTLSSecretName)
		})

		It("creates prometheus-scrape-token and wires ServiceMonitor bearerTokenSecret", func(ctx context.Context) {
			clk := testclock.NewFakeClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
			fake := &fakeUITokenCreator{
				token:     testServiceAccountToken(testMetricsOIDCIssuer),
				expiresAt: clk.Now().Add(time.Hour),
			}
			rotationEvents := startManagerWithTokenCreator(fake, clk)

			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			secretNN := types.NamespacedName{
				Name:      kubernetes.ScrapeTokenSecretName,
				Namespace: uiNamespace,
			}
			By("verifying prometheus-scrape-token is created")
			Eventually(func(g Gomega) {
				secret := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, secretNN, secret)).To(Succeed())
				g.Expect(secret.Data[kubernetes.ScrapeTokenSecretKey]).To(Equal([]byte(testServiceAccountToken(testMetricsOIDCIssuer))))
				g.Expect(secret.Annotations).To(HaveKeyWithValue(
					"konflux.konflux-ci.dev/scrape-token-expires-at",
					clk.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			Expect(fake.RecordedAudiences).To(Equal([]string{"konflux-ui-proxy-metrics"}))

			By("verifying metrics oauth2-proxy uses discovered issuer and isolated bearer-token settings")
			deployment := &appsv1.Deployment{}
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: proxyDeploymentName, Namespace: uiNamespace,
				}, deployment)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
			loginProxy := kubernetes.FindContainer(deployment.Spec.Template.Spec.Containers, oauth2ProxyContainerName)
			Expect(loginProxy).NotTo(BeNil())
			Expect(envToMap(loginProxy.Env)["OAUTH2_PROXY_EMAIL_DOMAINS"]).To(Equal("*"))
			metricsProxy := kubernetes.FindContainer(
				deployment.Spec.Template.Spec.Containers, oauth2proxy.MetricsContainerName,
			)
			Expect(metricsProxy).NotTo(BeNil())
			metricsEnv := envToMap(metricsProxy.Env)
			Expect(metricsEnv).To(HaveKeyWithValue("OAUTH2_PROXY_OIDC_ISSUER_URL", testMetricsOIDCIssuer))
			Expect(metricsEnv).To(HaveKeyWithValue("OAUTH2_PROXY_CLIENT_ID", oauth2proxy.MetricsClientID))
			Expect(metricsEnv).To(HaveKeyWithValue("OAUTH2_PROXY_OIDC_EMAIL_CLAIM", "sub"))
			Expect(metricsEnv).To(HaveKeyWithValue("OAUTH2_PROXY_SKIP_JWT_BEARER_TOKENS", "true"))
			Expect(metricsEnv).To(HaveKeyWithValue("OAUTH2_PROXY_BEARER_TOKEN_LOGIN_FALLBACK", "false"))
			Expect(metricsEnv).To(HaveKeyWithValue("OAUTH2_PROXY_COOKIE_NAME", oauth2proxy.MetricsCookieName))
			Expect(metricsEnv).To(HaveKeyWithValue(
				"OAUTH2_PROXY_PROVIDER_CA_FILES", "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"))
			Expect(metricsEnv).NotTo(HaveKey("OAUTH2_PROXY_EMAIL_DOMAINS"))

			By("verifying ServiceMonitor is created with HTTPS bearerTokenSecret and tlsConfig")
			sm := &unstructured.Unstructured{}
			sm.SetGroupVersionKind(schema.GroupVersionKind{
				Group:   "monitoring.coreos.com",
				Version: "v1",
				Kind:    "ServiceMonitor",
			})
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      uiServiceMonitorName,
					Namespace: uiNamespace,
				}, sm)).To(Succeed())
				endpoints, found, err := unstructured.NestedSlice(sm.Object, "spec", "endpoints")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeTrue())
				g.Expect(endpoints).NotTo(BeEmpty())
				ep, ok := endpoints[0].(map[string]interface{})
				g.Expect(ok).To(BeTrue())
				// scheme must be https
				g.Expect(ep["scheme"]).To(Equal("https"))
				// bearerTokenSecret must be wired
				secretRef, found, err := unstructured.NestedMap(ep, "bearerTokenSecret")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeTrue())
				g.Expect(secretRef["name"]).To(Equal(kubernetes.ScrapeTokenSecretName))
				g.Expect(secretRef["key"]).To(Equal(kubernetes.ScrapeTokenSecretKey))
				_, hasFile := ep["bearerTokenFile"]
				g.Expect(hasFile).To(BeFalse())
				// tlsConfig must reference serving-cert CA for verified TLS
				testutil.ExpectVerifiedNamedMetricsEndpointTLS(g, ep,
					"proxy.konflux-ui.svc", uiTLSSecretName)
				g.Expect(sm.GetAnnotations()).To(HaveKey(kubernetes.ServiceMonitorResyncAnnotation))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("verifying metrics-scraper ServiceAccount and CRB subjects")
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      kubernetes.MetricsScraperServiceAccountName,
					Namespace: uiNamespace,
				}, &corev1.ServiceAccount{})).To(Succeed())
				crb := &rbacv1.ClusterRoleBinding{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: uiMetricsReaderCRBName,
				}, crb)).To(Succeed())
				g.Expect(crb.Subjects).To(Equal([]rbacv1.Subject{{
					Kind:      "ServiceAccount",
					Name:      kubernetes.MetricsScraperServiceAccountName,
					Namespace: uiNamespace,
				}}))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("exercising the token rotation event watch source")
			clk.SetTime(clk.Now().Add(40 * time.Minute))
			fake.token = testServiceAccountToken(testMetricsOIDCIssuer)
			fake.expiresAt = clk.Now().Add(time.Hour)
			rotationEvents <- event.TypedGenericEvent[client.Object]{Object: &corev1.Secret{}}
			Eventually(func(g Gomega) {
				secret := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, secretNN, secret)).To(Succeed())
				g.Expect(secret.Data[kubernetes.ScrapeTokenSecretKey]).To(Equal([]byte(testServiceAccountToken(testMetricsOIDCIssuer))))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("ignoring metrics TLS secrets in other namespaces")
			otherSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      uiTLSSecretName,
					Namespace: "default",
				},
			}
			Expect(k8sClient.Create(ctx, otherSecret)).To(Succeed())
			DeferCleanup(func(ctx context.Context) {
				_ = client.IgnoreNotFound(k8sClient.Delete(ctx, otherSecret))
			})
		})

		It("recreates prometheus-scrape-token when deleted", func(ctx context.Context) {
			clk := testclock.NewFakeClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
			fake := &fakeUITokenCreator{
				token:     testServiceAccountToken(testMetricsOIDCIssuer),
				expiresAt: clk.Now().Add(time.Hour),
			}
			startManagerWithTokenCreator(fake, clk)

			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			secretNN := types.NamespacedName{
				Name:      kubernetes.ScrapeTokenSecretName,
				Namespace: uiNamespace,
			}
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, secretNN, &corev1.Secret{})).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			By("deleting the secret")
			Expect(k8sClient.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Name: kubernetes.ScrapeTokenSecretName, Namespace: uiNamespace,
			}})).To(Succeed())

			By("verifying the secret is recreated")
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, secretNN, &corev1.Secret{})).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("holds off applying ServiceMonitor when TLS secret is absent", func(ctx context.Context) {
			testutil.DeleteNamedMetricsTLSSecret(ctx, k8sClient, uiNamespace, uiTLSSecretName)

			clk := testclock.NewFakeClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
			fake := &fakeUITokenCreator{
				token:     testServiceAccountToken(testMetricsOIDCIssuer),
				expiresAt: clk.Now().Add(time.Hour),
			}
			startManagerWithTokenCreator(fake, clk)

			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			sm := &unstructured.Unstructured{}
			sm.SetGroupVersionKind(schema.GroupVersionKind{
				Group: "monitoring.coreos.com", Version: "v1", Kind: "ServiceMonitor",
			})
			Consistently(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      uiServiceMonitorName,
					Namespace: uiNamespace,
				}, sm)
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}).WithTimeout(3 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())

			By("creating the TLS secret — ServiceMonitor should appear")
			testutil.EnsureNamedMetricsTLSSecret(ctx, k8sClient, uiNamespace, uiTLSSecretName)
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      uiServiceMonitorName,
					Namespace: uiNamespace,
				}, sm)).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("reports error when TokenCreator fails", func(ctx context.Context) {
			fake := &fakeUITokenCreator{err: fmt.Errorf("token mint failed")}
			startManagerWithTokenCreator(fake, nil)

			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxUI{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ui), updated)).To(Succeed())
				found := false
				for _, c := range updated.Status.Conditions {
					if c.Type == "Ready" && c.Status == metav1.ConditionFalse {
						found = true
						break
					}
				}
				g.Expect(found).To(BeTrue(), "expected Ready=False condition after TokenCreator failure")
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("reports an actionable error when authenticated JWKS access fails", func(ctx context.Context) {
			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			reconciler := &KonfluxUIReconciler{
				Client:      k8sClient,
				Scheme:      k8sClient.Scheme(),
				ObjectStore: objectStore,
				TokenCreator: &fakeUITokenCreator{
					token: testServiceAccountToken(testMetricsOIDCIssuer),
				},
				MetricsOIDCDiscovery: fakeUIOIDCDiscovery{
					err: fmt.Errorf(
						"authenticated API server JWKS endpoint returned HTTP 403; ensure authenticated GET access to /openid/v1/jwks is allowed for the UI proxy ServiceAccount",
					),
				},
				SecretReader: k8sClient,
			}
			_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(ui)})
			Expect(err).To(MatchError(ContainSubstring("authenticated GET access to /openid/v1/jwks")))

			updated := &konfluxv1alpha1.KonfluxUI{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ui), updated)).To(Succeed())
			var ready *metav1.Condition
			for i := range updated.Status.Conditions {
				if updated.Status.Conditions[i].Type == "Ready" {
					ready = &updated.Status.Conditions[i]
					break
				}
			}
			Expect(ready).NotTo(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionFalse))
			Expect(ready.Message).To(ContainSubstring("authenticated GET access to /openid/v1/jwks"))
		})

		It("fails when the minted token issuer differs from OIDC discovery", func(ctx context.Context) {
			testutil.EnsureNamedMetricsTLSSecret(ctx, k8sClient, uiNamespace, uiTLSSecretName)
			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			reconciler := &KonfluxUIReconciler{
				Client:      k8sClient,
				Scheme:      k8sClient.Scheme(),
				ObjectStore: objectStore,
				TokenCreator: &fakeUITokenCreator{
					token:     testServiceAccountToken("https://different-issuer.example.test"),
					expiresAt: time.Now().Add(time.Hour),
				},
				MetricsOIDCDiscovery: fakeUIOIDCDiscovery{
					provider: oauth2proxy.OIDCProviderConfig{
						IssuerURL: testMetricsOIDCIssuer,
					},
				},
				SecretReader: k8sClient,
			}
			_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(ui)})
			Expect(err).To(MatchError(ContainSubstring(
				"does not match discovered issuer",
			)))
			secret := &corev1.Secret{}
			getErr := k8sClient.Get(ctx, types.NamespacedName{
				Name: kubernetes.ScrapeTokenSecretName, Namespace: uiNamespace,
			}, secret)
			Expect(apierrors.IsNotFound(getErr)).To(BeTrue())
		})
	})

	Context("when component metrics are disabled", func() {
		It("does not create prometheus-scrape-token", func(ctx context.Context) {
			clk := testclock.NewFakeClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
			fake := &fakeUITokenCreator{
				token:     testServiceAccountToken(testMetricsOIDCIssuer),
				expiresAt: clk.Now().Add(time.Hour),
			}
			startManagerWithTokenCreator(fake, clk)

			ui := testUIWithComponentMetrics(&konfluxv1alpha1.ComponentMetricsConfig{Enabled: boolPtr(false)})
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			DeferCleanup(func(ctx context.Context) {
				testutil.DeleteAndWait(ctx, k8sClient, ui)
			})

			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      proxyDeploymentName,
					Namespace: uiNamespace,
				}, &appsv1.Deployment{})).To(Succeed())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

			Consistently(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name: kubernetes.ScrapeTokenSecretName, Namespace: uiNamespace,
				}, &corev1.Secret{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}).WithTimeout(3 * time.Second).WithPolling(500 * time.Millisecond).Should(Succeed())
		})
	})

	Context("applyOperandServiceMonitor error paths", func() {
		It("returns an error when ObjectStore fails to load UI manifests", func(ctx context.Context) {
			reconciler := &KonfluxUIReconciler{
				ObjectStore: &manifests.ObjectStore{},
			}
			err := reconciler.applyOperandServiceMonitor(ctx, nil)
			Expect(err).To(MatchError(ContainSubstring("get manifests for ServiceMonitor apply")))
		})

		It("returns an error when ServiceMonitor is missing from manifests", func(ctx context.Context) {
			err := applyServiceMonitorFromObjects(ctx, nil, nil)
			Expect(err).To(MatchError(ContainSubstring("not found in embedded manifests")))
		})
	})
})

// boolPtr is a helper to get a pointer to a bool literal.
func boolPtr(b bool) *bool { return &b }
