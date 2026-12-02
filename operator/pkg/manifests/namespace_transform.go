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

package manifests

import (
	"fmt"
	"reflect"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const namespaceNameLabel = "kubernetes.io/metadata.name"
const certManagerInjectCAFromAnnotation = "cert-manager.io/inject-ca-from"

// managedNamespaces contains namespace names owned by operand reconcilers.
// Dependency namespaces such as cert-manager and Tekton namespaces are
// intentionally excluded and must never be rewritten.
var managedNamespaces = sets.New(
	"build-service",
	"default-tenant",
	"enterprise-contract-service",
	"image-controller",
	"integration-service",
	"kind-registry",
	"konflux-cli",
	"konflux-info",
	"konflux-ui",
	"namespace-lister",
	"release-service",
	"segment-bridge",
)

// unprefixedNamespaces contains managed namespaces that are part of the
// public cluster API. Build task bundles reference them by their canonical
// names, so a per-installation prefix must not rewrite them.
var unprefixedNamespaces = sets.New(
	"konflux-info",
)

// EffectiveNamespace returns the namespace for a managed component after
// applying the installation's immutable namespace prefix.
func EffectiveNamespace(prefix, base string) (string, error) {
	if !managedNamespaces.Has(base) {
		return "", fmt.Errorf("unsupported managed namespace %q", base)
	}
	if unprefixedNamespaces.Has(base) {
		return base, nil
	}
	effective := prefix + base
	if len(effective) > 63 {
		return "", fmt.Errorf("effective namespace %q exceeds 63 characters", effective)
	}
	return effective, nil
}

// TransformNamespacePrefix rewrites managed namespaces and service DNS names
// on a deep copy of an embedded manifest object. An empty prefix returns the
// object unchanged.
func TransformNamespacePrefix(obj client.Object, prefix string) error {
	if prefix == "" {
		return nil
	}

	replacements := make(map[string]string, managedNamespaces.Len()-unprefixedNamespaces.Len())
	for base := range managedNamespaces {
		if unprefixedNamespaces.Has(base) {
			continue
		}
		effective, err := EffectiveNamespace(prefix, base)
		if err != nil {
			return err
		}
		replacements[base] = effective
	}

	if namespace, ok := obj.(*corev1.Namespace); ok {
		if replacement, exists := replacements[namespace.Name]; exists {
			namespace.SetName(replacement)
		}
	}

	if current := obj.GetNamespace(); current != "" {
		if replacement, exists := replacements[current]; exists {
			obj.SetNamespace(replacement)
		}
	}

	rewriteCertManagerInjectCAFromAnnotation(obj, replacements)
	transformNetworkPolicyNamespaceSelectors(obj, replacements)
	rewriteNamespaceStrings(reflect.ValueOf(obj).Elem(), replacements)
	return nil
}

func rewriteCertManagerInjectCAFromAnnotation(obj client.Object, replacements map[string]string) {
	annotations := obj.GetAnnotations()
	value, exists := annotations[certManagerInjectCAFromAnnotation]
	if !exists {
		return
	}

	namespace, resourceName, found := strings.Cut(value, "/")
	if !found {
		return
	}
	if replacement, exists := replacements[namespace]; exists {
		annotations[certManagerInjectCAFromAnnotation] = replacement + "/" + resourceName
		obj.SetAnnotations(annotations)
	}
}

func transformNetworkPolicyNamespaceSelectors(obj client.Object, replacements map[string]string) {
	policy, ok := obj.(*networkingv1.NetworkPolicy)
	if !ok {
		return
	}
	for index := range policy.Spec.Ingress {
		rewriteNetworkPolicyPeers(policy.Spec.Ingress[index].From, replacements)
	}
	for index := range policy.Spec.Egress {
		rewriteNetworkPolicyPeers(policy.Spec.Egress[index].To, replacements)
	}
}

func rewriteNetworkPolicyPeers(peers []networkingv1.NetworkPolicyPeer, replacements map[string]string) {
	for index := range peers {
		if peers[index].NamespaceSelector != nil {
			rewriteNamespaceLabelSelector(peers[index].NamespaceSelector, replacements)
		}
	}
}

func rewriteNamespaceLabelSelector(selector *metav1.LabelSelector, replacements map[string]string) {
	if value, exists := selector.MatchLabels[namespaceNameLabel]; exists {
		if replacement, found := replacements[value]; found {
			selector.MatchLabels[namespaceNameLabel] = replacement
		}
	}
	for _, requirement := range selector.MatchExpressions {
		if requirement.Key != namespaceNameLabel {
			continue
		}
		for index, value := range requirement.Values {
			if replacement, found := replacements[value]; found {
				requirement.Values[index] = replacement
			}
		}
	}
}

func rewriteNamespaceStrings(value reflect.Value, replacements map[string]string) {
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !value.IsNil() {
			rewriteNamespaceStrings(value.Elem(), replacements)
		}
	case reflect.Slice, reflect.Array:
		for index := range value.Len() {
			rewriteNamespaceStrings(value.Index(index), replacements)
		}
	case reflect.Map:
		iter := value.MapRange()
		for iter.Next() {
			mapValue := iter.Value()
			if mapValue.Kind() == reflect.Interface {
				mapValue = mapValue.Elem()
			}
			if mapValue.Kind() == reflect.String {
				if iter.Key().Kind() == reflect.String && iter.Key().String() == "namespace" {
					if replacement, exists := replacements[mapValue.String()]; exists {
						value.SetMapIndex(iter.Key(), reflect.ValueOf(replacement))
						continue
					}
				}
				value.SetMapIndex(iter.Key(), reflect.ValueOf(rewriteString(mapValue.String(), replacements)))
				continue
			}
			rewriteNamespaceStrings(mapValue, replacements)
		}
	case reflect.Struct:
		for field := range value.NumField() {
			fieldValue := value.Field(field)
			if !fieldValue.CanSet() {
				continue
			}
			if fieldHasJSONName(value.Type().Field(field), "namespace") && fieldValue.Kind() == reflect.String {
				if replacement, exists := replacements[fieldValue.String()]; exists {
					fieldValue.SetString(replacement)
				}
				continue
			}
			rewriteNamespaceStrings(fieldValue, replacements)
		}
	case reflect.String:
		if value.CanSet() {
			value.SetString(rewriteString(value.String(), replacements))
		}
	}
}

func fieldHasJSONName(field reflect.StructField, name string) bool {
	tag := field.Tag.Get("json")
	if tag == "" {
		return false
	}
	return strings.Split(tag, ",")[0] == name
}

func rewriteString(value string, replacements map[string]string) string {
	for base, effective := range replacements {
		value = strings.ReplaceAll(value, "."+base+".svc", "."+effective+".svc")
		value = strings.ReplaceAll(value, "."+base+":", "."+effective+":")
		if strings.HasSuffix(value, "."+base) {
			value = value[:len(value)-len(base)] + effective
		}
	}
	return value
}
