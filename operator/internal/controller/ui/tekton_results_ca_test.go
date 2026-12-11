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

package ui

import (
	"testing"

	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
)

func TestTektonResultsCASecretRef(t *testing.T) {
	ref := &konfluxv1alpha1.CABundleSecretReference{
		Namespace: "tekton-pipelines",
		Name:      "tekton-results-tls",
		Key:       "tls.crt",
	}
	tests := []struct {
		name string
		ui   *konfluxv1alpha1.KonfluxUI
		want *konfluxv1alpha1.CABundleSecretReference
	}{
		{
			name: "no proxy configuration",
			ui:   &konfluxv1alpha1.KonfluxUI{},
		},
		{
			name: "results configured without a reference",
			ui: &konfluxv1alpha1.KonfluxUI{Spec: konfluxv1alpha1.KonfluxUISpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					TektonResults: &konfluxv1alpha1.TektonResultsSpec{},
				},
			}},
		},
		{
			name: "reference returned",
			ui: &konfluxv1alpha1.KonfluxUI{Spec: konfluxv1alpha1.KonfluxUISpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
					TektonResults: &konfluxv1alpha1.TektonResultsSpec{CABundleSecretRef: ref},
				},
			}},
			want: ref,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(tektonResultsCASecretRef(tt.ui)).To(Equal(tt.want))
		})
	}
}

func TestApplyTektonResultsCA(t *testing.T) {
	tests := []struct {
		name           string
		deploymentName string
		hash           string
		wantSelected   bool
	}{
		{
			name:           "proxy selects the bundle with a hash",
			deploymentName: proxyDeploymentName,
			hash:           "hash-a",
			wantSelected:   true,
		},
		{
			name:           "proxy leaves the bundle unselected with an empty hash",
			deploymentName: proxyDeploymentName,
		},
		{
			name:           "Dex is left alone",
			deploymentName: dexDeploymentName,
			hash:           "hash-a",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			deployment := getUIDeployment(t, tt.deploymentName)

			applyTektonResultsCA(deployment, tt.hash)

			if !tt.wantSelected {
				g.Expect(deployment.Spec.Template.Annotations).NotTo(HaveKey(tektonResultsCAHashAnnotation))
				expectNoTektonResultsCAPath(g, deployment)
				return
			}
			g.Expect(deployment.Spec.Template.Annotations).To(HaveKeyWithValue(tektonResultsCAHashAnnotation, tt.hash))
			expectTektonResultsCAPath(g, deployment)
		})
	}
}

// The init container resolves the bundle from the mounted volume, and Caddy
// opens the same path at runtime, so both containers need the mount.
func TestTektonResultsCAIsMountedOnBothContainers(t *testing.T) {
	g := NewWithT(t)
	deployment := getUIDeployment(t, proxyDeploymentName)
	pod := deployment.Spec.Template.Spec

	volume := kubernetes.FindVolume(pod.Volumes, "tekton-results-ca")
	g.Expect(volume).NotTo(BeNil())
	g.Expect(volume.ConfigMap).NotTo(BeNil())
	g.Expect(volume.ConfigMap.Name).To(Equal(tektonResultsCAConfigMapName))
	g.Expect(volume.ConfigMap.Optional).To(HaveValue(BeTrue()))

	initContainer := kubernetes.FindContainer(pod.InitContainers, generateProxyConfigContainerName)
	g.Expect(initContainer).NotTo(BeNil())
	g.Expect(kubernetes.FindVolumeMount(initContainer.VolumeMounts, "tekton-results-ca")).NotTo(BeNil())

	proxyContainer := kubernetes.FindContainer(pod.Containers, reverseProxyContainerName)
	g.Expect(proxyContainer).NotTo(BeNil())
	g.Expect(kubernetes.FindVolumeMount(proxyContainer.VolumeMounts, "tekton-results-ca")).NotTo(BeNil())
}

// A second apply must not append the variable again.
func TestApplyTektonResultsCAIsIdempotent(t *testing.T) {
	g := NewWithT(t)
	deployment := getUIDeployment(t, proxyDeploymentName)

	applyTektonResultsCA(deployment, "hash-a")
	applyTektonResultsCA(deployment, "hash-b")

	g.Expect(deployment.Spec.Template.Annotations).To(HaveKeyWithValue(tektonResultsCAHashAnnotation, "hash-b"))
	initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
	g.Expect(initContainer).NotTo(BeNil())
	var count int
	for _, env := range initContainer.Env {
		if env.Name == tektonResultsCAPathEnv {
			count++
		}
	}
	g.Expect(count).To(Equal(1))
}

func expectTektonResultsCAPath(g Gomega, deployment *appsv1.Deployment) {
	initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
	g.Expect(initContainer).NotTo(BeNil())
	g.Expect(initContainer.Env).To(ContainElement(HaveField("Name", tektonResultsCAPathEnv)))
	for _, env := range initContainer.Env {
		if env.Name == tektonResultsCAPathEnv {
			g.Expect(env.Value).To(Equal(tektonResultsCAPath))
		}
	}
}

func expectNoTektonResultsCAPath(g Gomega, deployment *appsv1.Deployment) {
	initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
	if initContainer == nil {
		return
	}
	g.Expect(initContainer.Env).NotTo(ContainElement(HaveField("Name", tektonResultsCAPathEnv)))
}
