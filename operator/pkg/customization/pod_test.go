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

package customization

import (
	"testing"

	"github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
)

func TestNewPodOverlay(t *testing.T) {
	t.Run("creates empty overlay", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay()
		g.Expect(p).NotTo(gomega.BeNil())
		g.Expect(p.containerOverlays).NotTo(gomega.BeNil())
	})

	t.Run("applies options", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithServiceAccountName("test-sa"),
			WithPriorityClassName("high-priority"),
		)
		g.Expect(p.podSpec.ServiceAccountName).To(gomega.Equal("test-sa"))
		g.Expect(p.podSpec.PriorityClassName).To(gomega.Equal("high-priority"))
	})
}

func TestWithContainer(t *testing.T) {
	t.Run("adds container overlay", func(t *testing.T) {
		g := gomega.NewWithT(t)
		container := &corev1.Container{
			Image: "nginx:latest",
		}
		p := NewPodOverlay(WithContainer("nginx", container))

		g.Expect(p.containerOverlays).To(gomega.HaveKey("nginx"))
		g.Expect(p.containerOverlays["nginx"].Image).To(gomega.Equal("nginx:latest"))
	})

	t.Run("nil overlay is ignored", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(WithContainer("nginx", nil))
		g.Expect(p.containerOverlays).NotTo(gomega.HaveKey("nginx"))
	})
}

func TestWithContainerOpts(t *testing.T) {
	ctx := DeploymentContext{Replicas: 1}

	t.Run("creates container overlay with options", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithContainerOpts("nginx", ctx,
				WithImage("nginx:1.21"),
				WithArgs("--config=/etc/nginx.conf"),
			),
		)

		g.Expect(p.containerOverlays).To(gomega.HaveKey("nginx"))
		g.Expect(p.containerOverlays["nginx"].Image).To(gomega.Equal("nginx:1.21"))
		g.Expect(p.containerOverlays["nginx"].Args).To(gomega.HaveLen(1))
	})
}

func TestWithTolerations(t *testing.T) {
	t.Run("adds tolerations", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(WithTolerations(
			corev1.Toleration{Key: "key1", Operator: corev1.TolerationOpExists},
			corev1.Toleration{Key: "key2", Value: "value2", Effect: corev1.TaintEffectNoSchedule},
		))

		g.Expect(p.podSpec.Tolerations).To(gomega.HaveLen(2))
		g.Expect(p.podSpec.Tolerations[0].Key).To(gomega.Equal("key1"))
	})

	t.Run("appends tolerations", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithTolerations(corev1.Toleration{Key: "key1"}),
			WithTolerations(corev1.Toleration{Key: "key2"}),
		)
		g.Expect(p.podSpec.Tolerations).To(gomega.HaveLen(2))
	})
}

func TestWithNodeSelector(t *testing.T) {
	t.Run("sets node selector", func(t *testing.T) {
		g := gomega.NewWithT(t)
		selector := map[string]string{
			"kubernetes.io/os": "linux",
			"node-type":        "compute",
		}
		p := NewPodOverlay(WithNodeSelector(selector))

		g.Expect(p.podSpec.NodeSelector).To(gomega.HaveLen(2))
		g.Expect(p.podSpec.NodeSelector["kubernetes.io/os"]).To(gomega.Equal("linux"))
	})
}

func TestWithAffinity(t *testing.T) {
	t.Run("sets affinity", func(t *testing.T) {
		g := gomega.NewWithT(t)
		affinity := &corev1.Affinity{
			NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: []corev1.NodeSelectorTerm{
						{
							MatchExpressions: []corev1.NodeSelectorRequirement{
								{
									Key:      "topology.kubernetes.io/zone",
									Operator: corev1.NodeSelectorOpIn,
									Values:   []string{"us-east-1a"},
								},
							},
						},
					},
				},
			},
		}
		p := NewPodOverlay(WithAffinity(affinity))

		g.Expect(p.podSpec.Affinity).NotTo(gomega.BeNil())
		g.Expect(p.podSpec.Affinity.NodeAffinity).NotTo(gomega.BeNil())
	})
}

func TestWithVolumes(t *testing.T) {
	t.Run("adds volumes", func(t *testing.T) {
		g := gomega.NewWithT(t)
		configVol := corev1.Volume{
			Name: "config",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: "my-config"},
				},
			},
		}
		secretVol := corev1.Volume{
			Name: "secret",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: "my-secret"},
			},
		}
		p := NewPodOverlay(WithVolumes(configVol, secretVol))

		g.Expect(p.podSpec.Volumes).To(gomega.HaveLen(2))
		g.Expect(p.podSpec.Volumes[0].Name).To(gomega.Equal("config"))
	})
}

func TestWithServiceAccountName(t *testing.T) {
	t.Run("sets service account name", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(WithServiceAccountName("my-sa"))
		g.Expect(p.podSpec.ServiceAccountName).To(gomega.Equal("my-sa"))
	})
}

func TestWithPodSecurityContext(t *testing.T) {
	t.Run("sets pod security context", func(t *testing.T) {
		g := gomega.NewWithT(t)
		runAsUser := int64(1000)
		fsGroup := int64(2000)
		sc := &corev1.PodSecurityContext{
			RunAsUser: &runAsUser,
			FSGroup:   &fsGroup,
		}
		p := NewPodOverlay(WithPodSecurityContext(sc))

		g.Expect(p.podSpec.SecurityContext).NotTo(gomega.BeNil())
		g.Expect(*p.podSpec.SecurityContext.RunAsUser).To(gomega.Equal(int64(1000)))
		g.Expect(*p.podSpec.SecurityContext.FSGroup).To(gomega.Equal(int64(2000)))
	})
}

func TestWithPriorityClassName(t *testing.T) {
	t.Run("sets priority class name", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(WithPriorityClassName("system-cluster-critical"))
		g.Expect(p.podSpec.PriorityClassName).To(gomega.Equal("system-cluster-critical"))
	})
}

func TestWithTopologySpreadConstraints(t *testing.T) {
	t.Run("adds topology spread constraints", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(WithTopologySpreadConstraints(
			corev1.TopologySpreadConstraint{
				MaxSkew:           1,
				TopologyKey:       "topology.kubernetes.io/zone",
				WhenUnsatisfiable: corev1.DoNotSchedule,
			},
		))

		g.Expect(p.podSpec.TopologySpreadConstraints).To(gomega.HaveLen(1))
		g.Expect(p.podSpec.TopologySpreadConstraints[0].TopologyKey).To(gomega.Equal("topology.kubernetes.io/zone"))
	})
}

