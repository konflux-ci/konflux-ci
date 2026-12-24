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

// LocalQueue is a minimal kueue.x-k8s.io LocalQueue used by tenant sync.
//
// This syncer only mirrors those two Spec fields (clusterQueue, stopPolicy) and
// ownership annotations; it does not try to carry Kueue's other Spec fields
// (for example fairSharing). Status is ignored. Full kueue types are
// intentionally not imported yet (Phase 1.5).
//
// Because omitted Spec fields are dropped on decode, reconcile must patch only
// owned fields (client.MergeFrom) — a full Update would clear server-side
// fields this type does not model.
//
// Hand-written DeepCopy; not a Konflux API type — exclude from controller-gen CRD/object gen.
// +kubebuilder:object:generate=false
type LocalQueue struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              LocalQueueSpec `json:"spec,omitempty"`
}

// LocalQueueSpec holds the only LocalQueue Spec fields this syncer mirrors or
// forces. Other Kueue Spec fields are intentionally not modeled.
//
// StopPolicy is a pointer to match Kueue v1beta2 LocalQueueSpec (and so a
// hub→unset transition can merge-patch null onto the spoke). A plain
// omitempty string cannot clear a previously set value.
type LocalQueueSpec struct {
	ClusterQueue string `json:"clusterQueue,omitempty"`
	// StopPolicy is mirrored from the hub (e.g. None, Hold). Nil means unset.
	StopPolicy *string `json:"stopPolicy,omitempty"`
}

// GroupVersion is the Kueue API group/version used by Kind bootstrap manifests.
var GroupVersion = schema.GroupVersion{Group: "kueue.x-k8s.io", Version: "v1beta2"}

// GetObjectKind implements runtime.Object.
func (in *LocalQueue) GetObjectKind() schema.ObjectKind { return &in.TypeMeta }

// DeepCopyInto copies the receiver into out.
func (in *LocalQueue) DeepCopyInto(out *LocalQueue) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	out.Spec = in.Spec
	if in.Spec.StopPolicy != nil {
		v := *in.Spec.StopPolicy
		out.Spec.StopPolicy = &v
	}
}

// DeepCopy returns a deep copy of LocalQueue.
func (in *LocalQueue) DeepCopy() *LocalQueue {
	if in == nil {
		return nil
	}
	out := new(LocalQueue)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject implements runtime.Object.
func (in *LocalQueue) DeepCopyObject() runtime.Object {
	return in.DeepCopy()
}

// LocalQueueList is a list of LocalQueue.
// +kubebuilder:object:generate=false
type LocalQueueList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []LocalQueue `json:"items"`
}

// GetObjectKind implements runtime.Object.
func (in *LocalQueueList) GetObjectKind() schema.ObjectKind { return &in.TypeMeta }

// DeepCopyInto copies the receiver into out.
func (in *LocalQueueList) DeepCopyInto(out *LocalQueueList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]LocalQueue, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy returns a deep copy of LocalQueueList.
func (in *LocalQueueList) DeepCopy() *LocalQueueList {
	if in == nil {
		return nil
	}
	out := new(LocalQueueList)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject implements runtime.Object.
func (in *LocalQueueList) DeepCopyObject() runtime.Object {
	return in.DeepCopy()
}
