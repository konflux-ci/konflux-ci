package manifests

import (
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
)

func TestAllComponents(t *testing.T) {
	components := AllComponents()
	if len(components) != 15 {
		t.Errorf("expected 15 components, got %d", len(components))
	}
}

func TestGetManifest(t *testing.T) {
	tests := []struct {
		component Component
		wantErr   bool
	}{
		{ApplicationAPI, false},
		{BuildService, false},
		{CertManager, false},
		{CLI, false},
		{DefaultTenant, false},
		{EnterpriseContract, false},
		{ImageController, false},
		{Integration, false},
		{NamespaceLister, false},
		{RBAC, false},
		{Release, false},
		{UI, false},
		{Info, false},
		{Registry, false},
		{SegmentBridge, false},
		{Component("nonexistent"), true},
	}

	for _, tt := range tests {
		t.Run(string(tt.component), func(t *testing.T) {
			content, err := GetManifest(tt.component)
			if (err != nil) != tt.wantErr {
				t.Errorf("GetManifest(%s) error = %v, wantErr %v", tt.component, err, tt.wantErr)
				return
			}
			if !tt.wantErr && len(content) == 0 {
				t.Errorf("GetManifest(%s) returned empty content", tt.component)
			}
		})
	}
}

func TestGetAllManifests(t *testing.T) {
	manifests, err := GetAllManifests()
	if err != nil {
		t.Fatalf("GetAllManifests() error = %v", err)
	}

	if len(manifests) != 15 {
		t.Errorf("expected 15 manifests, got %d", len(manifests))
	}

	for component, content := range manifests {
		if len(content) == 0 {
			t.Errorf("manifest for %s is empty", component)
		}
	}
}

func TestCAAndIssuerLifetimes(t *testing.T) {
	const (
		caDuration      = "8760h"
		caRenewBefore   = "4380h"
		leafDuration    = "2160h"
		leafRenewBefore = "720h"
	)

	caDurationParsed, err := time.ParseDuration(caDuration)
	if err != nil {
		t.Fatalf("parse CA duration: %v", err)
	}
	caRenewBeforeParsed, err := time.ParseDuration(caRenewBefore)
	if err != nil {
		t.Fatalf("parse CA renewBefore: %v", err)
	}
	leafDurationParsed, err := time.ParseDuration(leafDuration)
	if err != nil {
		t.Fatalf("parse leaf duration: %v", err)
	}
	if leafDurationParsed >= caRenewBeforeParsed {
		t.Fatalf("leaf duration %s must be less than CA renewBefore %s", leafDuration, caRenewBefore)
	}
	if caRenewBeforeParsed >= caDurationParsed {
		t.Fatalf("CA renewBefore %s must be less than its duration %s", caRenewBefore, caDuration)
	}

	cases := []struct {
		name        string
		caName      string
		caNamespace string
		issuerName  string
	}{
		{"konflux-ca", "konflux-ca", "cert-manager", "konflux-issuer"},
		{"ui-ca", "ui-ca", "konflux-ui", "ui-ca-issuer"},
	}

	scheme := testScheme(t)
	store, err := NewObjectStore(scheme)
	if err != nil {
		t.Fatalf("NewObjectStore() error = %v", err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			foundCA := false
			foundIssuerCert := false
			for _, component := range AllComponents() {
				objects, err := store.GetForComponent(component)
				if err != nil {
					t.Fatalf("GetForComponent(%s) error = %v", component, err)
				}
				for _, obj := range objects {
					if obj.GetObjectKind().GroupVersionKind().Kind != "Certificate" {
						continue
					}
					u, ok := obj.(*unstructured.Unstructured)
					if !ok {
						t.Fatalf("%s/%s Certificate was not decoded as unstructured", obj.GetNamespace(), obj.GetName())
					}
					spec, found, err := unstructured.NestedMap(u.Object, "spec")
					if err != nil || !found {
						t.Fatalf("%s/%s missing spec: %v", u.GetNamespace(), u.GetName(), err)
					}
					issuerName, _, err := unstructured.NestedString(spec, "issuerRef", "name")
					if err != nil {
						t.Fatalf("%s/%s issuerRef.name: %v", u.GetNamespace(), u.GetName(), err)
					}

					if u.GetName() == tc.caName && u.GetNamespace() == tc.caNamespace {
						foundCA = true
						assertStringField(t, u, spec, "duration", caDuration)
						assertStringField(t, u, spec, "renewBefore", caRenewBefore)
						privateKey, found, err := unstructured.NestedMap(spec, "privateKey")
						if err != nil || !found {
							t.Fatalf("%s missing spec.privateKey: %v", tc.caName, err)
						}
						assertStringField(t, u, privateKey, "rotationPolicy", "Never")
					}

					if issuerName != tc.issuerName {
						continue
					}
					foundIssuerCert = true
					assertStringField(t, u, spec, "duration", leafDuration)
					assertStringField(t, u, spec, "renewBefore", leafRenewBefore)
				}
			}

			if !foundCA {
				t.Fatalf("embedded manifests did not include %s/%s", tc.caNamespace, tc.caName)
			}
			if !foundIssuerCert {
				t.Fatalf("embedded manifests did not include a certificate issued by %s", tc.issuerName)
			}
		})
	}
}

