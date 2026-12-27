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
	"testing"

	"github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDefaultTenantLocalQueueSpec_IsEnabled(t *testing.T) {
	g := gomega.NewWithT(t)

	g.Expect((*DefaultTenantLocalQueueSpec)(nil).IsEnabled()).To(gomega.BeFalse())
	g.Expect((&DefaultTenantLocalQueueSpec{}).IsEnabled()).To(gomega.BeFalse())

	disabled := false
	g.Expect((&DefaultTenantLocalQueueSpec{Enabled: &disabled}).IsEnabled()).To(gomega.BeFalse())

	enabled := true
	g.Expect((&DefaultTenantLocalQueueSpec{Enabled: &enabled}).IsEnabled()).To(gomega.BeTrue())
}

func TestKonfluxDefaultTenant_GetSetConditions(t *testing.T) {
	g := gomega.NewWithT(t)
	dt := &KonfluxDefaultTenant{}
	g.Expect(dt.GetConditions()).To(gomega.BeNil())

	conds := []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue}}
	dt.SetConditions(conds)
	g.Expect(dt.GetConditions()).To(gomega.Equal(conds))
	g.Expect(dt.Status.Conditions).To(gomega.Equal(conds))
}