func TestWithAnnotation(t *testing.T) {
	t.Run("sets annotation", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(WithAnnotation("example.com/key", "value"))
		g.Expect(p.annotations).To(gomega.HaveKeyWithValue("example.com/key", "value"))
	})
}

func TestWithAnnotations(t *testing.T) {
	t.Run("sets multiple annotations", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(WithAnnotations(map[string]string{
			"key1": "val1",
			"key2": "val2",
		}))
		g.Expect(p.annotations).To(gomega.HaveKeyWithValue("key1", "val1"))
		g.Expect(p.annotations).To(gomega.HaveKeyWithValue("key2", "val2"))
	})

	t.Run("merges annotations when already initialized", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithAnnotations(map[string]string{"key1": "val1"}),
			WithAnnotations(map[string]string{"key2": "val2"}),
		)
		g.Expect(p.annotations).To(gomega.HaveKeyWithValue("key1", "val1"))
		g.Expect(p.annotations).To(gomega.HaveKeyWithValue("key2", "val2"))
	})

	t.Run("empty annotations is no-op", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(WithAnnotations(nil))
		g.Expect(p.annotations).To(gomega.BeNil())
	})
}

func TestApplyToPodTemplateSpec(t *testing.T) {
	t.Run("nil overlay is safe", func(t *testing.T) {
		g := gomega.NewWithT(t)
		var p *PodOverlay
		template := &corev1.PodTemplateSpec{}
		err := p.ApplyToPodTemplateSpec(template) // Should not panic
		g.Expect(err).NotTo(gomega.HaveOccurred())
	})

	t.Run("nil template is safe", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay()
		err := p.ApplyToPodTemplateSpec(nil) // Should not panic
		g.Expect(err).NotTo(gomega.HaveOccurred())
	})

	t.Run("applies pod-level customizations", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithServiceAccountName("custom-sa"),
			WithNodeSelector(map[string]string{"node": "worker"}),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				ServiceAccountName: "default-sa",
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(template.Spec.ServiceAccountName).To(gomega.Equal("custom-sa"))
		g.Expect(template.Spec.NodeSelector["node"]).To(gomega.Equal("worker"))
	})

	t.Run("applies annotations to pod template", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithAnnotation("example.com/hash", "abc123"),
			WithAnnotation("example.com/clear", ""),
		)

		template := &corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"example.com/existing": "existing-val",
					"example.com/clear":    "old-val",
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(template.Annotations).To(gomega.HaveKeyWithValue("example.com/hash", "abc123"))
		g.Expect(template.Annotations).To(gomega.HaveKeyWithValue("example.com/existing", "existing-val"))
		g.Expect(template.Annotations).NotTo(gomega.HaveKey("example.com/clear"))
	})

	t.Run("initializes annotations map when template annotations are nil", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithAnnotation("example.com/hash", "abc123"),
			WithAnnotation("example.com/clear", ""),
		)

		template := &corev1.PodTemplateSpec{}
		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(template.Annotations).To(gomega.HaveKeyWithValue("example.com/hash", "abc123"))
		g.Expect(template.Annotations).NotTo(gomega.HaveKey("example.com/clear"))
	})

	t.Run("applies container customizations by name", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ctx := DeploymentContext{Replicas: 1}
		p := NewPodOverlay(
			WithContainerOpts("nginx", ctx,
				WithResources(corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU: resource.MustParse("500m"),
					},
				}),
			),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: "nginx", Image: "nginx:1.20"},
					{Name: "sidecar", Image: "sidecar:latest"},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// nginx should have resources set
		g.Expect(template.Spec.Containers[0].Resources.Limits.Cpu().String()).To(gomega.Equal("500m"))
		// sidecar should be unchanged
		g.Expect(template.Spec.Containers[1].Resources.Limits).To(gomega.BeNil())
	})

	t.Run("applies to init containers", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ctx := DeploymentContext{Replicas: 1}
		p := NewPodOverlay(
			WithContainerOpts("init-db", ctx,
				WithImage("init:v2"),
			),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				InitContainers: []corev1.Container{
					{Name: "init-db", Image: "init:v1"},
				},
				Containers: []corev1.Container{
					{Name: "app", Image: "app:v1"},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(template.Spec.InitContainers[0].Image).To(gomega.Equal("init:v2"))
	})

	t.Run("non-matching container names are ignored", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ctx := DeploymentContext{Replicas: 1}
		p := NewPodOverlay(
			WithContainerOpts("nonexistent", ctx,
				WithImage("new:image"),
			),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Name: "app", Image: "app:v1"},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		// app should be unchanged
		g.Expect(template.Spec.Containers[0].Image).To(gomega.Equal("app:v1"))
	})
}

func TestApplyToWorkloads(t *testing.T) {
	t.Run("nil workloads are safe", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay()
		// These should not panic
		g.Expect(p.ApplyToDeployment(nil)).NotTo(gomega.HaveOccurred())
		g.Expect(p.ApplyToStatefulSet(nil)).NotTo(gomega.HaveOccurred())
		g.Expect(p.ApplyToDaemonSet(nil)).NotTo(gomega.HaveOccurred())
	})

	t.Run("applies customizations to deployment", func(t *testing.T) { //nolint:dupl
		g := gomega.NewWithT(t)
		ctx := DeploymentContext{Replicas: 1}
		p := NewPodOverlay(
			WithServiceAccountName("custom-sa"),
			WithContainerOpts("app", ctx, WithImage("app:v2")),
		)

		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "test-deploy"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						ServiceAccountName: "default",
						Containers:         []corev1.Container{{Name: "app", Image: "app:v1"}},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Template.Spec.ServiceAccountName).To(gomega.Equal("custom-sa"))
		g.Expect(deployment.Spec.Template.Spec.Containers[0].Image).To(gomega.Equal("app:v2"))
	})

	t.Run("applies customizations to statefulset", func(t *testing.T) { //nolint:dupl
		g := gomega.NewWithT(t)
		ctx := DeploymentContext{Replicas: 1}
		p := NewPodOverlay(
			WithServiceAccountName("custom-sa"),
			WithContainerOpts("db", ctx, WithImage("postgres:14")),
		)

		sts := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "test-sts"},
			Spec: appsv1.StatefulSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						ServiceAccountName: "default",
						Containers:         []corev1.Container{{Name: "db", Image: "postgres:13"}},
					},
				},
			},
		}

		err := p.ApplyToStatefulSet(sts)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(sts.Spec.Template.Spec.ServiceAccountName).To(gomega.Equal("custom-sa"))
		g.Expect(sts.Spec.Template.Spec.Containers[0].Image).To(gomega.Equal("postgres:14"))
	})

	t.Run("applies customizations to daemonset", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ctx := DeploymentContext{Replicas: 1}
		toleration := corev1.Toleration{
			Key:    "node-role.kubernetes.io/master",
			Effect: corev1.TaintEffectNoSchedule,
		}
		p := NewPodOverlay(
			WithTolerations(toleration),
			WithContainerOpts("agent", ctx, WithImage("agent:v2")),
		)

		ds := &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "test-ds"},
			Spec: appsv1.DaemonSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "agent", Image: "agent:v1"}},
					},
				},
			},
		}

		err := p.ApplyToDaemonSet(ds)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(ds.Spec.Template.Spec.Tolerations).To(gomega.HaveLen(1))
		g.Expect(ds.Spec.Template.Spec.Containers[0].Image).To(gomega.Equal("agent:v2"))
	})
}

