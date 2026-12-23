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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// SpokeKubeconfigSecretRef points at a hub Secret holding a spoke kubeconfig.
// The CronJob mounts each ref under /var/run/spoke-kubeconfigs/<spokeName>/kubeconfig.
// Secrets must already live in the tenant-sync namespace (pods cannot mount
// cross-namespace Secrets; this controller does not copy them).
// Duplicate / resolved-name checks run in the controller (CEL uniqueness is too costly).
type SpokeKubeconfigSecretRef struct {
	// Name of the Secret in the tenant-sync namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Key within the Secret. Defaults to "kubeconfig".
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key,omitempty"`

	// SpokeName is the mount subdirectory under /var/run/spoke-kubeconfigs and
	// the basis for the CronJob volume name (spoke-<spokeName>). Must be a DNS
	// label of at most 57 characters when set (63 minus the "spoke-" prefix).
	// Defaults to Name when empty; the resolved value must satisfy the same rules
	// (enforced by the controller when SpokeName is omitted).
	// +optional
	// +kubebuilder:validation:MaxLength=57
	// +kubebuilder:validation:Pattern=`^$|^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	SpokeName string `json:"spokeName,omitempty"`
}

// KonfluxMultiKueueTenantSyncSpec defines the desired state of KonfluxMultiKueueTenantSync.
type KonfluxMultiKueueTenantSyncSpec struct {
	// SpokeKubeconfigSecretRefs lists hub Secrets the CronJob mounts to reach spokes.
	// At least one spoke is required; an empty list would only deploy a CronJob that
	// fails every run. Leave multiKueueTenantSync disabled until spokes are ready.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	SpokeKubeconfigSecretRefs []SpokeKubeconfigSecretRef `json:"spokeKubeconfigSecretRefs"`

	// TenantSelector is a Kubernetes label selector for hub Namespaces to sync.
	// When empty, the CronJob uses the binary default (konflux-ci.dev/type=tenant).
	// Invalid selectors fail reconcile (and would fail each Job run).
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	TenantSelector string `json:"tenantSelector,omitempty"`

	// SpokeClusterQueue is the ClusterQueue name forced on managed spoke LocalQueues.
	// When empty, the CronJob uses the binary default (cluster-pipeline-queue).
	// +optional
	// +kubebuilder:validation:MaxLength=253
	SpokeClusterQueue string `json:"spokeClusterQueue,omitempty"`

	// Schedule is a Cron schedule for the sync Job. Defaults to "* * * * *" (every minute).
	// +optional
	Schedule string `json:"schedule,omitempty"`

	// CronJob customizes the tenant-sync CronJob (container resources/env and Job deadline).
	// +optional
	CronJob *MultiKueueTenantSyncCronJobSpec `json:"cronJob,omitempty"`
}

// MultiKueueTenantSyncCronJobSpec customizes the tenant-sync CronJob / Job template.
type MultiKueueTenantSyncCronJobSpec struct {
	// Resources specifies the resource requirements for the tenantsync container.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// Env specifies environment variables for the tenantsync container.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// ActiveDeadlineSeconds is the maximum seconds a sync Job may run before
	// Kubernetes terminates it (Job spec.activeDeadlineSeconds). Defaults to 300
	// (5 minutes) when unset. Raise for hubs with many tenants/spokes.
	// +optional
	// +kubebuilder:validation:Minimum=1
	ActiveDeadlineSeconds *int64 `json:"activeDeadlineSeconds,omitempty"`
}

// ToContainerSpec returns the container overlay portion for ApplyCronJobContainerSpec.
func (c *MultiKueueTenantSyncCronJobSpec) ToContainerSpec() *ContainerSpec {
	if c == nil {
		return nil
	}
	return &ContainerSpec{
		Resources: c.Resources,
		Env:       c.Env,
	}
}

// KonfluxMultiKueueTenantSyncStatus defines the observed state of KonfluxMultiKueueTenantSync.
type KonfluxMultiKueueTenantSyncStatus struct {
	// Conditions represent the latest available observations of the component state.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'konflux-multikueue-tenant-sync'",message="KonfluxMultiKueueTenantSync CR must be named 'konflux-multikueue-tenant-sync'. Only one instance is allowed per cluster."

// KonfluxMultiKueueTenantSync is the Schema for the konfluxmultikueuetenantsyncs API.
//
// EXPERIMENTAL: this component and its API are experimental. Fields, defaults,
// and behavior may change in non-backward-compatible ways without a stability
// guarantee. Prefer opting in only for MultiKueue Kind / early hub trials.
type KonfluxMultiKueueTenantSync struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec is required and must list at least one spoke kubeconfig Secret ref
	// (no empty default — that would conflict with MinItems=1).
	Spec   KonfluxMultiKueueTenantSyncSpec   `json:"spec"`
	Status KonfluxMultiKueueTenantSyncStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KonfluxMultiKueueTenantSyncList contains a list of KonfluxMultiKueueTenantSync.
type KonfluxMultiKueueTenantSyncList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KonfluxMultiKueueTenantSync `json:"items"`
}

// GetConditions returns the conditions from the status.
func (k *KonfluxMultiKueueTenantSync) GetConditions() []metav1.Condition {
	return k.Status.Conditions
}

// SetConditions sets the conditions on the status.
func (k *KonfluxMultiKueueTenantSync) SetConditions(conditions []metav1.Condition) {
	k.Status.Conditions = conditions
}