func assertStringField(t *testing.T, obj *unstructured.Unstructured, fields map[string]any, key, want string) {
	t.Helper()
	got, ok := fields[key].(string)
	if !ok || got != want {
		t.Errorf("%s/%s spec.%s = %#v, want %q", obj.GetNamespace(), obj.GetName(), key, fields[key], want)
	}
}

func TestManifestContent(t *testing.T) {
	// Verify that manifests contain valid YAML (basic check for apiVersion)
	content, err := GetManifest(ApplicationAPI)
	if err != nil {
		t.Fatalf("GetManifest(ApplicationAPI) error = %v", err)
	}

	if !strings.Contains(string(content), "apiVersion:") {
		t.Error("application-api manifest doesn't contain 'apiVersion:'")
	}
}

// testScheme returns a scheme that can decode core and CRD resources (used for GetCRDNamesForComponent).
func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(apiextensionsv1.AddToScheme(scheme))
	return scheme
}

func TestGetCRDNamesForComponent(t *testing.T) {
	scheme := testScheme(t)
	store, err := NewObjectStore(scheme)
	if err != nil {
		t.Fatalf("NewObjectStore() error = %v", err)
	}

	tests := []struct {
		name      string
		component Component
		wantEmpty bool
		wantErr   bool
	}{
		{
			name:      "ApplicationAPI has CRDs",
			component: ApplicationAPI,
			wantEmpty: false,
			wantErr:   false,
		},
		{
			name:      "Registry has no CRDs",
			component: Registry,
			wantEmpty: true,
			wantErr:   false,
		},
		{
			name:      "unknown component returns error",
			component: Component("unknown"),
			wantEmpty: true,
			wantErr:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			names, err := store.GetCRDNamesForComponent(tt.component)
			if (err != nil) != tt.wantErr {
				t.Errorf("GetCRDNamesForComponent(%s) error = %v, wantErr %v", tt.component, err, tt.wantErr)
				return
			}
			if tt.wantErr {
				return
			}
			if tt.wantEmpty && len(names) != 0 {
				t.Errorf("GetCRDNamesForComponent(%s) expected empty names, got %v", tt.component, names)
			}
			if !tt.wantEmpty && len(names) == 0 {
				t.Errorf("GetCRDNamesForComponent(%s) expected non-empty names", tt.component)
			}
		})
	}
}