func TestComplexScenario(t *testing.T) {
	t.Run("realistic deployment customization", func(t *testing.T) {
		g := gomega.NewWithT(t)
		ctx := DeploymentContext{Replicas: 3}

		p := NewPodOverlay(
			// Pod-level customizations
			WithServiceAccountName("my-app-sa"),
			WithPriorityClassName("high-priority"),
			WithNodeSelector(map[string]string{
				"kubernetes.io/os":                 "linux",
				"node.kubernetes.io/instance-type": "m5.large",
			}),
			WithTolerations(
				corev1.Toleration{Key: "dedicated", Value: "my-app", Effect: corev1.TaintEffectNoSchedule},
			),
			WithTopologySpreadConstraints(
				corev1.TopologySpreadConstraint{
					MaxSkew:           1,
					TopologyKey:       "topology.kubernetes.io/zone",
					WhenUnsatisfiable: corev1.ScheduleAnyway,
				},
			),
			WithVolumes(
				corev1.Volume{
					Name: "config",
					VolumeSource: corev1.VolumeSource{
						ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{Name: "app-config"},
						},
					},
				},
			),
			// Container customizations
			WithContainerOpts("app", ctx,
				WithResources(corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("4Gi"),
					},
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("500m"),
						corev1.ResourceMemory: resource.MustParse("1Gi"),
					},
				}),
				WithEnv(corev1.EnvVar{Name: "LOG_LEVEL", Value: "info"}),
			),
			WithLeaderElection("app", ctx.Replicas),
			WithContainerOpts("sidecar", ctx,
				WithResources(corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("100m"),
						corev1.ResourceMemory: resource.MustParse("128Mi"),
					},
				}),
			),
		)

		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "my-app"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						ServiceAccountName: "default",
						Containers: []corev1.Container{
							{Name: "app", Image: "my-app:v1"},
							{Name: "sidecar", Image: "envoy:v1.20"},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		spec := deployment.Spec.Template.Spec

		// Verify pod-level customizations
		g.Expect(spec.ServiceAccountName).To(gomega.Equal("my-app-sa"))
		g.Expect(spec.PriorityClassName).To(gomega.Equal("high-priority"))
		g.Expect(spec.NodeSelector).To(gomega.HaveLen(2))
		g.Expect(spec.Tolerations).To(gomega.HaveLen(1))
		g.Expect(spec.TopologySpreadConstraints).To(gomega.HaveLen(1))
		g.Expect(spec.Volumes).To(gomega.HaveLen(1))

		// Verify app container customizations
		appContainer := spec.Containers[0]
		g.Expect(appContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("2"))
		g.Expect(appContainer.Env).To(gomega.HaveLen(1))
		g.Expect(appContainer.Env[0].Name).To(gomega.Equal("LOG_LEVEL"))
		// Should have leader election arg due to replicas > 1
		g.Expect(appContainer.Args).To(gomega.ContainElement("--leader-elect=true"))

		// Verify sidecar container customizations
		sidecarContainer := spec.Containers[1]
		g.Expect(sidecarContainer.Resources.Limits.Cpu().String()).To(gomega.Equal("100m"))
	})
}

func TestMergeContainerList_ArgsAppend(t *testing.T) {
	t.Run("overlay args are appended to base args", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("manager", DeploymentContext{},
				WithArgs("--custom-flag=value"),
			),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{
									"--metrics-bind-address=:8443",
									"--health-probe-bind-address=:8081",
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.ContainElement("--metrics-bind-address=:8443"),
			"base args must be preserved")
		g.Expect(container.Args).To(gomega.ContainElement("--health-probe-bind-address=:8081"),
			"base args must be preserved")
		g.Expect(container.Args).To(gomega.ContainElement("--custom-flag=value"),
			"overlay args must be appended")
		g.Expect(container.Args).To(gomega.HaveLen(3))
	})

	t.Run("base args preserved when overlay has no args", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("manager", DeploymentContext{},
				WithResources(corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU: resource.MustParse("500m"),
					},
				}),
			),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--flag1", "--flag2"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{"--flag1", "--flag2"}))
		g.Expect(container.Resources.Limits.Cpu().String()).To(gomega.Equal("500m"))
	})

	t.Run("overlay args work when base has no args", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("app", DeploymentContext{},
				WithArgs("--new-flag"),
			),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "app", Image: "app:v1"},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{"--new-flag"}))
	})

	t.Run("multiple overlay args appended in order", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("manager", DeploymentContext{},
				WithArgs("--custom-flag=value"),
				WithArgs("--another-flag"),
			),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--base-flag"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--base-flag",
			"--custom-flag=value",
			"--another-flag",
		}))
	})

	t.Run("overlay is reusable across multiple apply calls", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("app", DeploymentContext{},
				WithArgs("--injected"),
			),
		)

		makeDeployment := func() *appsv1.Deployment {
			return &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "app", Args: []string{"--base"}},
							},
						},
					},
				},
			}
		}

		d1 := makeDeployment()
		err := p.ApplyToDeployment(d1)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(d1.Spec.Template.Spec.Containers[0].Args).To(
			gomega.Equal([]string{"--base", "--injected"}))

		d2 := makeDeployment()
		err = p.ApplyToDeployment(d2)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(d2.Spec.Template.Spec.Containers[0].Args).To(
			gomega.Equal([]string{"--base", "--injected"}),
			"second apply must produce the same result")
	})
}

