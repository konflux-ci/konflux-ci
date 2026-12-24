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

func TestKonfluxMultiKueueTenantSyncConditions(t *testing.T) {
	g := gomega.NewWithT(t)
	cr := &KonfluxMultiKueueTenantSync{}
	g.Expect(cr.GetConditions()).To(gomega.BeEmpty())

	conds := []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue}}
	cr.SetConditions(conds)
	g.Expect(cr.GetConditions()).To(gomega.Equal(conds))
}
