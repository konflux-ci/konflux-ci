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

package info

import (
	"context"
	"errors"
	"testing"

	"github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestEtcdShieldUsesAdmissionAlert(t *testing.T) {
	for _, tc := range []struct {
		name              string
		mutateDeployment  func(*appsv1.Deployment)
		mutateConfigMap   func(*corev1.ConfigMap)
		missingDeployment bool
		missingConfigMap  bool
		forbiddenObject   string
		wantEnabled       bool
		wantError         string
	}{
		{name: "matching configuration in referenced hashed ConfigMap", wantEnabled: true},
		{
			name: "expected address with trailing slash",
			mutateConfigMap: func(configMap *corev1.ConfigMap) {
				configMap.Data[etcdShieldConfigKey] += "/"
			},
			wantEnabled: true,
		},
		{name: "shield is not deployed", missingDeployment: true},
		{
			name: "shield is scaled to zero",
			mutateDeployment: func(deployment *appsv1.Deployment) {
				deployment.Spec.Replicas = ptr.To[int32](0)
			},
		},
		{
			name: "configuration volume is not mounted",
			mutateDeployment: func(deployment *appsv1.Deployment) {
				deployment.Spec.Template.Spec.Containers[0].VolumeMounts = nil
			},
		},
		{
			name: "mounted volume does not reference a ConfigMap",
			mutateDeployment: func(deployment *appsv1.Deployment) {
				deployment.Spec.Template.Spec.Volumes[0].VolumeSource = corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				}
			},
		},
		{
			name: "shield uses another alert",
			mutateConfigMap: func(configMap *corev1.ConfigMap) {
				configMap.Data[etcdShieldConfigKey] = "prometheus:\n  alertName: OtherAlert\n  address: " + etcdShieldPrometheusURL
			},
		},
		{
			name: "shield uses another monitoring endpoint",
			mutateConfigMap: func(configMap *corev1.ConfigMap) {
				configMap.Data[etcdShieldConfigKey] = "prometheus:\n  alertName: " + etcdShieldAlertName + "\n  address: https://prometheus.example.invalid"
			},
		},
		{
			name:             "referenced ConfigMap has not been created",
			missingConfigMap: true,
			wantError:        "unable to read etcd-shield configuration",
		},
		{
			name: "referenced ConfigMap lacks config.yaml",
			mutateConfigMap: func(configMap *corev1.ConfigMap) {
				delete(configMap.Data, etcdShieldConfigKey)
			},
			wantError: "missing etcd-shield configuration",
		},
		{
			name: "configuration contains malformed YAML",
			mutateConfigMap: func(configMap *corev1.ConfigMap) {
				configMap.Data[etcdShieldConfigKey] = "prometheus: [private-config-value"
			},
			wantError: "invalid etcd-shield configuration",
		},
		{
			name:            "reading Deployment fails",
			forbiddenObject: etcdShieldName,
			wantError:       "unable to read etcd-shield deployment",
		},
		{
			name:            "reading ConfigMap fails",
			forbiddenObject: etcdShieldTestConfigName,
			wantError:       "unable to read etcd-shield configuration",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			deployment, configMap := etcdShieldDiscoveryFixtures()
			builder := fake.NewClientBuilder()
			if !tc.missingDeployment {
				if tc.mutateDeployment != nil {
					tc.mutateDeployment(deployment)
				}
				builder.WithObjects(deployment)
			}
			if !tc.missingConfigMap {
				if tc.mutateConfigMap != nil {
					tc.mutateConfigMap(configMap)
				}
				builder.WithObjects(configMap)
			}
			if tc.forbiddenObject != "" {
				builder.WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, underlying client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if key.Name == tc.forbiddenObject {
							return apierrors.NewForbidden(schema.GroupResource{}, key.Name, errors.New("internal API error"))
						}
						return underlying.Get(ctx, key, obj, opts...)
					},
				})
			}

			enabled, err := etcdShieldUsesAdmissionAlert(t.Context(), builder.Build())
			g.Expect(enabled).To(gomega.Equal(tc.wantEnabled))
			if tc.wantError == "" {
				g.Expect(err).NotTo(gomega.HaveOccurred())
			} else {
				g.Expect(err).To(gomega.MatchError(tc.wantError))
			}
		})
	}
}
