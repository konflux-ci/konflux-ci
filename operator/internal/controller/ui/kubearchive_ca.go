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
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/common"
	"github.com/konflux-ci/konflux-ci/operator/pkg/contenthash"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const kubeArchiveCAVolumeName = "kubearchive-ca"

func kubeArchiveCASecretRef(ui *konfluxv1alpha1.KonfluxUI) *konfluxv1alpha1.CABundleSecretReference {
	proxy := ui.Spec.GetProxy()
	if proxy.Endpoints == nil || proxy.Endpoints.KubeArchive == nil || !proxy.Endpoints.KubeArchive.Enabled {
		return nil
	}
	return proxy.Endpoints.KubeArchive.CABundleSecretRef
}

// reconcileKubeArchiveCA publishes only the selected public CA certificates in
// the UI namespace. Errors leave the last applied bundle and Deployment intact.
func (r *KonfluxUIReconciler) reconcileKubeArchiveCA(ctx context.Context, tc *tracking.Client, ui *konfluxv1alpha1.KonfluxUI) (string, error) {
	ref := kubeArchiveCASecretRef(ui)
	if ref == nil {
		return "", nil
	}
	if ref.Namespace == "" || ref.Name == "" || ref.Key == "" {
		return "", fmt.Errorf("KubeArchive caBundleSecretRef requires namespace, name, and key")
	}

	reader := r.SecretReader
	if reader == nil {
		reader = r.Client
	}
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, secret); err != nil {
		return "", fmt.Errorf("read KubeArchive CA Secret %s/%s: %w", ref.Namespace, ref.Name, err)
	}
	bundle := secret.Data[ref.Key]
	if err := validateKubeArchiveCABundle(bundle); err != nil {
		return "", fmt.Errorf("invalid KubeArchive CA Secret %s/%s key %q: %w", ref.Namespace, ref.Name, ref.Key, err)
	}

	configMap := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubeArchiveCAConfigMapName,
			Namespace: uiNamespace,
		},
		Data: map[string]string{common.TrustedCADefaultFileVolumePath: string(bundle)},
	}
	if err := tc.ApplyOwned(ctx, configMap); err != nil {
		return "", fmt.Errorf("apply KubeArchive CA ConfigMap: %w", err)
	}
	// Use the selected bytes rather than rereading the newly written ConfigMap
	// through the cache, which may still contain its previous contents.
	return contenthash.String(string(bundle)), nil
}

func validateKubeArchiveCABundle(bundle []byte) error {
	rest := bytes.TrimSpace(bundle)
	if len(rest) == 0 {
		return fmt.Errorf("CA bundle is empty")
	}
	for len(rest) > 0 {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN CERTIFICATE-----")) {
			return fmt.Errorf("CA bundle must contain only PEM certificates")
		}
		block, remaining := pem.Decode(rest)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return fmt.Errorf("CA bundle contains invalid certificate PEM")
		}
		// pem.Decode can skip a malformed block to find a later valid one.
		// Reject skipped blocks rather than publishing unchecked input.
		if bytes.Count(rest[:len(rest)-len(remaining)], []byte("-----BEGIN ")) != 1 {
			return fmt.Errorf("CA bundle contains invalid certificate PEM")
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return fmt.Errorf("parse CA certificate: %w", err)
		}
		if !certificate.IsCA {
			return fmt.Errorf("CA bundle contains a certificate that is not a CA")
		}
		rest = bytes.TrimSpace(remaining)
	}
	return nil
}

func (r *KonfluxUIReconciler) mapKubeArchiveCASecretToUI(ctx context.Context, obj client.Object) []ctrl.Request {
	secret, ok := obj.(*corev1.Secret)
	if !ok {
		return nil
	}
	ui := &konfluxv1alpha1.KonfluxUI{}
	if err := r.Get(ctx, client.ObjectKey{Name: CRName}, ui); err != nil {
		return nil
	}
	ref := kubeArchiveCASecretRef(ui)
	if ref == nil || ref.Namespace != secret.Namespace || ref.Name != secret.Name {
		return nil
	}
	return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
}

func applyKubeArchiveCAMount(deployment *appsv1.Deployment, hash string) error {
	pod := &deployment.Spec.Template.Spec
	if hash != "" {
		volume := kubernetes.FindVolume(pod.Volumes, kubeArchiveCAVolumeName)
		if volume == nil || volume.ConfigMap == nil {
			return fmt.Errorf("KubeArchive CA ConfigMap volume not found on deployment %s", deployment.Name)
		}
		// A configured source must never silently fall back to another trust
		// source if its published ConfigMap is temporarily unavailable.
		volume.ConfigMap.Optional = ptr.To(false)
		if deployment.Spec.Template.Annotations == nil {
			deployment.Spec.Template.Annotations = map[string]string{}
		}
		deployment.Spec.Template.Annotations[kubeArchiveCAHashAnnotation] = hash
		return nil
	}

	delete(deployment.Spec.Template.Annotations, kubeArchiveCAHashAnnotation)
	pod.Volumes = slices.DeleteFunc(pod.Volumes, func(volume corev1.Volume) bool {
		return volume.Name == kubeArchiveCAVolumeName
	})
	for i := range pod.InitContainers {
		pod.InitContainers[i].VolumeMounts = slices.DeleteFunc(pod.InitContainers[i].VolumeMounts, func(mount corev1.VolumeMount) bool {
			return mount.Name == kubeArchiveCAVolumeName
		})
	}
	for i := range pod.Containers {
		pod.Containers[i].VolumeMounts = slices.DeleteFunc(pod.Containers[i].VolumeMounts, func(mount corev1.VolumeMount) bool {
			return mount.Name == kubeArchiveCAVolumeName
		})
	}
	return nil
}
