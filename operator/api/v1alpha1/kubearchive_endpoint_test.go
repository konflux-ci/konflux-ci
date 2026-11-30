/*
Copyright 2026 Konflux CI.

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
	"encoding/json"
	"testing"

	"github.com/onsi/gomega"
)

func TestKubeArchiveEndpointJSON(t *testing.T) {
	g := gomega.NewWithT(t)
	const configuration = `{
		"kubearchive": {
			"enabled": true,
			"hostname": "kubearchive-api-server.archive.svc",
			"caBundleSecretRef": {
				"namespace": "archive",
				"name": "kubearchive-ca",
				"key": "ca.crt"
			}
		}
	}`
	var endpoints ProxyEndpointsSpec
	g.Expect(json.Unmarshal([]byte(configuration), &endpoints)).To(gomega.Succeed())
	g.Expect(endpoints.KubeArchive).NotTo(gomega.BeNil())
	g.Expect(endpoints.KubeArchive.Enabled).To(gomega.BeTrue())
	g.Expect(endpoints.KubeArchive.Hostname).To(gomega.Equal("kubearchive-api-server.archive.svc"))
	g.Expect(endpoints.KubeArchive.CABundleSecretRef).To(gomega.Equal(&CABundleSecretReference{
		Namespace: "archive",
		Name:      "kubearchive-ca",
		Key:       "ca.crt",
	}))

	encoded, err := json.Marshal(endpoints)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(encoded).To(gomega.MatchJSON(configuration))

	copy := endpoints.DeepCopy()
	copy.KubeArchive.CABundleSecretRef.Namespace = "different-archive"
	g.Expect(endpoints.KubeArchive.CABundleSecretRef.Namespace).To(gomega.Equal("archive"))
}
