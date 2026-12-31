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

package v1alpha1

import (
	"net/url"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// DefaultSegmentAPIURL is the default Segment HTTP API base URL (without /batch).
	// The operator appends "/batch" to produce the full SEGMENT_BATCH_API value.
	DefaultSegmentAPIURL = "https://api.segment.io/v1"

	// DefaultTektonLimit is the number of PipelineRun records fetched per CronJob run.
	// Sized to cover ~4.7h at average production throughput (~214 PipelineRuns/hour).
	DefaultTektonLimit = 1000
)

// KonfluxSegmentBridgeSpec defines the desired state of KonfluxSegmentBridge.
type KonfluxSegmentBridgeSpec struct {
	// SegmentKey is the write key used to authenticate with the Segment API.
	// When not specified, no telemetry data is sent unless SegmentKeySecretRef
	// is set. Provide your own Segment write key to enable telemetry.
	// SegmentKey takes precedence over SegmentKeySecretRef when both are set,
	// which is intended for local/self-deployed Konflux instances where an
	// inline override is convenient. SegmentKeySecretRef is intended for
	// Vault-backed (or otherwise externally-managed) staging/production
	// environments where the key should not be stored in the CR itself.
	// +optional
	SegmentKey string `json:"segmentKey,omitempty"`

	// SegmentKeySecretRef references a Secret key holding the Segment write
	// key. Used when the write key is managed externally (e.g. Vault-backed
	// secret injection) instead of being set inline via SegmentKey. Ignored
	// when SegmentKey is set. The referenced Secret must exist in the
	// segment-bridge namespace.
	// +optional
	SegmentKeySecretRef *corev1.SecretKeySelector `json:"segmentKeySecretRef,omitempty"`

	// SegmentAPIURL is the base URL of the Segment API endpoint, without "/batch".
	// The operator appends "/batch" to produce the SEGMENT_BATCH_API env var.
	// Example: "https://console.redhat.com/connections/api/v1"
	// When not specified, defaults to "https://api.segment.io/v1".
	// Only plain HTTPS base URLs are supported (no query strings or fragments).
	// +optional
	// +kubebuilder:validation:Pattern=`^https://[^?#]+$`
	SegmentAPIURL string `json:"segmentAPIURL,omitempty"`

	// TektonLimit sets the maximum number of PipelineRun records fetched per CronJob run.
	// Defaults to 1000 (covers ~4.7h at avg production throughput of ~214 PipelineRuns/hour).
	// +optional
	// +kubebuilder:validation:Minimum=1
	TektonLimit *int `json:"tektonLimit,omitempty"`

	// CronJob defines customizations (resources, env vars) for the segment-bridge CronJob
	// container. Env vars are applied as overrides on top of the container's existing env,
	// and do not replace the envFrom Secret reference that supplies SEGMENT_WRITE_KEY,
	// SEGMENT_BATCH_API, TEKTON_RESULTS_API_ADDR, and TEKTON_LIMIT. When not set, the upstream defaults apply.
	// +optional
	CronJob *ContainerSpec `json:"cronJob,omitempty"`

	// Sumo configures the optional Sumo Logic telemetry collection CronJob.
	// Omit this field or set enabled to false to remove the Sumo CronJob.
	// +optional
	Sumo *SegmentBridgeSumoSpec `json:"sumo,omitempty"`
}

// SegmentBridgeSumoSpec configures Sumo Logic telemetry collection.
type SegmentBridgeSumoSpec struct {
	// Enabled deploys the Sumo CronJob. Defaults to false.
	// +optional
	Enabled bool `json:"enabled,omitempty"`

	// Suspend pauses scheduled runs while retaining the Sumo CronJob.
	// Defaults to false. Only takes effect when enabled is true.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
}

// GetSegmentKey returns the configured Segment write key, or empty string if unset.
func (s *KonfluxSegmentBridgeSpec) GetSegmentKey() string {
	if s == nil {
		return ""
	}
	return s.SegmentKey
}

// GetSegmentKeySecretRef returns the configured SegmentKeySecretRef, or nil if unset.
func (s *KonfluxSegmentBridgeSpec) GetSegmentKeySecretRef() *corev1.SecretKeySelector {
	if s == nil {
		return nil
	}
	return s.SegmentKeySecretRef
}

// GetSegmentAPIURL returns the configured Segment API base URL (without "/batch"),
// falling back to DefaultSegmentAPIURL when unset. Trailing slashes and an
// accidental "/batch" suffix are stripped so callers can safely append "/batch".
func (s *KonfluxSegmentBridgeSpec) GetSegmentAPIURL() string {
	baseURL := DefaultSegmentAPIURL
	if s != nil && s.SegmentAPIURL != "" {
		baseURL = s.SegmentAPIURL
	}
	return sanitizeSegmentHost(baseURL)
}

// GetTektonLimit returns the configured tektonLimit value, or DefaultTektonLimit if unset.
func (s *KonfluxSegmentBridgeSpec) GetTektonLimit() int {
	if s != nil && s.TektonLimit != nil {
		return *s.TektonLimit
	}
	return DefaultTektonLimit
}

// sanitizeSegmentHost parses the URL and strips trailing slashes and an
// accidental "/batch" suffix from the path so that callers can safely join
// "/batch" to the result. Parsing via net/url ensures only the path component
// is modified, leaving scheme, host, and other parts intact.
func sanitizeSegmentHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.Path = strings.TrimSuffix(u.Path, "/batch")
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String()
}

// KonfluxSegmentBridgeStatus defines the observed state of KonfluxSegmentBridge.
type KonfluxSegmentBridgeStatus struct {
	// Conditions represent the latest available observations of the KonfluxSegmentBridge state
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'konflux-segment-bridge'",message="KonfluxSegmentBridge CR must be named 'konflux-segment-bridge'. Only one instance is allowed per cluster."

// KonfluxSegmentBridge is the Schema for the konfluxsegmentbridges API.
type KonfluxSegmentBridge struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:default:={}
	Spec   KonfluxSegmentBridgeSpec   `json:"spec"`
	Status KonfluxSegmentBridgeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KonfluxSegmentBridgeList contains a list of KonfluxSegmentBridge.
type KonfluxSegmentBridgeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KonfluxSegmentBridge `json:"items"`
}

// GetConditions returns the conditions from the KonfluxSegmentBridge status.
func (k *KonfluxSegmentBridge) GetConditions() []metav1.Condition {
	return k.Status.Conditions
}

// SetConditions sets the conditions on the KonfluxSegmentBridge status.
func (k *KonfluxSegmentBridge) SetConditions(conditions []metav1.Condition) {
	k.Status.Conditions = conditions
}
