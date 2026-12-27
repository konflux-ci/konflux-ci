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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// KonfluxIntegrationServiceConfigSpec defines user-configurable integration-service settings on the Konflux CR.
type KonfluxIntegrationServiceConfigSpec struct {
	// IntegrationControllerManager defines customizations for the controller-manager deployment.
	// +optional
	IntegrationControllerManager *ControllerManagerDeploymentSpec `json:"integrationControllerManager,omitempty"`

	// PipelineTimeout is the overall pipeline run timeout (e.g. "6h", "1h30m", "90m").
	// Maps to the PIPELINE_TIMEOUT env var on the controller-manager container.
	// Takes precedence over any PIPELINE_TIMEOUT entry in integrationControllerManager.manager.env.
	// When omitted, the upstream integration-service default applies.
	// +optional
	// +kubebuilder:validation:Pattern=`^([0-9]+h)?([0-9]+m)?([0-9]+s)?$`
	// +kubebuilder:validation:MinLength=2
	PipelineTimeout string `json:"pipelineTimeout,omitempty"`

	// TasksTimeout is the timeout for tasks within a pipeline run (e.g. "4h", "90m").
	// Maps to the TASKS_TIMEOUT env var on the controller-manager container.
	// Takes precedence over any TASKS_TIMEOUT entry in integrationControllerManager.manager.env.
	// When omitted, the upstream integration-service default applies.
	// +optional
	// +kubebuilder:validation:Pattern=`^([0-9]+h)?([0-9]+m)?([0-9]+s)?$`
	// +kubebuilder:validation:MinLength=2
	TasksTimeout string `json:"tasksTimeout,omitempty"`

	// FinallyTimeout is the timeout for finally tasks (e.g. "2h", "30m").
	// Maps to the FINALLY_TIMEOUT env var on the controller-manager container.
	// Takes precedence over any FINALLY_TIMEOUT entry in integrationControllerManager.manager.env.
	// When omitted, the upstream integration-service default applies.
	// +optional
	// +kubebuilder:validation:Pattern=`^([0-9]+h)?([0-9]+m)?([0-9]+s)?$`
	// +kubebuilder:validation:MinLength=2
	FinallyTimeout string `json:"finallyTimeout,omitempty"`

	// ConsoleName is the display name shown in PR status comments (e.g. "My Konflux").
	// Maps to the CONSOLE_NAME env var on the controller-manager container.
	// Takes precedence over any CONSOLE_NAME entry in integrationControllerManager.manager.env.
	// When omitted, the upstream integration-service default applies.
	// +optional
	ConsoleName string `json:"consoleName,omitempty"`

	// SnapshotGarbageCollector defines customizations for the snapshot GC CronJob container
	// (resources, env vars).
	// +optional
	SnapshotGarbageCollector *ContainerSpec `json:"snapshotGarbageCollector,omitempty"`

	// PRSnapshotsToKeep is the number of snapshots to retain per component for PR-triggered
	// pipeline runs. Maps to the PR_SNAPSHOTS_TO_KEEP env var on the GC container.
	// Takes precedence over any PR_SNAPSHOTS_TO_KEEP entry in snapshotGarbageCollector.env.
	// When omitted, the upstream integration-service default applies.
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	PRSnapshotsToKeep string `json:"prSnapshotsToKeep,omitempty"`

	// NonPRSnapshotsToKeep is the number of snapshots to retain per component for non-PR
	// pipeline runs. Maps to the NON_PR_SNAPSHOTS_TO_KEEP env var on the GC container.
	// Takes precedence over any NON_PR_SNAPSHOTS_TO_KEEP entry in snapshotGarbageCollector.env.
	// When omitted, the upstream integration-service default applies.
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	NonPRSnapshotsToKeep string `json:"nonPRSnapshotsToKeep,omitempty"`

	// MinSnapshotsToKeepPerComponent is the minimum number of snapshots to retain per component,
	// regardless of PR/non-PR classification. Injected as the MIN_SNAPSHOTS_TO_KEEP_PER_COMPONENT
	// env var on the GC container.
	// Takes precedence over any MIN_SNAPSHOTS_TO_KEEP_PER_COMPONENT entry in snapshotGarbageCollector.env.
	// When omitted, the upstream integration-service default applies.
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	MinSnapshotsToKeepPerComponent string `json:"minSnapshotsToKeepPerComponent,omitempty"`

	// TrustedCA retargets the baked-in extra-file CA mount to a ConfigMap in
	// the integration-service namespace. Additional CAs are added at
	// /etc/ssl/certs/ca-custom-bundle.crt; the image trust store is not
	// replaced.
	//
	// When omitted, the volume stays optional and points at ConfigMap
	// trusted-ca / key ca-bundle.crt (platform-injected on OpenShift).
	//
	// When set, the volume uses spec.name and spec.key with optional: false
	// so the pod will not start until the ConfigMap exists. The mount path
	// is unchanged. spec.name may be trusted-ca. On OpenShift the operator
	// does not create ConfigMap trusted-ca while this field is set; it
	// deletes a leftover operator-owned trusted-ca so the name can be reused.
	// Clearing the field restores the platform-injected ConfigMap.
	// +optional
	TrustedCA *TrustedCAConfigMap `json:"trustedCA,omitempty"`

	// CreateRunnerExtrasRole controls whether the operator creates the
	// konflux-integration-runner-extras ClusterRole. That role holds the
	// permissions on the eaas.konflux-ci.dev and ci.openshift.org API groups and is
	// aggregated into konflux-integration-runner through the
	// rbac.konflux-ci.dev/aggregate-to-integration-runner label.
	// Defaults to true if not specified, which keeps the current permissions.
	// When false, the operator does not create the role and removes it if it exists.
	// Environments that need those permissions must then provide their own ClusterRole
	// carrying the aggregation label.
	// +optional
	CreateRunnerExtrasRole *bool `json:"createRunnerExtrasRole,omitempty"`
}

