package manifests

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
)

// Expected lifetimes, shared by the embedded and dependencies/ tests.
const (
	caDuration      = "8760h"
	caRenewBefore   = "4380h"
	leafDuration    = "2160h"
	leafRenewBefore = "720h"
)

func loadDependencyCertificates(t *testing.T, root string) []*unstructured.Unstructured {
	t.Helper()
	var certs []*unstructured.Unstructured

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ext := filepath.Ext(path)
		if d.IsDir() || (ext != ".yaml" && ext != ".yml") {
			return nil
		}

		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()

		decoder := yaml.NewYAMLOrJSONDecoder(file, 4096)
		for {
			var doc any
			if err := decoder.Decode(&doc); err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				t.Errorf("decoding %s: %v", path, err)
				return nil
			}
			// Empty documents and list-style patches are not objects.
			fields, ok := doc.(map[string]any)
			if !ok {
				continue
			}
			obj := &unstructured.Unstructured{Object: fields}
			if obj.GetKind() == "Certificate" {
				certs = append(certs, obj)
			}
		}
	})
	if err != nil {
		t.Fatalf("reading %s: %v", root, err)
	}
	return certs
}

func TestDependencyCertificateLifetimes(t *testing.T) {
	foundCA := false
	foundLeaf := false

	for _, cert := range loadDependencyCertificates(t, "../../../dependencies") {
		spec, found, err := unstructured.NestedMap(cert.Object, "spec")
		if err != nil || !found {
			t.Fatalf("%s/%s missing spec: %v", cert.GetNamespace(), cert.GetName(), err)
		}
		issuer, _, err := unstructured.NestedString(spec, "issuerRef", "name")
		if err != nil {
			t.Fatalf("%s/%s issuerRef.name: %v", cert.GetNamespace(), cert.GetName(), err)
		}

		if cert.GetName() == "konflux-ca" && cert.GetNamespace() == "cert-manager" {
			foundCA = true
			assertStringField(t, cert, spec, "duration", caDuration)
			assertStringField(t, cert, spec, "renewBefore", caRenewBefore)
			privateKey, found, err := unstructured.NestedMap(spec, "privateKey")
			if err != nil || !found {
				t.Fatalf("konflux-ca missing spec.privateKey: %v", err)
			}
			assertStringField(t, cert, privateKey, "rotationPolicy", "Never")
		}

		if issuer == "konflux-issuer" {
			foundLeaf = true
			assertStringField(t, cert, spec, "duration", leafDuration)
			assertStringField(t, cert, spec, "renewBefore", leafRenewBefore)
		}
	}

	if !foundCA {
		t.Fatal("dependencies/ did not include cert-manager/konflux-ca")
	}
	if !foundLeaf {
		t.Fatal("dependencies/ did not include a certificate issued by konflux-issuer")
	}
}
