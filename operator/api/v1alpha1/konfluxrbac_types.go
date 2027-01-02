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

// KonfluxRBACSpec defines the desired state of KonfluxRBAC.
type KonfluxRBACSpec struct {
	// InstallationType selects which installation-type-scoped RBAC objects to apply.
	// Copied from the parent Konflux Spec by the Konflux controller.
	// Defaults to "standard" if not specified.
	// +optional
	// +kubebuilder:default=standard
	InstallationType InstallationType `json:"installationType,omitempty"`
}

// GetInstallationType returns the effective installation type.
// Defaults to InstallationTypeStandard when not specified.
func (s *KonfluxRBACSpec) GetInstallationType() InstallationType {
	if s.InstallationType == "" {
		return InstallationTypeStandard
	}
	return s.InstallationType
}

// KonfluxRBACStatus defines the observed state of KonfluxRBAC.
type KonfluxRBACStatus struct {
	// Conditions represent the latest available observations of the KonfluxRBAC state
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'konflux-rbac'",message="KonfluxRBAC CR must be named 'konflux-rbac'. Only one instance is allowed per cluster."

// KonfluxRBAC is the Schema for the konfluxrbacs API.
type KonfluxRBAC struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:default:={}
	Spec   KonfluxRBACSpec   `json:"spec"`
	Status KonfluxRBACStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KonfluxRBACList contains a list of KonfluxRBAC.
type KonfluxRBACList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KonfluxRBAC `json:"items"`
}

// GetConditions returns the conditions from the KonfluxRBAC status.
func (k *KonfluxRBAC) GetConditions() []metav1.Condition {
	return k.Status.Conditions
}

// SetConditions sets the conditions on the KonfluxRBAC status.
func (k *KonfluxRBAC) SetConditions(conditions []metav1.Condition) {
	k.Status.Conditions = conditions
}