func TestWithArgReplace(t *testing.T) {
	t.Run("replaces base arg with same flag key", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--zap-encoder=console"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{
									"--metrics-bind-address=:8443",
									"--zap-encoder=json",
									"--health-probe-bind-address=:8081",
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--metrics-bind-address=:8443",
			"--zap-encoder=console",
			"--health-probe-bind-address=:8081",
		}))
	})

	t.Run("appends when no matching base arg exists", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--zap-encoder=console"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--metrics-bind-address=:8443"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--metrics-bind-address=:8443",
			"--zap-encoder=console",
		}))
	})

	t.Run("value-form replacement replaces standalone base flag", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--leader-elect=true"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--leader-elect", "--other-flag"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--leader-elect=true",
			"--other-flag",
		}))
	})

	t.Run("standalone replacement replaces value-form base flag", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--leader-elect"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--leader-elect=false", "--other-flag"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--leader-elect",
			"--other-flag",
		}))
	})

	t.Run("standalone flag replaces exact duplicate", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--leader-elect"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--leader-elect", "--other-flag"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--leader-elect",
			"--other-flag",
		}))
	})

	t.Run("WithArgs still appends without dedup", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("manager", DeploymentContext{},
				WithArgs("--zap-encoder=console"),
			),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--zap-encoder=json"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--zap-encoder=json",
			"--zap-encoder=console",
		}), "WithArgs must preserve existing append-only behavior")
	})

	t.Run("mixed WithArgs and WithArgReplace", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("manager", DeploymentContext{},
				WithArgs("--custom-flag=value"),
			),
			WithArgReplace("manager", "--leader-elect=true"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{
									"--leader-elect=false",
									"--metrics-bind-address=:8443",
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--leader-elect=true",
			"--metrics-bind-address=:8443",
			"--custom-flag=value",
		}))
	})

	t.Run("applies without container overlay", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--zap-encoder=console"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "manager",
								Image: "manager:v1",
								Args:  []string{"--zap-encoder=json"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{"--zap-encoder=console"}))
		g.Expect(container.Image).To(gomega.Equal("manager:v1"), "image should be unchanged")
	})

	t.Run("does not affect non-matching containers", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--zap-encoder=console"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--zap-encoder=json"},
							},
							{
								Name: "sidecar",
								Args: []string{"--zap-encoder=json"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(deployment.Spec.Template.Spec.Containers[0].Args).To(
			gomega.Equal([]string{"--zap-encoder=console"}))
		g.Expect(deployment.Spec.Template.Spec.Containers[1].Args).To(
			gomega.Equal([]string{"--zap-encoder=json"}),
			"sidecar should be unchanged")
	})

	t.Run("appends when base has no args", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--zap-encoder=console"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "manager", Image: "manager:v1"},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{"--zap-encoder=console"}))
	})

	t.Run("is reusable across multiple apply calls", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--zap-encoder=console"),
		)

		makeDeployment := func() *appsv1.Deployment {
			return &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: "manager", Args: []string{"--zap-encoder=json"}},
							},
						},
					},
				},
			}
		}

		d1 := makeDeployment()
		err := p.ApplyToDeployment(d1)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(d1.Spec.Template.Spec.Containers[0].Args).To(
			gomega.Equal([]string{"--zap-encoder=console"}))

		d2 := makeDeployment()
		err = p.ApplyToDeployment(d2)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(d2.Spec.Template.Spec.Containers[0].Args).To(
			gomega.Equal([]string{"--zap-encoder=console"}),
			"second apply must produce the same result")
	})

	t.Run("applies to init containers", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("init-db", "--log-level=debug"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						InitContainers: []corev1.Container{
							{
								Name: "init-db",
								Args: []string{"--log-level=info", "--timeout=30s"},
							},
						},
						Containers: []corev1.Container{
							{Name: "app", Image: "app:v1"},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		initContainer := deployment.Spec.Template.Spec.InitContainers[0]
		g.Expect(initContainer.Args).To(gomega.Equal([]string{
			"--log-level=debug",
			"--timeout=30s",
		}))
	})

	t.Run("ignored when container name is absent from pod spec", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("nonexistent", "--zap-encoder=console"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--metrics-bind-address=:8443"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{"--metrics-bind-address=:8443"}),
			"existing container args should be untouched")
	})

	t.Run("multiple replacements on same container", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithArgReplace("manager", "--zap-encoder=console", "--leader-elect=true"),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{
									"--leader-elect=false",
									"--metrics-bind-address=:8443",
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--leader-elect=true",
			"--metrics-bind-address=:8443",
			"--zap-encoder=console",
		}))
	})
}

func TestWithLeaderElection(t *testing.T) {
	t.Run("single replica - no leader election arg", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithLeaderElection("manager", 1),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--metrics-bind-address=:8443"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{"--metrics-bind-address=:8443"}))
	})

	t.Run("multiple replicas - adds leader election", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithLeaderElection("manager", 2),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--metrics-bind-address=:8443"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--metrics-bind-address=:8443",
			"--leader-elect=true",
		}))
	})

	t.Run("zero replicas - no leader election arg", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithLeaderElection("manager", 0),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "manager", Args: []string{"--flag"}},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{"--flag"}))
	})

	t.Run("replaces existing leader-elect=false in base", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithLeaderElection("manager", 3),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{
									"--metrics-bind-address=:8443",
									"--leader-elect=false",
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--metrics-bind-address=:8443",
			"--leader-elect=true",
		}))
	})

	t.Run("replaces standalone leader-elect in base", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithLeaderElection("manager", 5),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name: "manager",
								Args: []string{"--leader-elect", "--other-flag"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := deployment.Spec.Template.Spec.Containers[0]
		g.Expect(container.Args).To(gomega.Equal([]string{
			"--leader-elect=true",
			"--other-flag",
		}))
	})
}

func TestArgKey(t *testing.T) {
	tests := []struct {
		arg  string
		want string
	}{
		{"--zap-encoder=console", "--zap-encoder"},
		{"--leader-elect=true", "--leader-elect"},
		{"--leader-elect", "--leader-elect"},
		{"--metrics-bind-address=:8443", "--metrics-bind-address"},
		{"-v=5", "-v"},
		{"positional", "positional"},
	}

	for _, tt := range tests {
		t.Run(tt.arg, func(t *testing.T) {
			g := gomega.NewWithT(t)
			g.Expect(argKey(tt.arg)).To(gomega.Equal(tt.want))
		})
	}
}

