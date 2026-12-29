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

var (
	// SchemeBuilder registers Kueue types used by tenant sync with a scheme.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)
	// AddToScheme adds those types to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

// SchemeGroupVersion is the group version used to register Kueue objects.
var SchemeGroupVersion = GroupVersion

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(GroupVersion,
		&LocalQueue{},
		&LocalQueueList{},
		&ClusterQueue{},
		&ClusterQueueList{},
	)
	metav1.AddToGroupVersion(scheme, GroupVersion)

	// Current Image Controller API only as a typed object. Legacy
	// appstudio.redhat.com ImageRepositories are listed via unstructured so
	// the same Go type is not registered under two GroupVersions.
	scheme.AddKnownTypes(ImageRepositoryGroupVersion,
		&ImageRepository{},
		&ImageRepositoryList{},
	)
	metav1.AddToGroupVersion(scheme, ImageRepositoryGroupVersion)
	return nil
}

// Resource returns a GroupResource for the given resource name.
func Resource(resource string) schema.GroupResource {
	return GroupVersion.WithResource(resource).GroupResource()
}
