package metricsauth

import (
	"os"
	"sync"

	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
)

var (
	defaultCatalogOnce sync.Once
	defaultCatalog     *Catalog
	defaultCatalogErr  error
)

var prometheusBodyMatchers = []string{
	"workqueue_",
	"controller_runtime_",
	"go_gc_",
}

var namespaceListerBodyMatchers = []string{
	"namespace_lister_",
	"go_gc_",
}

// DefaultCatalog returns the built-in scrape targets for cluster integration tests.
func DefaultCatalog() (*Catalog, error) {
	defaultCatalogOnce.Do(func() {
		insecureSkipVerify := false
		catalog := &Catalog{
			Targets: []Target{
				{
					ID:                       "konflux-operator",
					Group:                    TargetGroupOperator,
					Namespace:                "konflux-operator",
					Service:                  "konflux-operator-controller-manager-metrics-service",
					Scheme:                   "https",
					PortName:                 "https",
					Port:                     8443,
					Path:                     "/metrics",
					TLSInsecureSkipVerify:    &insecureSkipVerify,
					MetricsCASecret:          MetricsCASecretName,
					MetricsReaderClusterRole: "konflux-operator-metrics-reader",
					ScrapeTokenSecret:        kubernetes.ScrapeTokenSecretName,
					BodyMustMatchAny:         prometheusBodyMatchers,
				},
				{
					ID:                       "build-service",
					Group:                    TargetGroupComponent,
					Namespace:                "build-service",
					Service:                  "build-service-controller-manager-metrics-service",
					Scheme:                   "https",
					PortName:                 "https",
					Port:                     8443,
					Path:                     "/metrics",
					TLSInsecureSkipVerify:    &insecureSkipVerify,
					MetricsCASecret:          MetricsCASecretName,
					MetricsReaderClusterRole: "build-service-metrics-reader",
					ScrapeTokenSecret:        kubernetes.ScrapeTokenSecretName,
					BodyMustMatchAny:         prometheusBodyMatchers,
				},
				{
					ID:                       "integration-service",
					Group:                    TargetGroupComponent,
					Namespace:                "integration-service",
					Service:                  "integration-service-controller-manager-metrics-service",
					Scheme:                   "https",
					PortName:                 "https",
					Port:                     8443,
					Path:                     "/metrics",
					TLSInsecureSkipVerify:    &insecureSkipVerify,
					MetricsCASecret:          MetricsCASecretName,
					MetricsReaderClusterRole: "integration-service-metrics-reader",
					ScrapeTokenSecret:        kubernetes.ScrapeTokenSecretName,
					BodyMustMatchAny:         prometheusBodyMatchers,
				},
				{
					ID:                       "release-service",
					Group:                    TargetGroupComponent,
					Namespace:                "release-service",
					Service:                  "release-service-controller-manager-metrics-service",
					Scheme:                   "https",
					PortName:                 "https",
					Port:                     8443,
					Path:                     "/metrics",
					TLSInsecureSkipVerify:    &insecureSkipVerify,
					MetricsCASecret:          MetricsCASecretName,
					MetricsReaderClusterRole: "release-service-metrics-reader",
					ScrapeTokenSecret:        kubernetes.ScrapeTokenSecretName,
					BodyMustMatchAny:         prometheusBodyMatchers,
				},
				{
					ID:                       "image-controller",
					Group:                    TargetGroupComponent,
					Namespace:                "image-controller",
					Service:                  "image-controller-controller-manager-metrics-service",
					Scheme:                   "https",
					PortName:                 "https",
					Port:                     8443,
					Path:                     "/metrics",
					TLSInsecureSkipVerify:    &insecureSkipVerify,
					MetricsCASecret:          MetricsCASecretName,
					MetricsReaderClusterRole: "image-controller-metrics-reader",
					ScrapeTokenSecret:        kubernetes.ScrapeTokenSecretName,
					BodyMustMatchAny:         prometheusBodyMatchers,
				},
				{
					ID:                       "namespace-lister",
					Group:                    TargetGroupComponent,
					Namespace:                "namespace-lister",
					Service:                  "namespace-lister",
					Scheme:                   "https",
					PortName:                 "metrics",
					Port:                     9100,
					Path:                     "/metrics",
					TLSInsecureSkipVerify:    &insecureSkipVerify,
					MetricsCASecret:          "namespace-lister-tls",
					MetricsReaderClusterRole: "namespace-lister-metrics-reader",
					ScrapeTokenSecret:        kubernetes.ScrapeTokenSecretName,
					BodyMustMatchAny:         namespaceListerBodyMatchers,
				},
				{
					ID:                       "konflux-ui-proxy",
					Group:                    TargetGroupComponent,
					Namespace:                "konflux-ui",
					Service:                  "proxy",
					Scheme:                   "https",
					PortName:                 "metrics",
					Port:                     2112,
					Path:                     "/metrics",
					TLSInsecureSkipVerify:    &insecureSkipVerify,
					MetricsCASecret:          "serving-cert",
					MetricsReaderClusterRole: "konflux-ui-proxy-metrics-reader",
					ScrapeTokenSecret:        kubernetes.ScrapeTokenSecretName,
					// Require the HTTP duration family used by UI error-rate recording rules
					// (caddy_http_request_duration_seconds_count with code=...).
					BodyMustMatchAny: []string{"caddy_http_request_duration_seconds"},
				},
			},
		}
		defaultCatalogErr = catalog.validate()
		defaultCatalog = catalog
	})
	if defaultCatalogErr != nil {
		return nil, defaultCatalogErr
	}
	namespacePrefix := os.Getenv("KONFLUX_NAMESPACE_PREFIX")
	targets := make([]Target, len(defaultCatalog.Targets))
	copy(targets, defaultCatalog.Targets)
	for index := range targets {
		if targets[index].Group == TargetGroupComponent {
			targets[index].Namespace = namespacePrefix + targets[index].Namespace
		}
	}
	return &Catalog{Targets: targets}, nil
}

// NewCatalog validates and returns a catalog from explicit targets (for tests).
func NewCatalog(targets []Target) (*Catalog, error) {
	catalog := &Catalog{Targets: targets}
	if err := catalog.validate(); err != nil {
		return nil, err
	}
	return catalog, nil
}