func TestWithConfigMapVolumeUpdate(t *testing.T) {
	t.Run("updates existing configmap volume reference", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithConfigMapVolumeUpdate("dex-config", "dex-config-abc1234567"),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "app:v1"}},
				Volumes: []corev1.Volume{
					{
						Name: "dex-config",
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: "dex-config-old"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(template.Spec.Volumes[0].ConfigMap.Name).To(gomega.Equal("dex-config-abc1234567"))
	})

	t.Run("ignores volumes without configmap source", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithConfigMapVolumeUpdate("my-vol", "new-cm"),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "app:v1"}},
				Volumes: []corev1.Volume{
					{
						Name: "my-vol",
						VolumeSource: corev1.VolumeSource{
							EmptyDir: &corev1.EmptyDirVolumeSource{},
						},
					},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		// Volume source should remain unchanged
		g.Expect(template.Spec.Volumes[0].EmptyDir).NotTo(gomega.BeNil())
		g.Expect(template.Spec.Volumes[0].ConfigMap).To(gomega.BeNil())
	})

	t.Run("does not affect non-matching volumes", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithConfigMapVolumeUpdate("target-vol", "new-cm"),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "app:v1"}},
				Volumes: []corev1.Volume{
					{
						Name: "other-vol",
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: "original-cm"},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(template.Spec.Volumes[0].ConfigMap.Name).To(gomega.Equal("original-cm"))
	})
}

func TestWithSecretVolumeUpdate(t *testing.T) {
	t.Run("updates existing secret volume reference", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithSecretVolumeUpdate("segment-config", "segment-config-abc1234567"),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "nginx", Image: "nginx:1.21"}},
				Volumes: []corev1.Volume{
					{
						Name: "segment-config",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{
								SecretName: "segment-config-old",
							},
						},
					},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(template.Spec.Volumes[0].Secret.SecretName).To(gomega.Equal("segment-config-abc1234567"))
	})

	t.Run("preserves other secret volume fields", func(t *testing.T) {
		g := gomega.NewWithT(t)
		optional := true
		p := NewPodOverlay(
			WithSecretVolumeUpdate("my-secret", "my-secret-new"),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "app:v1"}},
				Volumes: []corev1.Volume{
					{
						Name: "my-secret",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{
								SecretName: "my-secret-old",
								Optional:   &optional,
								Items: []corev1.KeyToPath{
									{Key: "key", Path: "key"},
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		vol := template.Spec.Volumes[0].Secret
		g.Expect(vol.SecretName).To(gomega.Equal("my-secret-new"))
		g.Expect(*vol.Optional).To(gomega.BeTrue(), "optional field should be preserved")
		g.Expect(vol.Items).To(gomega.HaveLen(1), "items should be preserved")
		g.Expect(vol.Items[0].Key).To(gomega.Equal("key"))
	})

	t.Run("ignores volumes without secret source", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithSecretVolumeUpdate("my-vol", "new-secret"),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "app:v1"}},
				Volumes: []corev1.Volume{
					{
						Name: "my-vol",
						VolumeSource: corev1.VolumeSource{
							EmptyDir: &corev1.EmptyDirVolumeSource{},
						},
					},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(template.Spec.Volumes[0].EmptyDir).NotTo(gomega.BeNil())
		g.Expect(template.Spec.Volumes[0].Secret).To(gomega.BeNil())
	})

	t.Run("does not affect non-matching volumes", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithSecretVolumeUpdate("target-vol", "new-secret"),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "app:v1"}},
				Volumes: []corev1.Volume{
					{
						Name: "other-vol",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{SecretName: "original-secret"},
						},
					},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(template.Spec.Volumes[0].Secret.SecretName).To(gomega.Equal("original-secret"))
	})

	t.Run("can update multiple secret volumes", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay(
			WithSecretVolumeUpdate("secret-a", "secret-a-new"),
			WithSecretVolumeUpdate("secret-b", "secret-b-new"),
		)

		template := &corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: "app:v1"}},
				Volumes: []corev1.Volume{
					{
						Name: "secret-a",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{SecretName: "secret-a-old"},
						},
					},
					{
						Name: "secret-b",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{SecretName: "secret-b-old"},
						},
					},
				},
			},
		}

		err := p.ApplyToPodTemplateSpec(template)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(template.Spec.Volumes[0].Secret.SecretName).To(gomega.Equal("secret-a-new"))
		g.Expect(template.Spec.Volumes[1].Secret.SecretName).To(gomega.Equal("secret-b-new"))
	})
}

