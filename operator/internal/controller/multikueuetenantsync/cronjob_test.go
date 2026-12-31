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
								Args:  []string{"--in-cluster", "--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector},
							}},
						},
					},
				},
			},
		},
	}
}

func TestCustomizeCronJobSetsImageAndArgs(t *testing.T) {
	g := gomega.NewWithT(t)
	cj := baseCronJob()
	spec := &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		Schedule: "*/1 * * * *",
	}
	operatorImage := "localhost/konflux-operator:local"
	g.Expect(customizeCronJob(cj, spec, operatorImage)).To(gomega.Succeed())
	g.Expect(cj.Spec.Schedule).To(gomega.Equal("*/1 * * * *"))
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
	g.Expect(c.Image).To(gomega.Equal(operatorImage))
	g.Expect(c.Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector,
	}))
	g.Expect(cj.Spec.Suspend).NotTo(gomega.BeNil())
	g.Expect(*cj.Spec.Suspend).To(gomega.BeFalse())
}

func TestCustomizeCronJobInjectsTenantSelectorAndSpokeClusterQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	img := "localhost/konflux-operator:local"
	spec := &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		TenantSelector:    "konflux-ci.dev/type in (tenant,workspace)",
		SpokeClusterQueue: "custom-spoke-cq",
	}

	cj := baseCronJob()
	g.Expect(customizeCronJob(cj, spec, img)).To(gomega.Succeed())
	g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector,
		"--tenant-selector=konflux-ci.dev/type in (tenant,workspace)",
		"--spoke-cluster-queue=custom-spoke-cq",
	}))
}

func TestCustomizeCronJobCustomSelector(t *testing.T) {
	g := gomega.NewWithT(t)
	img := "localhost/konflux-operator:local"
	spec := &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSelector: "multikueue.konflux-ci.dev/spoke,environment=production",
	}

	cj := baseCronJob()
	g.Expect(customizeCronJob(cj, spec, img)).To(gomega.Succeed())
	g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=multikueue.konflux-ci.dev/spoke,environment=production",
	}))
}

func TestCustomizeCronJobOmitsOptionalArgsWhenEmpty(t *testing.T) {
	g := gomega.NewWithT(t)
	img := "localhost/konflux-operator:local"
	cj := baseCronJob()
	// Stale flags from a prior apply must be replaced, not appended.
	cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args = []string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector,
		"--tenant-selector=stale=true",
		"--spoke-cluster-queue=stale-cq",
	}

	g.Expect(customizeCronJob(cj, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{}, img)).To(gomega.Succeed())
	g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector,
	}))
}

func TestCustomizeCronJobRejectsInvalidTenantSelector(t *testing.T) {
	g := gomega.NewWithT(t)
	img := "localhost/konflux-operator:local"
	spec := &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		TenantSelector: "!!!",
	}
	g.Expect(customizeCronJob(baseCronJob(), spec, img)).To(gomega.MatchError(
		gomega.ContainSubstring("invalid tenantSelector")))
}

func TestSetTenantSyncArgs(t *testing.T) {
	g := gomega.NewWithT(t)

	c := &corev1.Container{}
	g.Expect(setTenantSyncArgs(c, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{})).To(gomega.Succeed())
	g.Expect(c.Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector,
	}))

	c = &corev1.Container{}
	g.Expect(setTenantSyncArgs(c, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		TenantSelector: "env=prod",
	})).To(gomega.Succeed())
	g.Expect(c.Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector,
		"--tenant-selector=env=prod",
	}))

	c = &corev1.Container{}
	g.Expect(setTenantSyncArgs(c, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeClusterQueue: "only-cq",
	})).To(gomega.Succeed())
	g.Expect(c.Args).To(gomega.Equal([]string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector,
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

func TestCustomizeCronJobDefaultsAndMissingContainer(t *testing.T) {
	g := gomega.NewWithT(t)
	cj := baseCronJob()
	cj.Spec.Schedule = ""
	g.Expect(customizeCronJob(cj, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{}, "img:1")).To(gomega.Succeed())
	g.Expect(cj.Spec.Schedule).To(gomega.Equal(defaultSchedule))
	g.Expect(cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds).NotTo(gomega.BeNil())
	g.Expect(*cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds).To(gomega.Equal(defaultActiveDeadlineSeconds))

	custom := int64(120)
	cj2 := baseCronJob()
	g.Expect(customizeCronJob(cj2, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		CronJob: &konfluxv1alpha1.MultiKueueTenantSyncCronJobSpec{
			ActiveDeadlineSeconds: &custom,
		},
	}, "img:1")).To(gomega.Succeed())
	g.Expect(*cj2.Spec.JobTemplate.Spec.ActiveDeadlineSeconds).To(gomega.Equal(int64(120)))

	bad := baseCronJob()
	bad.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Name = "other"
	g.Expect(customizeCronJob(bad, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{}, "img:1")).To(gomega.HaveOccurred())
}
