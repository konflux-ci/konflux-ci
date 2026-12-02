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

// NamespaceListerDeploymentSpec defines customizations for the namespace-lister deployment.
type NamespaceListerDeploymentSpec struct {
	// Replicas is the number of replicas for the namespace-lister deployment.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	Replicas int32 `json:"replicas,omitempty"`
	// NamespaceLister defines customizations for the namespace-lister container.
	// +optional
	NamespaceLister *ContainerSpec `json:"namespaceLister,omitempty"`
}

// KonfluxNamespaceListerConfigSpec defines user-configurable namespace-lister settings on the Konflux CR.
type KonfluxNamespaceListerConfigSpec struct {
	// NamespaceLister defines customizations for the namespace-lister deployment.
	// +optional
	NamespaceLister *NamespaceListerDeploymentSpec `json:"namespaceLister,omitempty"`

	// CacheResyncPeriod controls how often the namespace-lister's access cache
	// fully re-evaluates RBAC permissions as a safety net.
	// Accepts a Go duration string (e.g. "5s", "10m", "1h").
	// When omitted, the namespace-lister relies solely on watch events
	// with no periodic resync.
	// +optional
	// +kubebuilder:validation:Pattern=`^([0-9]+(s|m|h))+$`
	CacheResyncPeriod string `json:"cacheResyncPeriod,omitempty"`

	// LogLevel sets the minimum log severity for the namespace-lister.
	// Accepted values: debug, info, warn, error.
	// When omitted, the namespace-lister defaults to error level.
	// +optional
	LogLevel LogLevel `json:"logLevel,omitempty"`
}

// KonfluxNamespaceListerSpec defines the desired state of KonfluxNamespaceLister.
type KonfluxNamespaceListerSpec struct {
	OperandNamespaceSpec `json:",inline"`

	KonfluxNamespaceListerConfigSpec `json:",inline"`

	// ComponentMetrics controls Prometheus scrape resources for this component.
	// Set by the Konflux reconciler from spec.componentMetrics on the Konflux CR.
	// +optional
	ComponentMetrics *ComponentMetricsConfig `json:"componentMetrics,omitempty"`
}

// KonfluxNamespaceListerStatus defines the observed state of KonfluxNamespaceLister.
type KonfluxNamespaceListerStatus struct {
	// Conditions represent the latest available observations of the KonfluxNamespaceLister state
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'konflux-namespace-lister'",message="KonfluxNamespaceLister CR must be named 'konflux-namespace-lister'. Only one instance is allowed per cluster."

// KonfluxNamespaceLister is the Schema for the konfluxnamespacelisters API.
type KonfluxNamespaceLister struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:default:={}
	Spec   KonfluxNamespaceListerSpec   `json:"spec"`
	Status KonfluxNamespaceListerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KonfluxNamespaceListerList contains a list of KonfluxNamespaceLister.
type KonfluxNamespaceListerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KonfluxNamespaceLister `json:"items"`
}

// GetConditions returns the conditions from the KonfluxNamespaceLister status.
func (k *KonfluxNamespaceLister) GetConditions() []metav1.Condition {
	return k.Status.Conditions
}

// SetConditions sets the conditions on the KonfluxNamespaceLister status.
func (k *KonfluxNamespaceLister) SetConditions(conditions []metav1.Condition) {
	k.Status.Conditions = conditions
}