// TestMergeContainerList_EnvOverride tests that overriding an env var by name
// replaces the entire EnvVar struct, preventing invalid combinations of value
// and valueFrom. See https://github.com/konflux-ci/konflux-ci/issues/7162.
func TestMergeContainerList_EnvOverride(t *testing.T) {
	t.Run("valueFrom base overridden by value overlay", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainer("app", &corev1.Container{
				Env: []corev1.EnvVar{
					{Name: "QUAY_TOKEN", Value: "literal-token"},
				},
			}),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "app",
								Image: "app:v1",
								Env: []corev1.EnvVar{
									{
										Name: "QUAY_TOKEN",
										ValueFrom: &corev1.EnvVarSource{
											SecretKeyRef: &corev1.SecretKeySelector{
												LocalObjectReference: corev1.LocalObjectReference{Name: "quay-secret"},
												Key:                  "token",
											},
										},
									},
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		env := deployment.Spec.Template.Spec.Containers[0].Env
		g.Expect(env).To(gomega.HaveLen(1))
		g.Expect(env[0].Name).To(gomega.Equal("QUAY_TOKEN"))
		g.Expect(env[0].Value).To(gomega.Equal("literal-token"))
		g.Expect(env[0].ValueFrom).To(gomega.BeNil(),
			"valueFrom must be nil when value is set")
	})

	t.Run("value base overridden by valueFrom overlay", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainer("app", &corev1.Container{
				Env: []corev1.EnvVar{
					{
						Name: "FOO",
						ValueFrom: &corev1.EnvVarSource{
							SecretKeyRef: &corev1.SecretKeySelector{
								LocalObjectReference: corev1.LocalObjectReference{Name: "my-secret"},
								Key:                  "foo-key",
							},
						},
					},
				},
			}),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "app",
								Image: "app:v1",
								Env: []corev1.EnvVar{
									{Name: "FOO", Value: "bar"},
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		env := deployment.Spec.Template.Spec.Containers[0].Env
		g.Expect(env).To(gomega.HaveLen(1))
		g.Expect(env[0].Name).To(gomega.Equal("FOO"))
		g.Expect(env[0].Value).To(gomega.BeEmpty(),
			"value must be empty when valueFrom is set")
		g.Expect(env[0].ValueFrom).NotTo(gomega.BeNil())
		g.Expect(env[0].ValueFrom.SecretKeyRef.Key).To(gomega.Equal("foo-key"))
	})

	t.Run("mixed replacements and appends with no invalid combinations", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainer("app", &corev1.Container{
				Env: []corev1.EnvVar{
					{Name: "ENV_A", Value: "new-a"},
					{Name: "ENV_C", Value: "new-c"},
				},
			}),
		)

		deployment := &appsv1.Deployment{
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "app",
								Image: "app:v1",
								Env: []corev1.EnvVar{
									{
										Name: "ENV_A",
										ValueFrom: &corev1.EnvVarSource{
											SecretKeyRef: &corev1.SecretKeySelector{
												LocalObjectReference: corev1.LocalObjectReference{Name: "secret"},
												Key:                  "a",
											},
										},
									},
									{Name: "ENV_B", Value: "keep-b"},
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		env := deployment.Spec.Template.Spec.Containers[0].Env
		g.Expect(env).To(gomega.HaveLen(3))

		envMap := make(map[string]corev1.EnvVar)
		for _, e := range env {
			envMap[e.Name] = e
		}

		// ENV_A replaced: value set, valueFrom cleared
		g.Expect(envMap["ENV_A"].Value).To(gomega.Equal("new-a"))
		g.Expect(envMap["ENV_A"].ValueFrom).To(gomega.BeNil())

		// ENV_B unchanged
		g.Expect(envMap["ENV_B"].Value).To(gomega.Equal("keep-b"))

		// ENV_C appended
		g.Expect(envMap["ENV_C"].Value).To(gomega.Equal("new-c"))

		// No env var should have both value and valueFrom
		for _, e := range env {
			hasValue := e.Value != ""
			hasValueFrom := e.ValueFrom != nil
			g.Expect(hasValue && hasValueFrom).To(gomega.BeFalse(),
				"env var %s has both value and valueFrom", e.Name)
		}
	})

	t.Run("overlay is reusable across multiple apply calls", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainer("app", &corev1.Container{
				Env: []corev1.EnvVar{
					{Name: "TOKEN", Value: "literal"},
				},
			}),
		)

		makeDeployment := func() *appsv1.Deployment {
			return &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name: "app",
									Env: []corev1.EnvVar{
										{
											Name: "TOKEN",
											ValueFrom: &corev1.EnvVarSource{
												SecretKeyRef: &corev1.SecretKeySelector{
													LocalObjectReference: corev1.LocalObjectReference{Name: "s"},
													Key:                  "k",
												},
											},
										},
									},
								},
							},
						},
					},
				},
			}
		}

		d1 := makeDeployment()
		err := p.ApplyToDeployment(d1)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(d1.Spec.Template.Spec.Containers[0].Env[0].Value).To(gomega.Equal("literal"))
		g.Expect(d1.Spec.Template.Spec.Containers[0].Env[0].ValueFrom).To(gomega.BeNil())

		d2 := makeDeployment()
		err = p.ApplyToDeployment(d2)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(d2.Spec.Template.Spec.Containers[0].Env[0].Value).To(gomega.Equal("literal"),
			"second apply must produce the same result")
		g.Expect(d2.Spec.Template.Spec.Containers[0].Env[0].ValueFrom).To(gomega.BeNil(),
			"second apply must produce the same result")
	})
}

// TestMergeEnvByName is a focused unit test for the mergeEnvByName helper,
// verifying its behavior in isolation from the full mergeContainerList flow.
func TestMergeEnvByName(t *testing.T) {
	t.Run("nil overlay is a no-op", func(t *testing.T) {
		g := gomega.NewWithT(t)

		base := &corev1.Container{
			Env: []corev1.EnvVar{
				{Name: "EXISTING", Value: "keep"},
			},
		}
		mergeEnvByName(base, nil)

		g.Expect(base.Env).To(gomega.HaveLen(1))
		g.Expect(base.Env[0].Name).To(gomega.Equal("EXISTING"))
		g.Expect(base.Env[0].Value).To(gomega.Equal("keep"))
	})

	t.Run("empty overlay is a no-op", func(t *testing.T) {
		g := gomega.NewWithT(t)

		base := &corev1.Container{
			Env: []corev1.EnvVar{
				{Name: "EXISTING", Value: "keep"},
			},
		}
		mergeEnvByName(base, []corev1.EnvVar{})

		g.Expect(base.Env).To(gomega.HaveLen(1))
		g.Expect(base.Env[0].Name).To(gomega.Equal("EXISTING"))
		g.Expect(base.Env[0].Value).To(gomega.Equal("keep"))
	})

	t.Run("base with no env vars gets all overlay vars appended", func(t *testing.T) {
		g := gomega.NewWithT(t)

		base := &corev1.Container{}
		overlay := []corev1.EnvVar{
			{Name: "NEW_A", Value: "a"},
			{Name: "NEW_B", Value: "b"},
		}
		mergeEnvByName(base, overlay)

		g.Expect(base.Env).To(gomega.HaveLen(2))
		g.Expect(base.Env[0].Name).To(gomega.Equal("NEW_A"))
		g.Expect(base.Env[0].Value).To(gomega.Equal("a"))
		g.Expect(base.Env[1].Name).To(gomega.Equal("NEW_B"))
		g.Expect(base.Env[1].Value).To(gomega.Equal("b"))
	})

	t.Run("replacement preserves position in the slice", func(t *testing.T) {
		g := gomega.NewWithT(t)

		base := &corev1.Container{
			Env: []corev1.EnvVar{
				{Name: "FIRST", Value: "1"},
				{Name: "TARGET", Value: "old"},
				{Name: "LAST", Value: "3"},
			},
		}
		overlay := []corev1.EnvVar{
			{Name: "TARGET", Value: "new"},
		}
		mergeEnvByName(base, overlay)

		g.Expect(base.Env).To(gomega.HaveLen(3))
		// TARGET must remain at index 1
		g.Expect(base.Env[0].Name).To(gomega.Equal("FIRST"))
		g.Expect(base.Env[1].Name).To(gomega.Equal("TARGET"))
		g.Expect(base.Env[1].Value).To(gomega.Equal("new"))
		g.Expect(base.Env[2].Name).To(gomega.Equal("LAST"))
	})

	t.Run("duplicate overlay names last one wins", func(t *testing.T) {
		g := gomega.NewWithT(t)

		base := &corev1.Container{
			Env: []corev1.EnvVar{
				{Name: "DUP", Value: "original"},
			},
		}
		overlay := []corev1.EnvVar{
			{Name: "DUP", Value: "first-overlay"},
			{Name: "DUP", Value: "second-overlay"},
		}
		mergeEnvByName(base, overlay)

		// Both overlay entries match the same base entry; the second
		// one overwrites the first, so last-write wins.
		g.Expect(base.Env).To(gomega.HaveLen(1))
		g.Expect(base.Env[0].Name).To(gomega.Equal("DUP"))
		g.Expect(base.Env[0].Value).To(gomega.Equal("second-overlay"))
	})
}

