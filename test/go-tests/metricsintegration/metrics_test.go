package metricsintegration

import (
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/test/go-tests/pkg/metricsauth"
)

func init() {
	loadMetricsCatalog()
}

var _ = Describe("Metrics scraping", func() {
	Expect(metricsCatalog).NotTo(BeNil())
	Expect(metricsCatalog.Targets).NotTo(BeEmpty())

	for _, target := range metricsCatalog.Targets {
		target := target
		It("scrapes "+target.ID,
			Label("metrics", target.LabelGroup()),
			func(ctx SpecContext) {
				scrapeTarget(ctx, target)
			},
		)
	}

	It("enforces bearer token auth on konflux-ui-proxy :2112",
		Label("metrics", "metrics-component"),
		func(ctx SpecContext) {
			var uiTarget metricsauth.Target
			var found bool
			for _, t := range metricsCatalog.Targets {
				if t.ID == "konflux-ui-proxy" {
					uiTarget = t
					found = true
					break
				}
			}
			Expect(found).To(BeTrue(), "konflux-ui-proxy target must be in default catalog")

			Eventually(func(g Gomega) {
				ready, err := metricsauth.WaitForServiceEndpointsReady(ctx, kubeClient, uiTarget.Namespace, uiTarget.Service, uiTarget.Port)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(ready).To(BeTrue(), "konflux-ui-proxy metrics endpoints should be ready")
			}).WithTimeout(metricsReadyTimeout).WithPolling(metricsReadyInterval).Should(Succeed())

			var caCert []byte
			Eventually(func(g Gomega) {
				var caErr error
				caCert, caErr = metricsauth.SecretBytes(ctx, kubeClient, uiTarget.Namespace, uiTarget.MetricsCASecret, metricsauth.MetricsCACertKey)
				g.Expect(caErr).NotTo(HaveOccurred())
				g.Expect(caCert).NotTo(BeEmpty())
			}).WithTimeout(metricsReadyTimeout).WithPolling(metricsReadyInterval).Should(Succeed())

			pf, err := metricsauth.StartPortForward(ctx, kubeREST, metricsauth.ServiceRef{
				Namespace: uiTarget.Namespace,
				Name:      uiTarget.Service,
				Port:      uiTarget.Port,
			})
			Expect(err).NotTo(HaveOccurred())
			defer pf.Close()

			scrapeURL := metricsauth.LocalMetricsURL(pf.LocalPort(), uiTarget.Path, uiTarget.Scheme)
			tlsCfg := uiTarget.ScrapeTLSConfigFor(caCert)

			By("rejecting requests without an Authorization header")
			noAuthRes, err := metricsauth.ScrapeLocal(ctx, scrapeURL, "", uiTarget.Scheme, tlsCfg)
			Expect(err).NotTo(HaveOccurred())
			Expect(noAuthRes.StatusCode).To(Or(Equal(http.StatusUnauthorized), Equal(http.StatusForbidden)))

			By("rejecting a metrics-scraper token with the default API server audience")
			wrongAudTok, err := metricsauth.ServiceAccountToken(ctx, kubeREST, uiTarget.Namespace, kubernetes.MetricsScraperServiceAccountName)
			Expect(err).NotTo(HaveOccurred())
			wrongAudRes, err := metricsauth.ScrapeLocal(ctx, scrapeURL, wrongAudTok, uiTarget.Scheme, tlsCfg)
			Expect(err).NotTo(HaveOccurred())
			Expect(wrongAudRes.StatusCode).To(Or(Equal(http.StatusUnauthorized), Equal(http.StatusForbidden)))

			By("rejecting a token for another ServiceAccount even with the UI metrics audience")
			otherSATok, err := metricsauth.ServiceAccountTokenWithAudiences(ctx, kubeREST, uiTarget.Namespace, "proxy", []string{"konflux-ui-proxy-metrics"})
			Expect(err).NotTo(HaveOccurred())
			otherSARes, err := metricsauth.ScrapeLocal(ctx, scrapeURL, otherSATok, uiTarget.Scheme, tlsCfg)
			Expect(err).NotTo(HaveOccurred())
			Expect(otherSARes.StatusCode).To(Or(Equal(http.StatusUnauthorized), Equal(http.StatusForbidden)))
		},
	)
})

func scrapeTarget(ctx SpecContext, target metricsauth.Target) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		ready, err := metricsauth.WaitForServiceEndpointsReady(ctx, kubeClient, target.Namespace, target.Service, target.Port)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(ready).To(BeTrue(), "metrics service endpoints should be ready")
	}).WithTimeout(metricsReadyTimeout).WithPolling(metricsReadyInterval).Should(Succeed())

	var token string
	if target.ScrapeTokenSecret != "" {
		Eventually(func(g Gomega) {
			var tokenErr error
			token, tokenErr = metricsauth.SecretToken(ctx, kubeClient, target.Namespace, target.ScrapeTokenSecret, kubernetes.ScrapeTokenSecretKey)
			g.Expect(tokenErr).NotTo(HaveOccurred())
			g.Expect(token).NotTo(BeEmpty())
		}).WithTimeout(metricsReadyTimeout).WithPolling(metricsReadyInterval).Should(Succeed())
	}

	var caCert []byte
	if target.MetricsCASecret != "" {
		Eventually(func(g Gomega) {
			var caErr error
			caCert, caErr = metricsauth.SecretBytes(ctx, kubeClient, target.Namespace, target.MetricsCASecret, metricsauth.MetricsCACertKey)
			g.Expect(caErr).NotTo(HaveOccurred())
			g.Expect(caCert).NotTo(BeEmpty())
		}).WithTimeout(metricsReadyTimeout).WithPolling(metricsReadyInterval).Should(Succeed())
	}

	pf, err := metricsauth.StartPortForward(ctx, kubeREST, metricsauth.ServiceRef{
		Namespace: target.Namespace,
		Name:      target.Service,
		Port:      target.Port,
	})
	Expect(err).NotTo(HaveOccurred())
	defer pf.Close()

	scrapeURL := metricsauth.LocalMetricsURL(pf.LocalPort(), target.Path, target.Scheme)
	result, err := metricsauth.ScrapeLocal(ctx, scrapeURL, token, target.Scheme, target.ScrapeTLSConfigFor(caCert))
	Expect(err).NotTo(HaveOccurred())
	Expect(metricsauth.ValidatePrometheusText(result, target.BodyMustMatchAny)).To(Succeed())
}
