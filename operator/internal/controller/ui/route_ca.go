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

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/common"
	"github.com/konflux-ci/konflux-ci/operator/pkg/contenthash"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

// routeCA describes the trust anchor for one proxy route. Publishing a bundle,
// watching its sources and rolling the proxy are the same for every route, so a
// route differs only in the values below.
type routeCA struct {
	// field names the CRD field reported when a reference is incomplete, so
	// the error points at what an operator has to fix.
	field string
	// name labels the route in the remaining errors.
	name string
	// configMapName is the bundle published in the UI namespace.
	configMapName string
	// hashAnnotation rolls the proxy pods when the bundle changes.
	hashAnnotation string
	// pathEnv and path tell the init container where the bundle is mounted.
	// Both are empty for a route that needs no path of its own.
	pathEnv string
	path    string
	// secretRef returns the configured reference, or nil when the route has
	// none, is disabled, or is absent from the spec.
	secretRef func(*konfluxv1alpha1.KonfluxUI) *konfluxv1alpha1.CABundleSecretReference
}

var kubeArchiveRouteCA = routeCA{
	field:          "KubeArchive",
	name:           "KubeArchive",
	configMapName:  kubeArchiveCAConfigMapName,
	hashAnnotation: kubeArchiveCAHashAnnotation,
	secretRef: func(ui *konfluxv1alpha1.KonfluxUI) *konfluxv1alpha1.CABundleSecretReference {
		proxy := ui.Spec.GetProxy()
		if proxy.Endpoints == nil || proxy.Endpoints.KubeArchive == nil || !proxy.Endpoints.KubeArchive.Enabled {
			return nil
		}
		return proxy.Endpoints.KubeArchive.CABundleSecretRef
	},
}

var tektonResultsRouteCA = routeCA{
	field:          "tektonResults",
	name:           "Tekton Results",
	configMapName:  tektonResultsCAConfigMapName,
	hashAnnotation: tektonResultsCAHashAnnotation,
	pathEnv:        tektonResultsCAPathEnv,
	path:           tektonResultsCAPath,
	secretRef: func(ui *konfluxv1alpha1.KonfluxUI) *konfluxv1alpha1.CABundleSecretReference {
		results := ui.Spec.GetProxy().TektonResults
		if results == nil {
			return nil
		}
		return results.CABundleSecretRef
	},
}

var kiteRouteCA = routeCA{
	field:          "kite",
	name:           "Kite",
	configMapName:  kiteCAConfigMapName,
	hashAnnotation: kiteCAHashAnnotation,
	pathEnv:        kiteCAPathEnv,
	path:           kiteCAPath,
	secretRef: func(ui *konfluxv1alpha1.KonfluxUI) *konfluxv1alpha1.CABundleSecretReference {
		proxy := ui.Spec.GetProxy()
		if proxy.Endpoints == nil || proxy.Endpoints.Kite == nil || !proxy.Endpoints.Kite.Enabled {
			return nil
		}
		return proxy.Endpoints.Kite.CABundleSecretRef
	},
}

// reconcileRouteCA publishes only the selected public CA certificates in the UI
// namespace. Errors leave the last applied bundle and Deployment intact.
func (r *KonfluxUIReconciler) reconcileRouteCA(
	ctx context.Context, tc *tracking.Client, ui *konfluxv1alpha1.KonfluxUI, route routeCA,
) (string, error) {
	ref := route.secretRef(ui)
	if ref == nil {
		return "", nil
	}
	if ref.Namespace == "" || ref.Name == "" || ref.Key == "" {
		return "", fmt.Errorf("%s caBundleSecretRef requires namespace, name, and key", route.field)
	}

	reader := r.SecretReader
	if reader == nil {
		reader = r.Client
	}
	secret := &corev1.Secret{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, secret); err != nil {
		return "", fmt.Errorf("failed to read %s CA Secret %s/%s: %w", route.name, ref.Namespace, ref.Name, err)
	}
	bundle := secret.Data[ref.Key]
	if bundle == nil {
		return "", fmt.Errorf("key not found in Secret %s/%s", ref.Namespace, ref.Name)
	}
	if err := validateCABundle(bundle); err != nil {
		return "", fmt.Errorf(
			"invalid %s CA Secret %s/%s key %q: %w", route.name, ref.Namespace, ref.Name, ref.Key, err,
		)
	}

	configMap := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: configMapKind},
		ObjectMeta: metav1.ObjectMeta{
			Name:      route.configMapName,
			Namespace: uiNamespace,
		},
		Data: map[string]string{common.TrustedCADefaultFileVolumePath: string(bundle)},
	}
	if err := tc.ApplyOwned(ctx, configMap); err != nil {
		return "", fmt.Errorf("apply %s CA ConfigMap: %w", route.name, err)
	}
	// Hash the selected bytes rather than rereading the ConfigMap through the
	// cache, which may still hold its previous contents.
	return contenthash.String(string(bundle)), nil
}

// validateCABundle rejects anything that is not a bundle of PEM CA
// certificates. Shared by every proxy route that publishes a trust anchor.
func validateCABundle(bundle []byte) error {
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

// mapCASecretToUI reconciles the UI when the route's source Secret changes.
func (r *KonfluxUIReconciler) mapCASecretToUI(route routeCA) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []ctrl.Request {
		secret, ok := obj.(*corev1.Secret)
		if !ok {
			return nil
		}
		ui := &konfluxv1alpha1.KonfluxUI{}
		if err := r.Get(ctx, client.ObjectKey{Name: CRName}, ui); err != nil {
			return nil
		}
		ref := route.secretRef(ui)
		if ref == nil || ref.Namespace != secret.Namespace || ref.Name != secret.Name {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
	}
}

// mapCAConfigMapToUI reconciles the UI when the published bundle changes.
func (r *KonfluxUIReconciler) mapCAConfigMapToUI(route routeCA) handler.MapFunc {
	return func(_ context.Context, obj client.Object) []ctrl.Request {
		_, ok := obj.(*corev1.ConfigMap)
		if !ok || obj.GetNamespace() != uiNamespace || obj.GetName() != route.configMapName {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
	}
}

// applyRouteCA points the proxy at the published bundle and rolls it when the
// contents change. An empty hash means no bundle is configured, so the init
// script keeps its previous behaviour.
//
// A route carrying a pathEnv has it set here rather than in buildProxyOverlay,
// because the init container reads it to decide whether verification is
// mandatory, and the annotation and the variable have to move together.
func applyRouteCA(deployment *appsv1.Deployment, route routeCA, hash string) {
	if deployment.Name != proxyDeploymentName {
		return
	}
	if hash == "" {
		delete(deployment.Spec.Template.Annotations, route.hashAnnotation)
		return
	}
	if deployment.Spec.Template.Annotations == nil {
		deployment.Spec.Template.Annotations = map[string]string{}
	}
	deployment.Spec.Template.Annotations[route.hashAnnotation] = hash

	if route.pathEnv == "" {
		return
	}
	for i := range deployment.Spec.Template.Spec.InitContainers {
		container := &deployment.Spec.Template.Spec.InitContainers[i]
		if container.Name != generateProxyConfigContainerName {
			continue
		}
		for j := range container.Env {
			if container.Env[j].Name == route.pathEnv {
				container.Env[j].Value = route.path
				return
			}
		}
		container.Env = append(container.Env, corev1.EnvVar{
			Name:  route.pathEnv,
			Value: route.path,
		})
		return
	}
}