// TestApplyToPodTemplateSpec_ContainerDeletionBug tests for a regression where
// applying pod-level customizations (like ServiceAccountName) would accidentally
// delete all containers from the deployment.
//
// The bug was caused by the overlay PodSpec having Containers: nil, which
// serializes to "containers": null in JSON. Strategic merge interprets null
// as "delete this field", so the containers would be removed.
//
// The fix preserves containers by copying them from the template to the overlay
// before doing the strategic merge.
func TestApplyToPodTemplateSpec_ContainerDeletionBug(t *testing.T) {
	t.Run("pod-level customizations preserve containers", func(t *testing.T) {
		g := gomega.NewWithT(t)

		// Create overlay with only pod-level customizations (no container overlays)
		p := NewPodOverlay(
			WithServiceAccountName("custom-sa"),
		)

		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "test-app"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						ServiceAccountName: "default",
						Containers: []corev1.Container{
							{Name: "app", Image: "app:v1"},
							{Name: "sidecar", Image: "sidecar:v1"},
						},
						InitContainers: []corev1.Container{
							{Name: "init", Image: "init:v1"},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		spec := deployment.Spec.Template.Spec

		// Pod-level customization should be applied
		g.Expect(spec.ServiceAccountName).To(gomega.Equal("custom-sa"))

		// CRITICAL: Containers should NOT be deleted
		// This was the bug: containers would be nil after applying pod-level customizations
		g.Expect(spec.Containers).To(gomega.HaveLen(2), "containers should not be deleted")
		g.Expect(spec.Containers[0].Name).To(gomega.Equal("app"))
		g.Expect(spec.Containers[0].Image).To(gomega.Equal("app:v1"))
		g.Expect(spec.Containers[1].Name).To(gomega.Equal("sidecar"))
		g.Expect(spec.Containers[1].Image).To(gomega.Equal("sidecar:v1"))

		// InitContainers should also NOT be deleted
		g.Expect(spec.InitContainers).To(gomega.HaveLen(1), "initContainers should not be deleted")
		g.Expect(spec.InitContainers[0].Name).To(gomega.Equal("init"))
	})

	t.Run("no pod-level customizations preserve containers", func(t *testing.T) {
		g := gomega.NewWithT(t)

		// Create overlay with no pod-level customizations at all
		// (only container overlays)
		ctx := DeploymentContext{Replicas: 1}
		p := NewPodOverlay(
			WithContainerOpts("app", ctx, WithImage("app:v2")),
		)

		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "test-app"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{Name: "app", Image: "app:v1"},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		spec := deployment.Spec.Template.Spec

		// Container should be updated, not deleted
		g.Expect(spec.Containers).To(gomega.HaveLen(1))
		g.Expect(spec.Containers[0].Name).To(gomega.Equal("app"))
		g.Expect(spec.Containers[0].Image).To(gomega.Equal("app:v2"))
	})

	t.Run("combined pod and container customizations work together", func(t *testing.T) {
		g := gomega.NewWithT(t)

		// Create overlay with both pod-level and container-level customizations
		ctx := DeploymentContext{Replicas: 1}
		p := NewPodOverlay(
			WithServiceAccountName("custom-sa"),
			WithTolerations(corev1.Toleration{Key: "special", Operator: corev1.TolerationOpExists}),
			WithContainerOpts("app", ctx,
				WithImage("app:v2"),
				WithEnv(corev1.EnvVar{Name: "NEW_VAR", Value: "new-value"}),
			),
		)

		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "test-app"},
			Spec: appsv1.DeploymentSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						ServiceAccountName: "default",
						Containers: []corev1.Container{
							{
								Name:  "app",
								Image: "app:v1",
								Env:   []corev1.EnvVar{{Name: "EXISTING", Value: "existing"}},
							},
							{Name: "sidecar", Image: "sidecar:v1"},
						},
					},
				},
			},
		}

		err := p.ApplyToDeployment(deployment)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		spec := deployment.Spec.Template.Spec

		// Pod-level customizations applied
		g.Expect(spec.ServiceAccountName).To(gomega.Equal("custom-sa"))
		g.Expect(spec.Tolerations).To(gomega.HaveLen(1))

		// Containers preserved
		g.Expect(spec.Containers).To(gomega.HaveLen(2))

		// App container customizations applied
		appContainer := spec.Containers[0]
		g.Expect(appContainer.Image).To(gomega.Equal("app:v2"))
		// Should have both existing and new env vars
		g.Expect(appContainer.Env).To(gomega.HaveLen(2))

		// Sidecar unchanged
		g.Expect(spec.Containers[1].Image).To(gomega.Equal("sidecar:v1"))
	})
}