func TestTransformNamespacePrefix(t *testing.T) {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "build-service"},
	}
	if err := TransformNamespacePrefix(namespace, "e2e-"); err != nil {
		t.Fatalf("TransformNamespacePrefix() error = %v", err)
	}
	if namespace.Name != "e2e-build-service" {
		t.Fatalf("namespace name = %q, want %q", namespace.Name, "e2e-build-service")
	}
}

func TestTransformNamespacePrefixEmptyIsUnchanged(t *testing.T) {
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "config", Namespace: "build-service"},
		Data: map[string]string{
			"endpoint": "https://service.build-service.svc:8443",
			"registry": "registry-service.kind-registry",
		},
	}
	before := configMap.DeepCopy()
	if err := TransformNamespacePrefix(configMap, ""); err != nil {
		t.Fatalf("TransformNamespacePrefix() error = %v", err)
	}
	if !reflect.DeepEqual(configMap, before) {
		t.Fatalf("empty prefix changed object: got %#v, want %#v", configMap, before)
	}
}

func TestTransformNamespacePrefixRewritesManagedReferencesOnly(t *testing.T) {
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "config", Namespace: "build-service"},
		Data: map[string]string{
			"managed":       "https://service.build-service.svc:8443",
			"registry":      "registry-service.kind-registry",
			"short-host":    "dex.konflux-ui",
			"cert-manager":  "https://service.cert-manager.svc",
			"tekton":        "https://service.tekton-pipelines.svc",
			"resource-name": "build-service",
		},
	}
	if err := TransformNamespacePrefix(configMap, "e2e-"); err != nil {
		t.Fatalf("TransformNamespacePrefix() error = %v", err)
	}

	assertEqual := func(key, want string) {
		t.Helper()
		if got := configMap.Data[key]; got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	assertEqual("managed", "https://service.e2e-build-service.svc:8443")
	assertEqual("registry", "registry-service.e2e-kind-registry")
	assertEqual("short-host", "dex.e2e-konflux-ui")
	assertEqual("cert-manager", "https://service.cert-manager.svc")
	assertEqual("tekton", "https://service.tekton-pipelines.svc")
	assertEqual("resource-name", "build-service")
}

func TestTransformNamespacePrefixRewritesNetworkPolicySelectors(t *testing.T) {
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "allow", Namespace: "namespace-lister"},
		Spec: networkingv1.NetworkPolicySpec{
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{namespaceNameLabel: "konflux-ui"},
					},
				}, {
					NamespaceSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{namespaceNameLabel: "openshift-user-workload-monitoring"},
					},
				}},
			}},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{
						MatchExpressions: []metav1.LabelSelectorRequirement{{
							Key:      namespaceNameLabel,
							Operator: metav1.LabelSelectorOpIn,
							Values:   []string{"build-service", "cert-manager"},
						}, {
							Key:      namespaceNameLabel,
							Operator: metav1.LabelSelectorOpNotIn,
							Values:   []string{"release-service", "kube-system"},
						}},
					},
				}},
			}},
		},
	}

	if err := TransformNamespacePrefix(policy, "e2e-"); err != nil {
		t.Fatalf("TransformNamespacePrefix() error = %v", err)
	}
	if got := policy.Spec.Ingress[0].From[0].NamespaceSelector.MatchLabels[namespaceNameLabel]; got != "e2e-konflux-ui" {
		t.Fatalf("managed namespace selector = %q, want %q", got, "e2e-konflux-ui")
	}
	dependencySelector := policy.Spec.Ingress[0].From[1].NamespaceSelector.MatchLabels[namespaceNameLabel]
	if got := dependencySelector; got != "openshift-user-workload-monitoring" {
		t.Fatalf("dependency namespace selector = %q, want %q", got, "openshift-user-workload-monitoring")
	}
	if got := policy.Spec.Egress[0].To[0].NamespaceSelector.MatchExpressions[0].Values[0]; got != "e2e-build-service" {
		t.Fatalf("managed match expression value = %q, want %q", got, "e2e-build-service")
	}
	if got := policy.Spec.Egress[0].To[0].NamespaceSelector.MatchExpressions[0].Values[1]; got != "cert-manager" {
		t.Fatalf("dependency match expression value = %q, want %q", got, "cert-manager")
	}
	if got := policy.Spec.Egress[0].To[0].NamespaceSelector.MatchExpressions[1].Values[0]; got != "e2e-release-service" {
		t.Fatalf("managed NotIn match expression value = %q, want %q", got, "e2e-release-service")
	}
	if got := policy.Spec.Egress[0].To[0].NamespaceSelector.MatchExpressions[1].Values[1]; got != "kube-system" {
		t.Fatalf("dependency NotIn match expression value = %q, want %q", got, "kube-system")
	}
}

