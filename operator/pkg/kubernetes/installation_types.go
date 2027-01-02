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

package kubernetes

import (
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
)

// ObjectAllowedForInstallationType reports whether an embedded object should be
// applied for the given Konflux installation type.
//
// Objects labeled with constant.InstallationTypesLabel are applied only when
// that label's value equals Spec.installationType (a single value; Kubernetes
// labels cannot encode a list). Absent or empty label means the object applies
// to every installation type.
func ObjectAllowedForInstallationType(obj client.Object, installType konfluxv1alpha1.InstallationType) bool {
	if obj == nil {
		return false
	}
	labels := obj.GetLabels()
	if labels == nil {
		return true
	}
	raw, ok := labels[constant.InstallationTypesLabel]
	if !ok {
		return true
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	return raw == string(installType)
}
