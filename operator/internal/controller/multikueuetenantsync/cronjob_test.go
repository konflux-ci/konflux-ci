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

package multikueuetenantsync

import (
	"testing"

	"github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
)

func baseCronJob() *batchv1.CronJob {
	return &batchv1.CronJob{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "batch/v1",
			Kind:       "CronJob",
		},
		ObjectMeta: metav1.ObjectMeta{Name: cronJobName, Namespace: tenantSyncNamespace},
		Spec: batchv1.CronJobSpec{
			Schedule: "* * * * *",
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{{
								Name:  cronJobContainerName,
								Image: "localhost/konflux-operator:local",
								Args:  []string{"--in-cluster", "--spoke-kubeconfig-dir=/var/run/spoke-kubeconfigs"},
							}},
						},
					},
				},
			},
		},
	}
}

func TestCustomizeCronJobInjectsSpokeMounts(t *testing.T) {
	g := gomega.NewWithT(t)
	cj := baseCronJob()
	spec := &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		Schedule: "*/1 * * * *",
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "tenant-sync-konflux-spoke-1", SpokeName: "konflux-spoke-1"},
			{Name: "tenant-sync-konflux-spoke-2", Namespace: "tenant-sync", Key: "kubeconfig"},
		},
	}
	operatorImage := "localhost/konflux-operator:local"
	g.Expect(customizeCronJob(cj, spec, operatorImage)).To(gomega.Succeed())
	g.Expect(cj.Spec.Schedule).To(gomega.Equal("*/1 * * * *"))
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
	g.Expect(c.Image).To(gomega.Equal(operatorImage))
	g.Expect(c.VolumeMounts).To(gomega.HaveLen(3))
	g.Expect(c.VolumeMounts[0].MountPath).To(gomega.Equal(tmpMountPath))
	g.Expect(c.VolumeMounts[1].MountPath).To(gomega.Equal("/var/run/spoke-kubeconfigs/konflux-spoke-1"))
	g.Expect(c.VolumeMounts[2].MountPath).To(gomega.Equal("/var/run/spoke-kubeconfigs/tenant-sync-konflux-spoke-2"))
	vols := cj.Spec.JobTemplate.Spec.Template.Spec.Volumes
	g.Expect(vols).To(gomega.HaveLen(3))
	g.Expect(vols[0].Name).To(gomega.Equal(tmpVolumeName))
	g.Expect(vols[0].EmptyDir).NotTo(gomega.BeNil())
	g.Expect(vols[1].Secret.SecretName).To(gomega.Equal("tenant-sync-konflux-spoke-1"))
	g.Expect(vols[1].Secret.Items[0].Path).To(gomega.Equal(tenantsync.SpokeKubeconfigFileName))
	g.Expect(vols[2].Secret.SecretName).To(gomega.Equal("tenant-sync-konflux-spoke-2"))
}

func TestCustomizeCronJobRequiresOperatorImage(t *testing.T) {
	g := gomega.NewWithT(t)
	g.Expect(customizeCronJob(baseCronJob(), nil, "")).To(gomega.HaveOccurred())
}

func TestSpokeSecretNamespace(t *testing.T) {
	g := gomega.NewWithT(t)
	ns, err := spokeSecretNamespace(konfluxv1alpha1.SpokeKubeconfigSecretRef{Name: "spoke-a"})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(ns).To(gomega.Equal(tenantSyncNamespace))

	ns, err = spokeSecretNamespace(konfluxv1alpha1.SpokeKubeconfigSecretRef{
		Name: "spoke-a", Namespace: "tenant-sync",
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(ns).To(gomega.Equal(tenantSyncNamespace))

	_, err = spokeSecretNamespace(konfluxv1alpha1.SpokeKubeconfigSecretRef{
		Name: "spoke-a", Namespace: "other-ns",
	})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("cross-namespace copy is not supported")))
}

func TestCustomizeCronJobRejectsUnsafeSpokeName(t *testing.T) {
	g := gomega.NewWithT(t)
	img := "localhost/konflux-operator:local"

	err := customizeCronJob(baseCronJob(), &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "sec", SpokeName: "../etc"},
		},
	}, img)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("DNS label")))

	err = customizeCronJob(baseCronJob(), &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "sec-a", SpokeName: "same"},
			{Name: "sec-b", SpokeName: "same"},
		},
	}, img)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("duplicate spokeName")))

	err = customizeCronJob(baseCronJob(), &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			// Empty spokeName falls back to Name — must be a short DNS label.
			{Name: "tenant-sync-konflux-spoke-1"},
		},
	}, img)
	g.Expect(err).NotTo(gomega.HaveOccurred())
}
