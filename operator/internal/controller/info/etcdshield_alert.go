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

package info

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	prometheusapi "github.com/prometheus/client_golang/api"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/transport"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	etcdShieldPrometheusURL     = "https://prometheus-k8s.openshift-monitoring.svc:9091"
	etcdShieldPrometheusRules   = "/api/v1/rules"
	etcdShieldPrometheusAlerts  = "/api/v1/alerts"
	etcdShieldAlertName         = "EtcdShieldDenyAdmission"
	etcdShieldDiscoveryInterval = time.Minute
	etcdShieldAlertInterval     = 15 * time.Second
	etcdShieldAlertTimeout      = 10 * time.Second
	etcdShieldServiceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount/"
)

// EtcdShieldAlertState is the last known state of the admission alert.
type EtcdShieldAlertState uint32

const (
	EtcdShieldAlertUnknown EtcdShieldAlertState = iota
	EtcdShieldAlertResolved
	EtcdShieldAlertFiring
)

// EtcdShieldAlertPoller polls the OpenShift Prometheus alert that controls PipelineRun admission.
type EtcdShieldAlertPoller struct {
	reader     client.Reader
	prometheus prometheusapi.Client
	events     chan event.TypedGenericEvent[client.Object]
	state      atomic.Uint32

	// The polling loop owns configuration discovery state.
	configured    bool
	ruleLoaded    bool
	nextDiscovery time.Time
}

// NewEtcdShieldAlertPoller creates a manager runnable using a direct API reader for discovery.
func NewEtcdShieldAlertPoller(reader client.Reader) *EtcdShieldAlertPoller {
	return &EtcdShieldAlertPoller{
		reader: reader,
		events: make(chan event.TypedGenericEvent[client.Object], 1),
	}
}

// State returns the last successful result, or unknown before the first successful poll.
func (p *EtcdShieldAlertPoller) State() EtcdShieldAlertState {
	return EtcdShieldAlertState(p.state.Load())
}

// Subscribe returns the event stream for the KonfluxInfo controller.
func (p *EtcdShieldAlertPoller) Subscribe() <-chan event.TypedGenericEvent[client.Object] {
	return p.events
}

// NeedLeaderElection runs the poller on the same manager replica as the controller.
func (p *EtcdShieldAlertPoller) NeedLeaderElection() bool {
	return true
}

// Start polls immediately and then on each tick until the manager stops.
func (p *EtcdShieldAlertPoller) Start(ctx context.Context) error {
	defer close(p.events)
	ticker := time.NewTicker(etcdShieldAlertInterval)
	defer ticker.Stop()

	for ctx.Err() == nil {
		p.poll(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}

func (p *EtcdShieldAlertPoller) poll(ctx context.Context) {
	now := time.Now()
	if !now.Before(p.nextDiscovery) {
		p.nextDiscovery = now.Add(etcdShieldDiscoveryInterval)
		p.discover(ctx)
	}
	if !p.configured || !p.ruleLoaded || ctx.Err() != nil {
		return
	}

	state, err := p.readAlertState(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		logf.FromContext(ctx).Error(err, "Unable to check etcd-shield alert")
		return
	}
	p.setState(state)
}

func (p *EtcdShieldAlertPoller) discover(ctx context.Context) {
	discoveryCtx, cancel := context.WithTimeout(ctx, etcdShieldAlertTimeout)
	configured, err := etcdShieldUsesAdmissionAlert(discoveryCtx, p.reader)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			logf.FromContext(ctx).Error(err, "Unable to detect etcd-shield configuration")
		}
		return
	}
	p.configured = configured
	if !configured {
		p.ruleLoaded = false
		p.setState(EtcdShieldAlertResolved)
		return
	}
	// Once discovered, let /alerts drive both transitions while the shield's
	// configuration continues to match.
	if p.ruleLoaded {
		return
	}

	loaded, err := p.readRulePresence(ctx)
	if err != nil {
		if ctx.Err() == nil {
			logf.FromContext(ctx).Error(err, "Unable to discover etcd-shield alert rule")
		}
		return
	}
	p.ruleLoaded = loaded
	if !loaded {
		p.setState(EtcdShieldAlertResolved)
	}
}

