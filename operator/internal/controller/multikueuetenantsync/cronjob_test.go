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

func oneSpokeSpec() *konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec {
	return &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "tenant-sync-konflux-spoke-1", SpokeName: "konflux-spoke-1"},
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
			{Name: "tenant-sync-konflux-spoke-2", Key: "kubeconfig"},
		},
	}
	operatorImage := "localhost/konflux-operator:local"
	g.Expect(customizeCronJob(cj, spec, operatorImage)).To(gomega.Succeed())
	g.Expect(cj.Spec.Schedule).To(gomega.Equal("*/1 * * * *"))
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
	g.Expect(c.Image).To(gomega.Equal(operatorImage))
	g.Expect(c.Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-dir=" + spokeMountRoot,
	}))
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

func TestCustomizeCronJobInjectsTenantSelectorAndSpokeClusterQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	img := "localhost/konflux-operator:local"
	spec := oneSpokeSpec()
	spec.TenantSelector = "konflux-ci.dev/type in (tenant,workspace)"
	spec.SpokeClusterQueue = "custom-spoke-cq"

	cj := baseCronJob()
	g.Expect(customizeCronJob(cj, spec, img)).To(gomega.Succeed())
	g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-dir=" + spokeMountRoot,
		"--tenant-selector=konflux-ci.dev/type in (tenant,workspace)",
		"--spoke-cluster-queue=custom-spoke-cq",
	}))
}

func TestCustomizeCronJobOmitsOptionalArgsWhenEmpty(t *testing.T) {
	g := gomega.NewWithT(t)
	img := "localhost/konflux-operator:local"
	cj := baseCronJob()
	// Stale flags from a prior apply must be replaced, not appended.
	cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args = []string{
		"--in-cluster",
		"--spoke-kubeconfig-dir=" + spokeMountRoot,
		"--tenant-selector=stale=true",
		"--spoke-cluster-queue=stale-cq",
	}

	g.Expect(customizeCronJob(cj, oneSpokeSpec(), img)).To(gomega.Succeed())
	g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-dir=" + spokeMountRoot,
	}))
}

func TestCustomizeCronJobRejectsInvalidTenantSelector(t *testing.T) {
	g := gomega.NewWithT(t)
	img := "localhost/konflux-operator:local"
	spec := oneSpokeSpec()
	spec.TenantSelector = "!!!"
	g.Expect(customizeCronJob(baseCronJob(), spec, img)).To(gomega.MatchError(
		gomega.ContainSubstring("invalid tenantSelector")))
}

func TestSetTenantSyncArgs(t *testing.T) {
	g := gomega.NewWithT(t)

	c := &corev1.Container{}
	g.Expect(setTenantSyncArgs(c, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{})).To(gomega.Succeed())
	g.Expect(c.Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-dir=" + spokeMountRoot,
	}))

	c = &corev1.Container{}
	g.Expect(setTenantSyncArgs(c, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		TenantSelector: "env=prod",
	})).To(gomega.Succeed())
	g.Expect(c.Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-dir=" + spokeMountRoot,
		"--tenant-selector=env=prod",
	}))

	c = &corev1.Container{}
	g.Expect(setTenantSyncArgs(c, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeClusterQueue: "only-cq",
	})).To(gomega.Succeed())
	g.Expect(c.Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-dir=" + spokeMountRoot,
		"--spoke-cluster-queue=only-cq",
	}))

	g.Expect(setTenantSyncArgs(&corev1.Container{}, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		TenantSelector: "not a selector!!!",
	})).To(gomega.HaveOccurred())
}

func TestCustomizeCronJobRequiresOperatorImage(t *testing.T) {
	g := gomega.NewWithT(t)
	g.Expect(customizeCronJob(baseCronJob(), nil, "")).To(gomega.HaveOccurred())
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