func TestTransformNamespacePrefixRewritesCertManagerCAAnnotation(t *testing.T) {
	object := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: "webhook",
			Annotations: map[string]string{
				"cert-manager.io/inject-ca-from": "release-service/serving-cert",
			},
		},
	}

	if err := TransformNamespacePrefix(object, "e2e-"); err != nil {
		t.Fatalf("TransformNamespacePrefix() error = %v", err)
	}
	if got := object.Annotations["cert-manager.io/inject-ca-from"]; got != "e2e-release-service/serving-cert" {
		t.Fatalf("inject-ca-from annotation = %q, want %q", got, "e2e-release-service/serving-cert")
	}
}

func TestTransformNamespacePrefixRewritesEmbeddedWebhookCAAnnotations(t *testing.T) {
	store, err := NewObjectStore(testScheme(t))
	if err != nil {
		t.Fatalf("NewObjectStore() error = %v", err)
	}

	objects, err := store.GetForComponentWithNamespacePrefix(Release, "e2e-")
	if err != nil {
		t.Fatalf("GetForComponentWithNamespacePrefix(Release) error = %v", err)
	}

	checked := 0
	for _, object := range objects {
		value, exists := object.GetAnnotations()["cert-manager.io/inject-ca-from"]
		if !exists {
			continue
		}
		checked++
		if value != "e2e-release-service/serving-cert" {
			t.Fatalf("inject-ca-from annotation on %s = %q, want %q",
				object.GetObjectKind().GroupVersionKind().Kind, value, "e2e-release-service/serving-cert")
		}
	}
	if checked == 0 {
		t.Fatal("no release objects contained cert-manager.io/inject-ca-from")
	}
}

func TestTransformNamespacePrefixRewritesNamespaceFields(t *testing.T) {
	object := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "example.com/v1",
		"kind":       "Example",
		"metadata":   map[string]interface{}{"name": "example"},
		"spec":       map[string]interface{}{"namespace": "release-service"},
	}}
	if err := TransformNamespacePrefix(object, "e2e-"); err != nil {
		t.Fatalf("TransformNamespacePrefix() error = %v", err)
	}
	if got, _, _ := unstructured.NestedString(object.Object, "spec", "namespace"); got != "e2e-release-service" {
		t.Fatalf("spec.namespace = %q, want %q", got, "e2e-release-service")
	}
}

func TestTransformNamespacePrefixKeepsSharedNamespacesUnprefixed(t *testing.T) {
	object := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster-config", Namespace: "konflux-info"},
	}

	if err := TransformNamespacePrefix(object, "e2e-"); err != nil {
		t.Fatalf("TransformNamespacePrefix() error = %v", err)
	}
	if object.Namespace != "konflux-info" {
		t.Fatalf("namespace = %q, want %q", object.Namespace, "konflux-info")
	}

	effective, err := EffectiveNamespace("e2e-", "konflux-info")
	if err != nil {
		t.Fatalf("EffectiveNamespace() error = %v", err)
	}
	if effective != "konflux-info" {
		t.Fatalf("effective namespace = %q, want %q", effective, "konflux-info")
	}
}
