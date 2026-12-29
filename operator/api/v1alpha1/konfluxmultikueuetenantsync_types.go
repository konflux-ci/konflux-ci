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

// KonfluxMultiKueueTenantSyncSpec defines the desired state of KonfluxMultiKueueTenantSync.
type KonfluxMultiKueueTenantSyncSpec struct {
	// SpokeKubeconfigSelector is a Kubernetes label selector for Secrets in the
	// tenant-sync namespace that hold spoke kubeconfigs. Each matched Secret must
	// carry the multikueue.konflux-ci.dev/spoke label whose value is the spoke
	// name (a DNS label of at most 57 characters) and a "kubeconfig" data key.
	// Secrets missing either requirement are skipped and reported; reconcile fails
	// only when zero usable Secrets remain.
	// When empty, the controller selects all Secrets in tenant-sync that have the
	// multikueue.konflux-ci.dev/spoke label. At most 64 Secrets may match the
	// selector (counted before usability filtering — Secrets missing the spoke
	// label value or kubeconfig key still count toward the cap).
	//
	// Trust boundary: Secrets in the tenant-sync namespace are spoke credentials.
	// Creating, updating, deleting, or relabeling them selects which spokes the
	// CronJob can reach. Only platform administrators may mutate those Secrets;
	// constrain this with cluster RBAC or admission policy where required.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	SpokeKubeconfigSelector string `json:"spokeKubeconfigSelector,omitempty"`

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
//
// Trust boundary: Secrets in the tenant-sync namespace are spoke credentials.
// Only platform administrators may create, update, delete, or relabel them
// (label discovery makes Secret write equivalent to spoke selection). Enforce
// that with cluster RBAC or admission policy in environments that need it.
//
// Credential revocation is not immediate for in-flight Jobs: updating or
// suspending the CronJob does not change Jobs already created from the prior
// template. Those Jobs keep their mounted spoke kubeconfigs until they finish
// or hit activeDeadlineSeconds (default 5 minutes). For faster revocation,
// delete active tenant-sync Jobs and/or rotate or remove the Secret data.
type KonfluxMultiKueueTenantSync struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec configures the tenant-sync CronJob. All fields are optional with
	// sensible defaults; an empty spec discovers spoke kubeconfig Secrets by
	// the multikueue.konflux-ci.dev/spoke label in the tenant-sync namespace.
	Spec   KonfluxMultiKueueTenantSyncSpec   `json:"spec,omitempty"`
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
