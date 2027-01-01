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

package hashedconfigmap

import (
	"testing"

	"github.com/onsi/gomega"
)

func TestBuild(t *testing.T) {
	const (
		baseName  = "my-config"
		namespace = "test-ns"
	)

	t.Run("creates ConfigMap with hashed name and correct data", func(t *testing.T) {
		g := gomega.NewWithT(t)

		data := map[string]string{"config.yaml": "key: value"}
		cm := Build(baseName, namespace, data)

		g.Expect(cm.Name).To(gomega.HavePrefix(baseName + "-"))
		g.Expect(cm.Namespace).To(gomega.Equal(namespace))
		g.Expect(cm.Data).To(gomega.Equal(data))
	})

	t.Run("has correct TypeMeta for server-side apply", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cm := Build(baseName, namespace, map[string]string{"k": "v"})

		g.Expect(cm.APIVersion).To(gomega.Equal("v1"))
		g.Expect(cm.Kind).To(gomega.Equal("ConfigMap"))
	})

	t.Run("different content produces different names", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cm1 := Build(baseName, namespace, map[string]string{"k": "a"})
		cm2 := Build(baseName, namespace, map[string]string{"k": "b"})

		g.Expect(cm1.Name).NotTo(gomega.Equal(cm2.Name))
	})

	t.Run("same content produces same name", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cm1 := Build(baseName, namespace, map[string]string{"k": "v"})
		cm2 := Build(baseName, namespace, map[string]string{"k": "v"})

		g.Expect(cm1.Name).To(gomega.Equal(cm2.Name))
	})

	t.Run("hash suffix has expected length", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cm := Build(baseName, namespace, map[string]string{"k": "v"})
		suffix := cm.Name[len(baseName)+1:] // strip "baseName-"

		g.Expect(suffix).To(gomega.HaveLen(10))
	})

	t.Run("key order does not affect the hash", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cm1 := Build(baseName, namespace, map[string]string{"a": "1", "b": "2"})
		cm2 := Build(baseName, namespace, map[string]string{"b": "2", "a": "1"})

		g.Expect(cm1.Name).To(gomega.Equal(cm2.Name))
	})

	t.Run("different namespaces do not affect the hash", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cm1 := Build(baseName, "ns-a", map[string]string{"k": "v"})
		cm2 := Build(baseName, "ns-b", map[string]string{"k": "v"})

		g.Expect(cm1.Name).To(gomega.Equal(cm2.Name))
		g.Expect(cm1.Namespace).NotTo(gomega.Equal(cm2.Namespace))
	})
}
