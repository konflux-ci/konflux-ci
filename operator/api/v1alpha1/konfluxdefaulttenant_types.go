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

// DefaultTenantLocalQueueSpec opts into creating a Kueue LocalQueue in the
// default-tenant namespace. Omitted or enabled=false creates nothing
// and only orphan-cleans queues this controller already owns. If a same-named
// LocalQueue already exists and is not controlled by KonfluxDefaultTenant,
// enablement leaves it alone (no adoption) so opt-out cannot delete an
// administrator-managed queue.
type DefaultTenantLocalQueueSpec struct {
	// Enabled controls whether the LocalQueue is created/reconciled.
	// Defaults to false when omitted. Enabling does not adopt a pre-existing
	// unmanaged LocalQueue of the same name.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// ClusterQueue is the hub ClusterQueue name referenced by the LocalQueue.
	// Defaults to cluster-pipeline-queue when empty.
	// Kueue treats LocalQueue.spec.clusterQueue as immutable; when this value
	// changes for an owned queue, the controller delete+recreates the LocalQueue
	// (and refuses replace if the target ClusterQueue does not exist).
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	ClusterQueue string `json:"clusterQueue,omitempty"`

	// Name is the LocalQueue object name. Defaults to pipelines-queue
	// (tekton-kueue default) when empty.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name,omitempty"`
}

// IsEnabled reports whether LocalQueue provisioning is opted in.
func (s *DefaultTenantLocalQueueSpec) IsEnabled() bool {
	return s != nil && s.Enabled != nil && *s.Enabled
}

// KonfluxDefaultTenantSpec defines the desired state of KonfluxDefaultTenant.
type KonfluxDefaultTenantSpec struct {
	// LocalQueue opts into provisioning a Kueue LocalQueue in default-tenant.
	// Requires the Kueue LocalQueue API on the cluster. When opted in and the
	// API is absent, the controller sets LocalQueueProvisioned=False and
	// Ready=False (reason LocalQueueAPIMissing) and requeues; reconcile does
	// not return a hard apply error.
	// +optional
	LocalQueue *DefaultTenantLocalQueueSpec `json:"localQueue,omitempty"`
}

// KonfluxDefaultTenantStatus defines the observed state of KonfluxDefaultTenant.
type KonfluxDefaultTenantStatus struct {
	// Conditions represent the latest available observations of the KonfluxDefaultTenant state
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'konflux-default-tenant'",message="KonfluxDefaultTenant CR must be named 'konflux-default-tenant'. Only one instance is allowed per cluster."

// KonfluxDefaultTenant is the Schema for the konfluxdefaulttenants API.
type KonfluxDefaultTenant struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:default:={}
	Spec   KonfluxDefaultTenantSpec   `json:"spec"`
	Status KonfluxDefaultTenantStatus `json:"status,omitempty"`
}

// GetConditions returns the conditions from the KonfluxDefaultTenant status.
func (k *KonfluxDefaultTenant) GetConditions() []metav1.Condition {
	return k.Status.Conditions
}

// SetConditions sets the conditions on the KonfluxDefaultTenant status.
func (k *KonfluxDefaultTenant) SetConditions(conditions []metav1.Condition) {
	k.Status.Conditions = conditions
}

// +kubebuilder:object:root=true

// KonfluxDefaultTenantList contains a list of KonfluxDefaultTenant
type KonfluxDefaultTenantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KonfluxDefaultTenant `json:"items"`
}
