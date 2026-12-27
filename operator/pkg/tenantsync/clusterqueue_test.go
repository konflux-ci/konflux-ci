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
	"testing"

	"github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestClusterQueue_DeepCopyNil(t *testing.T) {
	g := gomega.NewWithT(t)
	var cq *ClusterQueue
	g.Expect(cq.DeepCopy()).To(gomega.BeNil())
}

func TestClusterQueueList_DeepCopy(t *testing.T) {
	g := gomega.NewWithT(t)

	empty := &ClusterQueueList{}
	g.Expect(empty.GetObjectKind()).NotTo(gomega.BeNil())
	g.Expect(empty.DeepCopyObject()).NotTo(gomega.BeNil())
	g.Expect(empty.DeepCopy()).NotTo(gomega.BeNil())

	var nilList *ClusterQueueList
	g.Expect(nilList.DeepCopy()).To(gomega.BeNil())

	list := &ClusterQueueList{
		TypeMeta: metav1.TypeMeta{APIVersion: GroupVersion.String(), Kind: "ClusterQueueList"},
		ListMeta: metav1.ListMeta{ResourceVersion: "1"},
		Items: []ClusterQueue{{
			ObjectMeta: metav1.ObjectMeta{Name: "cq-a"},
		}},
	}
	copied := list.DeepCopy()
	g.Expect(copied).NotTo(gomega.BeIdenticalTo(list))
	g.Expect(copied.Items).To(gomega.HaveLen(1))
	g.Expect(copied.Items[0].Name).To(gomega.Equal("cq-a"))
	copied.Items[0].Name = "mutated"
	g.Expect(list.Items[0].Name).To(gomega.Equal("cq-a"))
	g.Expect(copied.DeepCopyObject()).NotTo(gomega.BeNil())
}
