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
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/common"
	"github.com/konflux-ci/konflux-ci/operator/pkg/contenthash"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

// tektonResultsCASecretRef returns the configured CA source for the Results
// route. Results is a core backend with no enabled flag, so the reference is
// read straight off the spec.
func tektonResultsCASecretRef(ui *konfluxv1alpha1.KonfluxUI) *konfluxv1alpha1.CABundleSecretReference {
	results := ui.Spec.GetProxy().TektonResults
	if results == nil {
		return nil
	}
	return results.CABundleSecretRef
}

// reconcileTektonResultsCA publishes the configured CA certificates for the
// Results route in the UI namespace. Errors leave the last applied bundle and
// Deployment intact.
func (r *KonfluxUIReconciler) reconcileTektonResultsCA(ctx context.Context, tc *tracking.Client, ui *konfluxv1alpha1.KonfluxUI) (string, error) {
	ref := tektonResultsCASecretRef(ui)
	if ref == nil {
		return "", nil
	}
	if ref.Namespace == "" || ref.Name == "" || ref.Key == "" {
		return "", fmt.Errorf("tektonResults caBundleSecretRef requires namespace, name, and key")
	}

	reader := r.SecretReader
	if reader == nil {
		reader = r.Client
	}
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, secret); err != nil {
		return "", fmt.Errorf("failed to read Tekton Results CA Secret %s/%s: %w", ref.Namespace, ref.Name, err)
	}
	bundle := secret.Data[ref.Key]
	if bundle == nil {
		return "", fmt.Errorf("key not found in Secret %s/%s", ref.Namespace, ref.Name)
	}
	if err := validateCABundle(bundle); err != nil {
		return "", fmt.Errorf("invalid Tekton Results CA Secret %s/%s key %q: %w", ref.Namespace, ref.Name, ref.Key, err)
	}

	configMap := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: configMapKind},
		ObjectMeta: metav1.ObjectMeta{
			Name:      tektonResultsCAConfigMapName,
			Namespace: uiNamespace,
		},
		Data: map[string]string{common.TrustedCADefaultFileVolumePath: string(bundle)},
	}
	if err := tc.ApplyOwned(ctx, configMap); err != nil {
		return "", fmt.Errorf("apply Tekton Results CA ConfigMap: %w", err)
	}
	// Hash the selected bytes rather than rereading the ConfigMap through the
	// cache, which may still hold its previous contents.
	return contenthash.String(string(bundle)), nil
}

func (r *KonfluxUIReconciler) mapTektonResultsCASecretToUI(ctx context.Context, obj client.Object) []ctrl.Request {
	secret, ok := obj.(*corev1.Secret)
	if !ok {
		return nil
	}
	ui := &konfluxv1alpha1.KonfluxUI{}
	if err := r.Get(ctx, client.ObjectKey{Name: CRName}, ui); err != nil {
		return nil
	}
	ref := tektonResultsCASecretRef(ui)
	if ref == nil || ref.Namespace != secret.Namespace || ref.Name != secret.Name {
		return nil
	}
	return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
}

// mapTektonResultsCAConfigMapToUI reconciles changes to the published bundle.
func (r *KonfluxUIReconciler) mapTektonResultsCAConfigMapToUI(_ context.Context, obj client.Object) []ctrl.Request {
	_, ok := obj.(*corev1.ConfigMap)
	if !ok || obj.GetNamespace() != uiNamespace || obj.GetName() != tektonResultsCAConfigMapName {
		return nil
	}
	return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
}

// applyTektonResultsCA points the proxy at the published bundle and rolls it
// when the contents change. An empty hash means no bundle is configured, so
// the init script keeps its previous behaviour.
//
// The env var is set here rather than in buildProxyOverlay because the init
// container reads it to decide whether verification is mandatory, and the
// annotation and the variable have to move together.
func applyTektonResultsCA(deployment *appsv1.Deployment, hash string) {
	if deployment.Name != proxyDeploymentName {
		return
	}
	if hash == "" {
		delete(deployment.Spec.Template.Annotations, tektonResultsCAHashAnnotation)
		return
	}
	if deployment.Spec.Template.Annotations == nil {
		deployment.Spec.Template.Annotations = map[string]string{}
	}
	deployment.Spec.Template.Annotations[tektonResultsCAHashAnnotation] = hash

	for i := range deployment.Spec.Template.Spec.InitContainers {
		container := &deployment.Spec.Template.Spec.InitContainers[i]
		if container.Name != generateProxyConfigContainerName {
			continue
		}
		for j := range container.Env {
			if container.Env[j].Name == tektonResultsCAPathEnv {
				container.Env[j].Value = tektonResultsCAPath
				return
			}
		}
		container.Env = append(container.Env, corev1.EnvVar{
			Name:  tektonResultsCAPathEnv,
			Value: tektonResultsCAPath,
		})
		return
	}
}
