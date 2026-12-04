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
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

const (
	etcdShieldName         = "etcd-shield"
	etcdShieldConfigVolume = "config"
	etcdShieldConfigKey    = "config.yaml"
	etcdShieldConfigMount  = "/etc/etcd-shield"
)

// etcdShieldUsesAdmissionAlert checks the deployed shield's configuration.
// The ConfigMap name is generated and must be read from the Deployment.
func etcdShieldUsesAdmissionAlert(ctx context.Context, reader client.Reader) (bool, error) {
	var deployment appsv1.Deployment
	if err := reader.Get(ctx, client.ObjectKey{Namespace: etcdShieldName, Name: etcdShieldName}, &deployment); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, errors.New("unable to read etcd-shield deployment")
	}
	if deployment.Spec.Replicas != nil && *deployment.Spec.Replicas == 0 {
		return false, nil
	}

	configName := etcdShieldConfigMapName(deployment.Spec.Template.Spec)
	if configName == "" {
		return false, nil
	}
	var configMap corev1.ConfigMap
	if err := reader.Get(ctx, client.ObjectKey{Namespace: etcdShieldName, Name: configName}, &configMap); err != nil {
		return false, errors.New("unable to read etcd-shield configuration")
	}
	data := configMap.Data[etcdShieldConfigKey]
	if data == "" {
		return false, errors.New("missing etcd-shield configuration")
	}

	var config struct {
		Prometheus struct {
			Address   string `json:"address"`
			AlertName string `json:"alertName"`
		} `json:"prometheus"`
	}
	if err := yaml.Unmarshal([]byte(data), &config); err != nil {
		return false, errors.New("invalid etcd-shield configuration")
	}
	// The configured address is a compatibility check. The poller always uses
	// its own trusted endpoint and credentials.
	return config.Prometheus.AlertName == etcdShieldAlertName &&
		strings.TrimSuffix(config.Prometheus.Address, "/") == etcdShieldPrometheusURL, nil
}

func etcdShieldConfigMapName(pod corev1.PodSpec) string {
	containerIndex := slices.IndexFunc(pod.Containers, func(container corev1.Container) bool {
		return container.Name == etcdShieldName
	})
	if containerIndex == -1 {
		return ""
	}
	if !slices.ContainsFunc(pod.Containers[containerIndex].VolumeMounts, func(mount corev1.VolumeMount) bool {
		return mount.Name == etcdShieldConfigVolume && strings.TrimSuffix(mount.MountPath, "/") == etcdShieldConfigMount
	}) {
		return ""
	}
	for _, volume := range pod.Volumes {
		if volume.Name == etcdShieldConfigVolume && volume.ConfigMap != nil {
			return volume.ConfigMap.Name
		}
	}
	return ""
}
