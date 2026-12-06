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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"k8s.io/client-go/rest"
	"k8s.io/utils/clock"
	testclock "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
)

// fakeUITokenCreator is a test-local implementation of kubernetes.TokenCreator.
type fakeUITokenCreator struct {
	token     string
	expiresAt time.Time
	calls     int
	audiences []string
	err       error
}

func (f *fakeUITokenCreator) CreateScraperToken(
	_ context.Context,
	_ types.NamespacedName,
	_ time.Duration,
	audiences []string,
) (string, time.Time, error) {
	f.calls++
	f.audiences = append([]string(nil), audiences...)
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

type fakeOIDCDiscovery struct {
	issuer string
	err    error
}

func (f *fakeOIDCDiscovery) DiscoverAndVerifyJWKS(_ context.Context) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	return f.issuer, nil
}

func makeFakeJWTWithIssuer(issuer string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(map[string]string{
		"iss": issuer,
		"sub": "system:serviceaccount:konflux-ui:metrics-scraper",
	})
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	return header + "." + payload + ".fakesig"
}

var _ = Describe("UI Prometheus scrape token", func() {
	startManagerWithTokenCreator := func(tokenCreator kubernetes.TokenCreator, clk clock.Clock, oidcDiscovery OIDCDiscovery) chan event.TypedGenericEvent[client.Object] {
		mgrCtx, mgrCancel := context.WithCancel(testEnv.Ctx)
		mgr := testutil.NewTestManager(testEnv)
		rotationEvents := make(chan event.TypedGenericEvent[client.Object], 1)
		reconciler := &KonfluxUIReconciler{
			Client:              mgr.GetClient(),
			Scheme:              mgr.GetScheme(),
			ObjectStore:         objectStore,
			ClusterInfo:         nil,
			TokenCreator:        tokenCreator,
			SecretReader:        mgr.GetAPIReader(),
			TokenRotationEvents: rotationEvents,
			OIDCDiscovery:       oidcDiscovery,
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
				token:     "ui-envtest-scrape-token",
				expiresAt: clk.Now().Add(time.Hour),
			}
			rotationEvents := startManagerWithTokenCreator(fake, clk, nil)

			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			secretNN := types.NamespacedName{
				Name:      kubernetes.ScrapeTokenSecretName,
				Namespace: uiNamespace,
			}
			By("verifying prometheus-scrape-token is created with UI audience")
			Eventually(func(g Gomega) {
				secret := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, secretNN, secret)).To(Succeed())
				g.Expect(secret.Data[kubernetes.ScrapeTokenSecretKey]).To(Equal([]byte("ui-envtest-scrape-token")))
				g.Expect(secret.Annotations).To(HaveKeyWithValue(
					"konflux.konflux-ci.dev/scrape-token-expires-at",
					clk.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				))
				g.Expect(fake.audiences).To(Equal([]string{uiMetricsAudience}))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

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
			fake.token = "ui-after-rotation-event"
			fake.expiresAt = clk.Now().Add(time.Hour)
			rotationEvents <- event.TypedGenericEvent[client.Object]{Object: &corev1.Secret{}}
			Eventually(func(g Gomega) {
				secret := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, secretNN, secret)).To(Succeed())
				g.Expect(secret.Data[kubernetes.ScrapeTokenSecretKey]).To(Equal([]byte("ui-after-rotation-event")))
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
				token:     "ui-envtest-scrape-token",
				expiresAt: clk.Now().Add(time.Hour),
			}
			startManagerWithTokenCreator(fake, clk, nil)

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
				token:     "ui-envtest-scrape-token",
				expiresAt: clk.Now().Add(time.Hour),
			}
			startManagerWithTokenCreator(fake, clk, nil)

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
			startManagerWithTokenCreator(fake, nil, nil)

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
	})

	Context("when component metrics are disabled", func() {
		It("does not create prometheus-scrape-token", func(ctx context.Context) {
			clk := testclock.NewFakeClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
			fake := &fakeUITokenCreator{
				token:     "ui-envtest-scrape-token",
				expiresAt: clk.Now().Add(time.Hour),
			}
			startManagerWithTokenCreator(fake, clk, nil)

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

	Context("OIDC issuer and JWKS verification", func() {
		It("fails reconcile when discovery issuer and minted token iss differ", func(ctx context.Context) {
			clk := testclock.NewFakeClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
			fake := &fakeUITokenCreator{
				token:     makeFakeJWTWithIssuer("https://other-issuer.example.com"),
				expiresAt: clk.Now().Add(time.Hour),
			}
			startManagerWithTokenCreator(fake, clk, &fakeOIDCDiscovery{
				issuer: "https://kubernetes.default.svc",
			})

			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			Eventually(func(g Gomega) {
				updated := &konfluxv1alpha1.KonfluxUI{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ui), updated)).To(Succeed())
				found := false
				for _, c := range updated.Status.Conditions {
					if c.Type == "Ready" && c.Status == metav1.ConditionFalse &&
						c.Message != "" {
						found = true
						break
					}
				}
				g.Expect(found).To(BeTrue(), "expected Ready=False condition when discovery issuer != token iss")
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("succeeds OIDC discovery when anonymous /openid/v1/jwks returns 200", func(ctx context.Context) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					_, _ = w.Write([]byte(`{"issuer":"https://kubernetes.default.svc"}`))
				case "/openid/v1/jwks":
					if r.Header.Get("Authorization") != "" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_, _ = w.Write([]byte(`{"keys":[]}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			_, err := NewRESTOIDCDiscovery(nil)
			Expect(err).To(HaveOccurred())

			disc, err := NewRESTOIDCDiscovery(&rest.Config{
				Host:        srv.URL,
				BearerToken: "test-token",
				TLSClientConfig: rest.TLSClientConfig{
					Insecure: true,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			issuer, err := disc.DiscoverAndVerifyJWKS(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(issuer).To(Equal("https://kubernetes.default.svc"))
		})

		It("succeeds reconcile when discovery issuer and minted token iss match", func(ctx context.Context) {
			testutil.EnsureNamedMetricsTLSSecret(ctx, k8sClient, uiNamespace, uiTLSSecretName)
			clk := testclock.NewFakeClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
			fake := &fakeUITokenCreator{
				token:     makeFakeJWTWithIssuer("https://kubernetes.default.svc"),
				expiresAt: clk.Now().Add(time.Hour),
			}
			startManagerWithTokenCreator(fake, clk, &fakeOIDCDiscovery{
				issuer: "https://kubernetes.default.svc",
			})

			ui := testUIWithComponentMetrics(testutil.DefaultComponentMetricsConfig())
			Expect(k8sClient.Create(ctx, ui)).To(Succeed())
			testutil.DeferCleanupParentAndChildren(k8sClient, ui, uiClusterScopedMetricsChildren...)

			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      kubernetes.ScrapeTokenSecretName,
					Namespace: uiNamespace,
				}, &corev1.Secret{})).To(Succeed())
				cm := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      "oauth2-proxy-metrics-allowed-subjects",
					Namespace: uiNamespace,
				}, cm)).To(Succeed())
				g.Expect(cm.Data["allowed-subjects"]).To(Equal("system:serviceaccount:konflux-ui:metrics-scraper\n"))
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
		})

		It("rejects malformed JWTs in extractJWTIssuer", func() {
			_, err := extractJWTIssuer([]byte("not-a-jwt"))
			Expect(err).To(MatchError(ContainSubstring("expected JWT with 3 segments")))
			_, err = extractJWTIssuer([]byte("a.!!!.c"))
			Expect(err).To(MatchError(ContainSubstring("decode JWT payload")))
			_, err = extractJWTIssuer([]byte(makeFakeJWTWithIssuer("")))
			Expect(err).To(MatchError(ContainSubstring("missing iss claim")))
		})

		It("fails OIDC discovery when anonymous /openid/v1/jwks returns non-200", func(ctx context.Context) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					if r.Header.Get("Authorization") != "Bearer test-token" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = w.Write([]byte(`{"issuer":"https://kubernetes.default.svc"}`))
				case "/openid/v1/jwks":
					// Must be unauthenticated; return 403 to simulate missing anonymous RBAC.
					w.WriteHeader(http.StatusForbidden)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			disc, err := NewRESTOIDCDiscovery(&rest.Config{
				Host:        srv.URL,
				BearerToken: "test-token",
				TLSClientConfig: rest.TLSClientConfig{
					Insecure: true,
				},
			})
			Expect(err).NotTo(HaveOccurred())
			_, err = disc.DiscoverAndVerifyJWKS(ctx)
			Expect(err).To(MatchError(ContainSubstring("unauthenticated GET /openid/v1/jwks returned status 403")))
		})

		It("handles OIDC discovery and verifyScrapeTokenIssuer error paths", func(ctx context.Context) {
			cases := []struct {
				name    string
				handler http.HandlerFunc
				wantErr string
			}{
				{
					name: "non-200 discovery status",
					handler: func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusInternalServerError)
					},
					wantErr: "returned status 500",
				},
				{
					name: "invalid discovery JSON",
					handler: func(w http.ResponseWriter, _ *http.Request) {
						_, _ = w.Write([]byte(`{not-json`))
					},
					wantErr: "decode /.well-known/openid-configuration",
				},
				{
					name: "missing issuer in discovery",
					handler: func(w http.ResponseWriter, _ *http.Request) {
						_, _ = w.Write([]byte(`{"issuer":""}`))
					},
					wantErr: "missing issuer",
				},
			}
			for _, tc := range cases {
				srv := httptest.NewTLSServer(tc.handler)
				disc, err := NewRESTOIDCDiscovery(&rest.Config{
					Host:            srv.URL,
					TLSClientConfig: rest.TLSClientConfig{Insecure: true},
				})
				Expect(err).NotTo(HaveOccurred(), tc.name)
				_, err = disc.DiscoverAndVerifyJWKS(ctx)
				srv.Close()
				Expect(err).To(MatchError(ContainSubstring(tc.wantErr)), tc.name)
			}

			// Unreachable API server triggers authClient.Do error
			badDisc, err := NewRESTOIDCDiscovery(&rest.Config{
				Host:            "https://127.0.0.1:1",
				TLSClientConfig: rest.TLSClientConfig{Insecure: true},
			})
			Expect(err).NotTo(HaveOccurred())
			_, err = badDisc.DiscoverAndVerifyJWKS(ctx)
			Expect(err).To(MatchError(ContainSubstring("fetch /.well-known/openid-configuration")))

			// verifyScrapeTokenIssuer with SecretReader == nil and missing secret
			reconciler := &KonfluxUIReconciler{Client: k8sClient}
			err = reconciler.verifyScrapeTokenIssuer(ctx, "https://kubernetes.default.svc")
			Expect(err).To(MatchError(ContainSubstring("read scrape token secret")))

			// verifyScrapeTokenIssuer with malformed JWT in existing secret
			Expect(k8sClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      kubernetes.ScrapeTokenSecretName,
					Namespace: uiNamespace,
				},
				Data: map[string][]byte{kubernetes.ScrapeTokenSecretKey: []byte("not-a-jwt")},
			})).To(Succeed())
			err = reconciler.verifyScrapeTokenIssuer(ctx, "https://kubernetes.default.svc")
			Expect(err).To(MatchError(ContainSubstring("parse scrape token issuer")))
			Expect(k8sClient.Delete(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      kubernetes.ScrapeTokenSecretName,
					Namespace: uiNamespace,
				},
			})).To(Succeed())

			// Reconcile fails when OIDCDiscovery fails
			startManagerWithTokenCreator(&fakeUITokenCreator{token: "t", expiresAt: time.Now().Add(time.Hour)}, nil, &fakeOIDCDiscovery{
				err: fmt.Errorf("jwks unreachable"),
			})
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
				g.Expect(found).To(BeTrue())
			}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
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

		It("sends an empty audience list for non-UI EnsurePrometheusScrapeToken calls", func(ctx context.Context) {
			clk := testclock.NewFakeClock(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
			fake := &fakeUITokenCreator{
				token:     "non-ui-token",
				expiresAt: clk.Now().Add(time.Hour),
			}
			_, err := kubernetes.EnsurePrometheusScrapeToken(ctx, kubernetes.EnsureScrapeTokenInput{
				Client:           k8sClient,
				Clock:            clk,
				TokenCreator:     fake,
				Scraper:          kubernetes.OperandMetricsScraperSA("non-ui-ns"),
				OperandNamespace: "non-ui-ns",
				Apply:            func(context.Context, *corev1.Secret) error { return nil },
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(fake.calls).To(Equal(1))
			Expect(fake.audiences).To(BeEmpty())
		})
	})
})

// boolPtr is a helper to get a pointer to a bool literal.
func boolPtr(b bool) *bool { return &b }