func TestApplyToCronJob(t *testing.T) {
	t.Run("nil CronJob is safe", func(t *testing.T) {
		g := gomega.NewWithT(t)
		p := NewPodOverlay()
		err := p.ApplyToCronJob(nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
	})

	t.Run("applies container resources to CronJob", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("worker", DeploymentContext{},
				WithResources(corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU: resource.MustParse("1"),
					},
				}),
			),
		)

		cj := &batchv1.CronJob{
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "worker", Image: "worker:v1"},
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToCronJob(cj)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
		g.Expect(container.Resources.Limits.Cpu().String()).To(gomega.Equal("1"))
		g.Expect(container.Image).To(gomega.Equal("worker:v1"))
	})

	t.Run("applies env vars to CronJob", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("worker", DeploymentContext{},
				WithEnv(corev1.EnvVar{Name: "FOO", Value: "bar"}),
			),
		)

		cj := &batchv1.CronJob{
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "worker", Image: "worker:v1"},
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToCronJob(cj)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
		g.Expect(container.Env).To(gomega.ContainElement(corev1.EnvVar{Name: "FOO", Value: "bar"}))
	})

	t.Run("preserves CronJob schedule and non-targeted containers", func(t *testing.T) {
		g := gomega.NewWithT(t)

		p := NewPodOverlay(
			WithContainerOpts("worker", DeploymentContext{},
				WithResources(corev1.ResourceRequirements{
					Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
				}),
			),
		)

		cj := &batchv1.CronJob{
			Spec: batchv1.CronJobSpec{
				Schedule: "0 * * * *",
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "worker", Image: "worker:v1"},
									{Name: "sidecar", Image: "sidecar:v1"},
								},
							},
						},
					},
				},
			},
		}

		err := p.ApplyToCronJob(cj)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(cj.Spec.Schedule).To(gomega.Equal("0 * * * *"))
		g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[1].Image).To(gomega.Equal("sidecar:v1"))
	})
}

func TestApplyCronJobContainerSpec(t *testing.T) {
	t.Run("nil spec is a no-op", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cj := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cj"},
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "worker", Image: "worker:v1"},
								},
							},
						},
					},
				},
			},
		}

		err := ApplyCronJobContainerSpec(cj, "worker", nil)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image).To(gomega.Equal("worker:v1"))
	})

	t.Run("applies resources from ContainerSpec", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cj := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cj"},
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "worker", Image: "worker:v1"},
								},
							},
						},
					},
				},
			},
		}

		spec := &konfluxv1alpha1.ContainerSpec{
			Resources: &corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("500m"),
					corev1.ResourceMemory: resource.MustParse("8Gi"),
				},
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("150m"),
					corev1.ResourceMemory: resource.MustParse("1Gi"),
				},
			},
		}

		err := ApplyCronJobContainerSpec(cj, "worker", spec)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
		g.Expect(container.Resources.Limits.Cpu().String()).To(gomega.Equal("500m"))
		g.Expect(container.Resources.Limits.Memory().String()).To(gomega.Equal("8Gi"))
		g.Expect(container.Resources.Requests.Cpu().String()).To(gomega.Equal("150m"))
		g.Expect(container.Resources.Requests.Memory().String()).To(gomega.Equal("1Gi"))
		g.Expect(container.Image).To(gomega.Equal("worker:v1"))
	})

	t.Run("missing container returns error", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cj := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cj"},
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "other"},
								},
							},
						},
					},
				},
			},
		}

		spec := &konfluxv1alpha1.ContainerSpec{
			Resources: &corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
			},
		}

		err := ApplyCronJobContainerSpec(cj, "worker", spec)
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("worker"))
		g.Expect(err.Error()).To(gomega.ContainSubstring("test-cj"))
	})

	t.Run("applies env vars from ContainerSpec", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cj := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cj"},
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "worker", Image: "worker:v1"},
								},
							},
						},
					},
				},
			},
		}

		spec := &konfluxv1alpha1.ContainerSpec{
			Env: []corev1.EnvVar{
				{Name: "CUSTOM_VAR", Value: "custom-value"},
			},
		}

		err := ApplyCronJobContainerSpec(cj, "worker", spec)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
		g.Expect(container.Env).To(gomega.ContainElement(
			corev1.EnvVar{Name: "CUSTOM_VAR", Value: "custom-value"}))
	})

	t.Run("applies resources and env together", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cj := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cj"},
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "worker", Image: "worker:v1"},
								},
							},
						},
					},
				},
			},
		}

		spec := &konfluxv1alpha1.ContainerSpec{
			Resources: &corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
			},
			Env: []corev1.EnvVar{
				{Name: "MODE", Value: "prod"},
			},
		}

		err := ApplyCronJobContainerSpec(cj, "worker", spec)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		container := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
		g.Expect(container.Resources.Limits.Cpu().String()).To(gomega.Equal("2"))
		g.Expect(container.Env).To(gomega.ContainElement(corev1.EnvVar{Name: "MODE", Value: "prod"}))
	})

	t.Run("preserves non-targeted containers", func(t *testing.T) {
		g := gomega.NewWithT(t)

		cj := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cj"},
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{
									{Name: "worker", Image: "worker:v1"},
									{Name: "sidecar", Image: "sidecar:v1",
										Resources: corev1.ResourceRequirements{
											Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
										},
									},
								},
							},
						},
					},
				},
			},
		}

		spec := &konfluxv1alpha1.ContainerSpec{
			Resources: &corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")},
			},
		}

		err := ApplyCronJobContainerSpec(cj, "worker", spec)
		g.Expect(err).NotTo(gomega.HaveOccurred())

		g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Resources.Limits.Cpu().String()).To(gomega.Equal("4"))
		sidecar := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[1]
		g.Expect(sidecar.Image).To(gomega.Equal("sidecar:v1"))
		g.Expect(sidecar.Resources.Limits.Cpu().String()).To(gomega.Equal("100m"))
	})
}

func TestValidateCronJobContainer(t *testing.T) {
	makeCronJob := func(containerNames ...string) *batchv1.CronJob {
		containers := make([]corev1.Container, 0, len(containerNames))
		for _, name := range containerNames {
			containers = append(containers, corev1.Container{Name: name})
		}
		return &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "test-cj"},
			Spec: batchv1.CronJobSpec{
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{Containers: containers},
						},
					},
				},
			},
		}
	}

	t.Run("returns nil when container exists", func(t *testing.T) {
		g := gomega.NewWithT(t)
		g.Expect(ValidateCronJobContainer(makeCronJob("worker", "sidecar"), "worker")).To(gomega.Succeed())
	})

	t.Run("returns error when container is missing", func(t *testing.T) {
		g := gomega.NewWithT(t)
		err := ValidateCronJobContainer(makeCronJob("other"), "worker")
		g.Expect(err).To(gomega.HaveOccurred())
		g.Expect(err.Error()).To(gomega.ContainSubstring("worker"))
		g.Expect(err.Error()).To(gomega.ContainSubstring("test-cj"))
	})

	t.Run("returns error when no containers exist", func(t *testing.T) {
		g := gomega.NewWithT(t)
		g.Expect(ValidateCronJobContainer(makeCronJob(), "worker")).To(gomega.MatchError(gomega.ContainSubstring("worker")))
	})
}