func (p *EtcdShieldAlertPoller) setState(state EtcdShieldAlertState) {
	if state == p.State() {
		return
	}
	p.state.Store(uint32(state))

	// A queued event already asks the controller to read the latest state.
	select {
	case p.events <- event.TypedGenericEvent[client.Object]{
		Object: &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Name: CRName}},
	}:
	default:
	}
}

func (p *EtcdShieldAlertPoller) readAlertState(ctx context.Context) (EtcdShieldAlertState, error) {
	body, err := p.queryPrometheus(ctx, etcdShieldPrometheusAlerts, nil)
	if err != nil {
		return EtcdShieldAlertUnknown, err
	}
	return decodeEtcdShieldAlertState(body)
}

func (p *EtcdShieldAlertPoller) readRulePresence(ctx context.Context) (bool, error) {
	query := url.Values{
		"type":        {"alert"},
		"rule_name[]": {etcdShieldAlertName},
	}
	body, err := p.queryPrometheus(ctx, etcdShieldPrometheusRules, query)
	if err != nil {
		return false, err
	}
	return decodeEtcdShieldRulePresence(body)
}

func (p *EtcdShieldAlertPoller) queryPrometheus(ctx context.Context, path string, query url.Values) ([]byte, error) {
	if p.prometheus == nil {
		prometheus, err := newEtcdShieldPrometheusClient(etcdShieldPrometheusURL, etcdShieldServiceAccountDir+"service-ca.crt", etcdShieldServiceAccountDir+"token")
		if err != nil {
			return nil, err
		}
		p.prometheus = prometheus
	}

	endpoint := p.prometheus.URL(path, nil)
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, errors.New("invalid Prometheus alert request")
	}
	response, body, err := p.prometheus.Do(ctx, request)
	if err != nil {
		// Transport errors may contain fragments of a malformed server response.
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("alert request to Prometheus timed out")
		}
		return nil, errors.New("alert request to Prometheus failed")
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("alert request to Prometheus returned HTTP %d", response.StatusCode)
	}
	return body, nil
}

func newEtcdShieldPrometheusClient(address, caFile, tokenFile string) (prometheusapi.Client, error) {
	roundTripper, err := transport.New(&transport.Config{
		TLS:             transport.TLSConfig{CAFile: caFile},
		BearerTokenFile: tokenFile,
		Proxy:           func(*http.Request) (*url.URL, error) { return nil, nil },
	})
	if err != nil {
		return nil, errors.New("unable to configure Prometheus client with the mounted service CA and token")
	}
	return prometheusapi.NewClient(prometheusapi.Config{
		Address: address,
		Client: &http.Client{
			Transport:     roundTripper,
			Timeout:       etcdShieldAlertTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	})
}

func decodeEtcdShieldRulePresence(body []byte) (bool, error) {
	var response struct {
		Status string `json:"status"`
		Data   struct {
			Groups []struct {
				Rules []struct {
					Name string `json:"name"`
					Type string `json:"type"`
				} `json:"rules"`
			} `json:"groups"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Status != "success" || response.Data.Groups == nil {
		return false, errors.New("invalid Prometheus rules response")
	}

	for _, group := range response.Data.Groups {
		if group.Rules == nil {
			return false, errors.New("missing rules in Prometheus rule group")
		}
		for _, rule := range group.Rules {
			if rule.Name == etcdShieldAlertName && rule.Type == "alerting" {
				return true, nil
			}
		}
	}
	return false, nil
}

func decodeEtcdShieldAlertState(body []byte) (EtcdShieldAlertState, error) {
	var response struct {
		Status string `json:"status"`
		Data   struct {
			Alerts []struct {
				Labels map[string]string `json:"labels"`
				State  string            `json:"state"`
			} `json:"alerts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Status != "success" || response.Data.Alerts == nil {
		return EtcdShieldAlertUnknown, errors.New("invalid Prometheus alert response")
	}

	// Use the active alert instances, as etcd-shield does for admission.
	for _, alert := range response.Data.Alerts {
		if alert.Labels["alertname"] == etcdShieldAlertName && alert.State == "firing" {
			return EtcdShieldAlertFiring, nil
		}
	}
	return EtcdShieldAlertResolved, nil
}