// ShouldCreateRunnerExtrasRole returns true if the konflux-integration-runner-extras
// ClusterRole should be created. Defaults to true if not specified.
func (s *KonfluxIntegrationServiceConfigSpec) ShouldCreateRunnerExtrasRole() bool {
	if s.CreateRunnerExtrasRole == nil {
		return true
	}
	return *s.CreateRunnerExtrasRole
}

// KonfluxIntegrationServiceSpec defines the desired state of KonfluxIntegrationService.
type KonfluxIntegrationServiceSpec struct {
	KonfluxIntegrationServiceConfigSpec `json:",inline"`

	// ComponentMetrics controls Prometheus scrape resources for this component.
	// Set by the Konflux reconciler from spec.componentMetrics on the Konflux CR.
	// +optional
	ComponentMetrics *ComponentMetricsConfig `json:"componentMetrics,omitempty"`
}

// KonfluxIntegrationServiceStatus defines the observed state of KonfluxIntegrationService
type KonfluxIntegrationServiceStatus struct {
	// Conditions represent the latest available observations of the KonfluxIntegrationService state
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'konflux-integration-service'",message="KonfluxIntegrationService CR must be named 'konflux-integration-service'. Only one instance is allowed per cluster."

// KonfluxIntegrationService is the Schema for the konfluxintegrationservices API
type KonfluxIntegrationService struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:default:={}
	Spec   KonfluxIntegrationServiceSpec   `json:"spec"`
	Status KonfluxIntegrationServiceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KonfluxIntegrationServiceList contains a list of KonfluxIntegrationService
type KonfluxIntegrationServiceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KonfluxIntegrationService `json:"items"`
}

// GetConditions returns the conditions from the KonfluxIntegrationService status.
func (k *KonfluxIntegrationService) GetConditions() []metav1.Condition {
	return k.Status.Conditions
}

// SetConditions sets the conditions on the KonfluxIntegrationService status.
func (k *KonfluxIntegrationService) SetConditions(conditions []metav1.Condition) {
	k.Status.Conditions = conditions
}
