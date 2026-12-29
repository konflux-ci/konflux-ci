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

package tenantsync

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ImageRepository is a minimal Image Controller CR used only to read
// status.credentials.push-secret for registry Secret selection (#10842).
// Spec and other status fields are ignored.
//
// Hand-written DeepCopy; not a Konflux API type — exclude from controller-gen.
// +kubebuilder:object:generate=false
type ImageRepository struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            ImageRepositoryStatus `json:"status,omitempty"`
}

// ImageRepositoryStatus holds the credential status fields tenant-sync reads.
type ImageRepositoryStatus struct {
	Credentials ImageRepositoryCredentials `json:"credentials,omitempty"`
}

// ImageRepositoryCredentials mirrors Image Controller credential status names.
type ImageRepositoryCredentials struct {
	// PushSecretName is status.credentials.push-secret.
	PushSecretName string `json:"push-secret,omitempty"`
}

// ImageRepositoryList is a list of ImageRepository.
// +kubebuilder:object:generate=false
type ImageRepositoryList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ImageRepository `json:"items"`
}

// ImageRepositoryGroupVersion is the current Image Controller API group.
var ImageRepositoryGroupVersion = schema.GroupVersion{Group: "konflux-ci.dev", Version: "v1alpha1"}

// ImageRepositoryLegacyGroupVersion is the pre-migration Image Controller API group.
var ImageRepositoryLegacyGroupVersion = schema.GroupVersion{Group: "appstudio.redhat.com", Version: "v1alpha1"}

// GetObjectKind implements runtime.Object.
func (in *ImageRepository) GetObjectKind() schema.ObjectKind { return &in.TypeMeta }

// DeepCopyInto copies the receiver into out.
func (in *ImageRepository) DeepCopyInto(out *ImageRepository) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	out.Status = in.Status
}

// DeepCopy returns a deep copy of ImageRepository.
func (in *ImageRepository) DeepCopy() *ImageRepository {
	if in == nil {
		return nil
	}
	out := new(ImageRepository)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject implements runtime.Object.
func (in *ImageRepository) DeepCopyObject() runtime.Object {
	return in.DeepCopy()
}

// GetObjectKind implements runtime.Object.
func (in *ImageRepositoryList) GetObjectKind() schema.ObjectKind { return &in.TypeMeta }

// DeepCopyInto copies the receiver into out.
func (in *ImageRepositoryList) DeepCopyInto(out *ImageRepositoryList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		out.Items = make([]ImageRepository, len(in.Items))
		for i := range in.Items {
			in.Items[i].DeepCopyInto(&out.Items[i])
		}
	}
}

// DeepCopy returns a deep copy of ImageRepositoryList.
func (in *ImageRepositoryList) DeepCopy() *ImageRepositoryList {
	if in == nil {
		return nil
	}
	out := new(ImageRepositoryList)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject implements runtime.Object.
func (in *ImageRepositoryList) DeepCopyObject() runtime.Object {
	return in.DeepCopy()
}
