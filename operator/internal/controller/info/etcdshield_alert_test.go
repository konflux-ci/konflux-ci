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
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

const (
	absentRules              = `{"status":"success","data":{"groups":[]}}`
	matchingRules            = `{"status":"success","data":{"groups":[{"rules":[{"type":"alerting","name":"EtcdShieldDenyAdmission","state":"inactive","health":"ok"}]}]}}`
	unhealthyRules           = `{"status":"success","data":{"groups":[{"rules":[{"type":"alerting","name":"EtcdShieldDenyAdmission","state":"inactive","health":"err"}]}]}}`
	resolvedAlerts           = `{"status":"success","data":{"alerts":[]}}`
	firingAlerts             = `{"status":"success","data":{"alerts":[{"labels":{"alertname":"EtcdShieldDenyAdmission"},"state":"firing"}]}}`
	etcdShieldTestConfigName = "etcd-shield-config-78h7h92gff"
)

func TestEtcdShieldAlertResponse(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		state EtcdShieldAlertState
	}{
		{"matching firing alert", firingAlerts, EtcdShieldAlertFiring},
		{"no alerts", resolvedAlerts, EtcdShieldAlertResolved},
		{"matching pending alert", `{"status":"success","data":{"alerts":[{"labels":{"alertname":"EtcdShieldDenyAdmission"},"state":"pending"}]}}`, EtcdShieldAlertResolved},
		{"unrelated firing alert", `{"status":"success","data":{"alerts":[{"labels":{"alertname":"EtcdShieldDenyAdmissionSlow"},"state":"firing"}]}}`, EtcdShieldAlertResolved},
		{"malformed JSON", `{"status":"success"`, EtcdShieldAlertUnknown},
		{"missing status", `{"data":{"alerts":[]}}`, EtcdShieldAlertUnknown},
		{"error response", `{"status":"error","data":{"alerts":[]}}`, EtcdShieldAlertUnknown},
		{"missing alerts", `{"status":"success","data":{}}`, EtcdShieldAlertUnknown},
		{"null alerts", `{"status":"success","data":{"alerts":null}}`, EtcdShieldAlertUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			state, err := decodeEtcdShieldAlertState([]byte(tc.body))
			g.Expect(state).To(gomega.Equal(tc.state))
			if tc.state == EtcdShieldAlertUnknown {
				g.Expect(err).To(gomega.HaveOccurred())
			} else {
				g.Expect(err).NotTo(gomega.HaveOccurred())
			}
		})
	}
}

