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
	"testing"

	. "github.com/onsi/gomega"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
)

func TestObjectAllowedForInstallationType(t *testing.T) {
	g := NewWithT(t)

	g.Expect(ObjectAllowedForInstallationType(nil, konfluxv1alpha1.InstallationTypeStandard)).To(BeFalse())

	unlabeled := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "always"}}
	g.Expect(ObjectAllowedForInstallationType(unlabeled, konfluxv1alpha1.InstallationTypeStandard)).To(BeTrue())
	g.Expect(ObjectAllowedForInstallationType(unlabeled, konfluxv1alpha1.InstallationTypeSpoke)).To(BeTrue())

	emptyLabel := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{
		Name:   "empty",
		Labels: map[string]string{constant.InstallationTypesLabel: "  "},
	}}
	g.Expect(ObjectAllowedForInstallationType(emptyLabel, konfluxv1alpha1.InstallationTypeStandard)).To(BeTrue())

	spokeOnly := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{
		Name:   "spoke-only",
		Labels: map[string]string{constant.InstallationTypesLabel: "spoke"},
	}}
	g.Expect(ObjectAllowedForInstallationType(spokeOnly, konfluxv1alpha1.InstallationTypeSpoke)).To(BeTrue())
	g.Expect(ObjectAllowedForInstallationType(spokeOnly, konfluxv1alpha1.InstallationTypeStandard)).To(BeFalse())

	trimmed := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{
		Name:   "trimmed",
		Labels: map[string]string{constant.InstallationTypesLabel: " spoke "},
	}}
	g.Expect(ObjectAllowedForInstallationType(trimmed, konfluxv1alpha1.InstallationTypeSpoke)).To(BeTrue())
	g.Expect(ObjectAllowedForInstallationType(trimmed, konfluxv1alpha1.InstallationTypeStandard)).To(BeFalse())
}
