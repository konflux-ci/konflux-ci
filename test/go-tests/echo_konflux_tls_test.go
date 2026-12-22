package go_tests

import (
	"testing"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestEndpointSelectsKonfluxCA(t *testing.T) {
	g := NewWithT(t)
	sample := &konfluxv1alpha1.CABundleSecretReference{
		Namespace: e2eSampleCABundleNamespace,
		Name:      e2eSampleCABundleName,
		Key:       e2eSampleCABundleKey,
	}
	g.Expect(endpointSelectsKonfluxCA(nil, "kite")).To(BeFalse())
	g.Expect(endpointSelectsKonfluxCA(&konfluxv1alpha1.ProxyEndpointsSpec{}, "kite")).To(BeFalse())
	g.Expect(endpointSelectsKonfluxCA(&konfluxv1alpha1.ProxyEndpointsSpec{
		Kite: &konfluxv1alpha1.KiteEndpointSpec{CABundleSecretRef: sample},
	}, "kite")).To(BeTrue())
	g.Expect(endpointSelectsKonfluxCA(&konfluxv1alpha1.ProxyEndpointsSpec{
		KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{CABundleSecretRef: sample},
	}, "kubearchive")).To(BeTrue())
	g.Expect(endpointSelectsKonfluxCA(&konfluxv1alpha1.ProxyEndpointsSpec{
		KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{
			CABundleSecretRef: &konfluxv1alpha1.CABundleSecretReference{
				Namespace: "other", Name: e2eSampleCABundleName, Key: e2eSampleCABundleKey,
			},
		},
	}, "kubearchive")).To(BeFalse())
	g.Expect(endpointSelectsKonfluxCA(&konfluxv1alpha1.ProxyEndpointsSpec{
		Kite: &konfluxv1alpha1.KiteEndpointSpec{CABundleSecretRef: sample},
	}, "watson")).To(BeFalse())
}

func TestEchoServiceDNSNames(t *testing.T) {
	g := NewWithT(t)
	g.Expect(echoServiceDNSNames("konflux-kite", "konflux-kite")).To(Equal([]string{
		"konflux-kite.konflux-kite.svc",
		"konflux-kite.konflux-kite.svc.cluster.local",
	}))
	g.Expect(echoServiceDNSNames("kubearchive-api-server", "product-kubearchive")).To(Equal([]string{
		"kubearchive-api-server.product-kubearchive.svc",
		"kubearchive-api-server.product-kubearchive.svc.cluster.local",
	}))
}

func TestKonfluxIssuerCertificate(t *testing.T) {
	g := NewWithT(t)
	dnsNames := echoServiceDNSNames("konflux-kite", "konflux-kite")
	cert, err := konfluxIssuerCertificate("konflux-kite", "konflux-kite", "konflux-kite-tls", dnsNames)
	g.Expect(err).NotTo(HaveOccurred())

	g.Expect(cert.GetName()).To(Equal("konflux-kite"))
	g.Expect(cert.GetNamespace()).To(Equal("konflux-kite"))
	g.Expect(cert.GroupVersionKind()).To(Equal(certificateGVK))

	gotDNS, found, err := unstructured.NestedStringSlice(cert.Object, "spec", "dnsNames")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	g.Expect(gotDNS).To(Equal(dnsNames))

	secretName, found, err := unstructured.NestedString(cert.Object, "spec", "secretName")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	g.Expect(secretName).To(Equal("konflux-kite-tls"))

	issuer, found, err := unstructured.NestedStringMap(cert.Object, "spec", "issuerRef")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	g.Expect(issuer).To(HaveKeyWithValue("kind", "ClusterIssuer"))
	g.Expect(issuer).To(HaveKeyWithValue("name", konfluxIssuerName))
	g.Expect(issuer).To(HaveKeyWithValue("group", "cert-manager.io"))

	duration, found, err := unstructured.NestedString(cert.Object, "spec", "duration")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	g.Expect(duration).To(Equal(konfluxIssuerCertificateDuration))

	renewBefore, found, err := unstructured.NestedString(cert.Object, "spec", "renewBefore")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	g.Expect(renewBefore).To(Equal(konfluxIssuerCertificateRenewBefore))
}

func TestCertificateReadyCondition(t *testing.T) {
	g := NewWithT(t)

	empty := &unstructured.Unstructured{Object: map[string]interface{}{}}
	_, _, found := certificateReadyCondition(empty)
	g.Expect(found).To(BeFalse())

	cert := &unstructured.Unstructured{Object: map[string]interface{}{
		"status": map[string]interface{}{
			"conditions": []interface{}{
				map[string]interface{}{
					"type":               "Issuing",
					"status":             "False",
					"observedGeneration": int64(1),
				},
				map[string]interface{}{
					"type":               "Ready",
					"status":             "True",
					"observedGeneration": int64(3),
				},
			},
		},
	}}
	status, observed, found := certificateReadyCondition(cert)
	g.Expect(found).To(BeTrue())
	g.Expect(status).To(Equal("True"))
	g.Expect(observed).To(Equal(int64(3)))
}