func TestEtcdShieldRuleResponse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		present bool
		wantErr bool
	}{
		{name: "matching rule", body: matchingRules, present: true},
		{name: "unhealthy matching rule", body: unhealthyRules, present: true},
		{name: "no rule groups", body: absentRules},
		{name: "unrelated alerting rule", body: `{"status":"success","data":{"groups":[{"rules":[{"type":"alerting","name":"OtherAlert"}]}]}}`},
		{name: "matching recording rule", body: `{"status":"success","data":{"groups":[{"rules":[{"type":"recording","name":"EtcdShieldDenyAdmission"}]}]}}`},
		{name: "malformed JSON", body: `{"status":"success"`, wantErr: true},
		{name: "error response", body: `{"status":"error","data":{"groups":[]}}`, wantErr: true},
		{name: "missing groups", body: `{"status":"success","data":{}}`, wantErr: true},
		{name: "missing rules", body: `{"status":"success","data":{"groups":[{}]}}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			present, err := decodeEtcdShieldRulePresence([]byte(tc.body))
			g.Expect(present).To(gomega.Equal(tc.present))
			if tc.wantErr {
				g.Expect(err).To(gomega.HaveOccurred())
			} else {
				g.Expect(err).NotTo(gomega.HaveOccurred())
			}
		})
	}
}

func TestEtcdShieldAlertRequest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		trustedCA bool
		wantError string
	}{
		{"authenticated TLS GET", http.StatusOK, true, ""},
		{"unauthorized", http.StatusUnauthorized, true, "alert request to Prometheus returned HTTP 401"},
		{"forbidden", http.StatusForbidden, true, "alert request to Prometheus returned HTTP 403"},
		{"redirect", http.StatusTemporaryRedirect, true, "alert request to Prometheus returned HTTP 307"},
		{"untrusted TLS certificate", http.StatusOK, false, "alert request to Prometheus failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != etcdShieldPrometheusAlerts || r.URL.RawQuery != "" {
					t.Errorf("unexpected monitoring request %s %s", r.Method, r.URL)
				}
				if r.Header.Get("Authorization") != "Bearer test-service-account" {
					t.Error("missing service-account authentication")
				}
				if tc.status == http.StatusTemporaryRedirect && r.URL.Path == etcdShieldPrometheusAlerts {
					http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
					return
				}
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_, _ = io.WriteString(w, firingAlerts)
				} else {
					_, _ = io.WriteString(w, "server error details")
				}
			}))
			t.Cleanup(server.Close)
			files := t.TempDir()
			tokenFile := filepath.Join(files, "token")
			g.Expect(os.WriteFile(tokenFile, []byte("test-service-account\n"), 0600)).To(gomega.Succeed())
			var caFile string
			if tc.trustedCA {
				caFile = filepath.Join(files, "service-ca.crt")
				cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
				g.Expect(os.WriteFile(caFile, cert, 0600)).To(gomega.Succeed())
			}

			poller := NewEtcdShieldAlertPoller(nil)
			var err error
			poller.prometheus, err = newEtcdShieldPrometheusClient(server.URL, caFile, tokenFile)
			g.Expect(err).NotTo(gomega.HaveOccurred())
			state, err := poller.readAlertState(t.Context())
			if tc.wantError != "" {
				g.Expect(err).To(gomega.MatchError(tc.wantError))
				g.Expect(state).To(gomega.Equal(EtcdShieldAlertUnknown))
			} else {
				g.Expect(err).NotTo(gomega.HaveOccurred())
				g.Expect(state).To(gomega.Equal(EtcdShieldAlertFiring))
			}
		})
	}
}

type fakeEtcdShieldPrometheus func(context.Context, *http.Request) (*http.Response, []byte, error)

func (fakeEtcdShieldPrometheus) URL(path string, _ map[string]string) *url.URL {
	return &url.URL{Scheme: "https", Host: "prometheus", Path: path}
}

func (f fakeEtcdShieldPrometheus) Do(ctx context.Context, request *http.Request) (*http.Response, []byte, error) {
	return f(ctx, request)
}

type etcdShieldTestResponses struct {
	rules      string
	alerts     string
	ruleErr    error
	alertErr   error
	ruleCalls  int
	alertCalls int
}

func (r *etcdShieldTestResponses) respond(_ context.Context, request *http.Request) (*http.Response, []byte, error) {
	switch request.URL.Path {
	case etcdShieldPrometheusRules:
		expectedQuery := url.Values{"type": {"alert"}, "rule_name[]": {etcdShieldAlertName}}
		if request.Method == http.MethodGet && request.URL.RawQuery == expectedQuery.Encode() {
			r.ruleCalls++
			return &http.Response{StatusCode: http.StatusOK}, []byte(r.rules), r.ruleErr
		}
	case etcdShieldPrometheusAlerts:
		if request.Method == http.MethodGet && request.URL.RawQuery == "" {
			r.alertCalls++
			return &http.Response{StatusCode: http.StatusOK}, []byte(r.alerts), r.alertErr
		}
	}
	return nil, nil, fmt.Errorf("unexpected Prometheus request %s %s", request.Method, request.URL)
}

func etcdShieldDiscoveryFixtures() (*appsv1.Deployment, *corev1.ConfigMap) {
	config := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: etcdShieldName, Name: etcdShieldTestConfigName},
		Data: map[string]string{
			etcdShieldConfigKey: "prometheus:\n  alertName: " + etcdShieldAlertName + "\n  address: " + etcdShieldPrometheusURL,
		},
	}
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: etcdShieldName, Name: etcdShieldName},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:         etcdShieldName,
				VolumeMounts: []corev1.VolumeMount{{Name: etcdShieldConfigVolume, MountPath: etcdShieldConfigMount + "/", ReadOnly: true}},
			}},
			Volumes: []corev1.Volume{{
				Name: etcdShieldConfigVolume,
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: config.Name}},
				},
			}},
		}}},
	}
	return deployment, config
}

func TestEtcdShieldAlertPollerTransitions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := gomega.NewWithT(t)
		responses := etcdShieldTestResponses{rules: matchingRules, alerts: resolvedAlerts}
		deployment, config := etcdShieldDiscoveryFixtures()
		poller := NewEtcdShieldAlertPoller(fake.NewClientBuilder().WithObjects(deployment, config).Build())
		poller.prometheus = fakeEtcdShieldPrometheus(responses.respond)
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertUnknown))
		g.Expect(poller.NeedLeaderElection()).To(gomega.BeTrue())
		events := poller.Subscribe()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- poller.Start(ctx) }()

		tick := func() {
			time.Sleep(etcdShieldAlertInterval)
			synctest.Wait()
		}
		synctest.Wait()
		var notification event.TypedGenericEvent[client.Object]
		g.Expect(events).To(gomega.Receive(&notification))
		g.Expect(notification.Object.GetName()).To(gomega.Equal(CRName))
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertResolved))

		tick()
		g.Expect(events).NotTo(gomega.Receive())

		responses.alerts = firingAlerts
		tick()
		g.Expect(events).To(gomega.Receive())
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))

		responses.alertErr = context.DeadlineExceeded
		responses.alerts = resolvedAlerts
		tick()
		g.Expect(events).NotTo(gomega.Receive())
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))

		responses.alertErr = nil
		tick()
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertResolved))
		responses.alerts = firingAlerts
		tick()
		g.Expect(events).To(gomega.Receive())
		g.Expect(events).NotTo(gomega.Receive())
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))

		cancel()
		synctest.Wait()
		g.Expect(events).To(gomega.BeClosed())
		var startError error
		g.Expect(done).To(gomega.Receive(&startError))
		g.Expect(startError).NotTo(gomega.HaveOccurred())
	})
}

func TestEtcdShieldAlertPollerCancelsRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := gomega.NewWithT(t)
		deployment, config := etcdShieldDiscoveryFixtures()
		poller := NewEtcdShieldAlertPoller(fake.NewClientBuilder().WithObjects(deployment, config).Build())
		started := make(chan struct{})
		responses := etcdShieldTestResponses{rules: matchingRules}
		poller.prometheus = fakeEtcdShieldPrometheus(func(ctx context.Context, request *http.Request) (*http.Response, []byte, error) {
			if request.URL.Path != etcdShieldPrometheusAlerts {
				return responses.respond(ctx, request)
			}
			close(started)
			<-ctx.Done()
			return nil, nil, ctx.Err()
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- poller.Start(ctx) }()

		synctest.Wait()
		g.Expect(started).To(gomega.BeClosed())
		cancel()
		synctest.Wait()
		g.Expect(poller.Subscribe()).To(gomega.BeClosed())
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertUnknown))
		var startError error
		g.Expect(done).To(gomega.Receive(&startError))
		g.Expect(startError).NotTo(gomega.HaveOccurred())
	})
}

func TestEtcdShieldAlertPollerDetectsInstallationChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := gomega.NewWithT(t)
		kubeClient := fake.NewClientBuilder().Build()
		poller := NewEtcdShieldAlertPoller(kubeClient)
		responses := etcdShieldTestResponses{rules: matchingRules, alerts: firingAlerts}
		poller.prometheus = fakeEtcdShieldPrometheus(responses.respond)
		events := poller.Subscribe()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = poller.Start(ctx) }()
		synctest.Wait()
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertResolved))
		g.Expect(responses.ruleCalls).To(gomega.BeZero())
		g.Expect(responses.alertCalls).To(gomega.BeZero())
		g.Expect(events).To(gomega.Receive())

		deployment, config := etcdShieldDiscoveryFixtures()
		g.Expect(kubeClient.Create(ctx, config)).To(gomega.Succeed())
		g.Expect(kubeClient.Create(ctx, deployment)).To(gomega.Succeed())
		time.Sleep(etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(responses.ruleCalls).To(gomega.BeZero())
		g.Expect(responses.alertCalls).To(gomega.BeZero())
		g.Expect(events).NotTo(gomega.Receive())

		time.Sleep(etcdShieldDiscoveryInterval - etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(responses.ruleCalls).To(gomega.Equal(1))
		g.Expect(responses.alertCalls).To(gomega.Equal(1))
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))
		g.Expect(events).To(gomega.Receive())

		g.Expect(kubeClient.Delete(ctx, deployment)).To(gomega.Succeed())
		time.Sleep(etcdShieldDiscoveryInterval)
		synctest.Wait()
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertResolved))
		g.Expect(events).To(gomega.Receive())
		requestsAtRemoval := responses.alertCalls
		time.Sleep(etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(responses.ruleCalls).To(gomega.Equal(1))
		g.Expect(responses.alertCalls).To(gomega.Equal(requestsAtRemoval))
	})
}

func TestEtcdShieldAlertPollerWaitsForRuleThenFollowsAlertState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := gomega.NewWithT(t)
		deployment, config := etcdShieldDiscoveryFixtures()
		poller := NewEtcdShieldAlertPoller(fake.NewClientBuilder().WithObjects(deployment, config).Build())
		responses := etcdShieldTestResponses{
			rules: absentRules, alerts: firingAlerts, ruleErr: context.DeadlineExceeded,
		}
		poller.prometheus = fakeEtcdShieldPrometheus(responses.respond)
		events := poller.Subscribe()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = poller.Start(ctx) }()
		synctest.Wait()
		g.Expect(responses.ruleCalls).To(gomega.Equal(1))
		g.Expect(responses.alertCalls).To(gomega.BeZero())
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertUnknown))
		g.Expect(events).NotTo(gomega.Receive())

		responses.ruleErr = nil
		time.Sleep(etcdShieldDiscoveryInterval)
		synctest.Wait()
		g.Expect(responses.ruleCalls).To(gomega.Equal(2))
		g.Expect(responses.alertCalls).To(gomega.BeZero())
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertResolved))
		g.Expect(events).To(gomega.Receive())

		// An unhealthy but present rule still makes the shield's alert authoritative.
		responses.rules = unhealthyRules
		time.Sleep(etcdShieldDiscoveryInterval)
		synctest.Wait()
		g.Expect(responses.ruleCalls).To(gomega.Equal(3))
		g.Expect(responses.alertCalls).To(gomega.Equal(1))
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))
		g.Expect(events).To(gomega.Receive())

		responses.alerts = resolvedAlerts
		time.Sleep(etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(responses.ruleCalls).To(gomega.Equal(3))
		g.Expect(responses.alertCalls).To(gomega.Equal(2))
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertResolved))
		g.Expect(events).To(gomega.Receive())

		responses.alerts = firingAlerts
		time.Sleep(etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))
		g.Expect(events).To(gomega.Receive())

		responses.rules = absentRules
		time.Sleep(etcdShieldDiscoveryInterval - 2*etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(responses.ruleCalls).To(gomega.Equal(3))
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))
		g.Expect(events).NotTo(gomega.Receive())

		responses.alerts = resolvedAlerts
		time.Sleep(etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertResolved))
		g.Expect(events).To(gomega.Receive())
	})
}

func TestEtcdShieldAlertPollerTracksTransitionsDuringDiscoveryFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := gomega.NewWithT(t)
		deployment, config := etcdShieldDiscoveryFixtures()
		var configErr error
		kubeClient := fake.NewClientBuilder().WithObjects(deployment, config).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if configErr != nil {
					return configErr
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
		poller := NewEtcdShieldAlertPoller(kubeClient)
		responses := etcdShieldTestResponses{rules: matchingRules, alerts: firingAlerts}
		poller.prometheus = fakeEtcdShieldPrometheus(responses.respond)
		events := poller.Subscribe()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = poller.Start(ctx) }()
		synctest.Wait()
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))
		g.Expect(events).To(gomega.Receive())

		time.Sleep(etcdShieldDiscoveryInterval - etcdShieldAlertInterval)
		synctest.Wait()
		configErr = errors.New("temporary Kubernetes API failure")
		alertCalls := responses.alertCalls
		responses.alerts = resolvedAlerts
		time.Sleep(etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(responses.alertCalls).To(gomega.Equal(alertCalls + 1))
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertResolved))
		g.Expect(events).To(gomega.Receive())

		responses.alerts = firingAlerts
		time.Sleep(etcdShieldAlertInterval)
		synctest.Wait()
		g.Expect(responses.alertCalls).To(gomega.Equal(alertCalls + 2))
		g.Expect(poller.State()).To(gomega.Equal(EtcdShieldAlertFiring))
		g.Expect(events).To(gomega.Receive())
	})
}
