package go_tests

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
)

const (
	// Match dependencies/tekton-results/certificate.yaml and other konflux-issuer leaves.
	konfluxIssuerCertificateDuration    = "2160h"
	konfluxIssuerCertificateRenewBefore = "720h"
	konfluxIssuerName                   = "konflux-issuer"

	echoCertificateReadyTimeout  = 3 * time.Minute
	echoCertificateReadyInterval = 2 * time.Second

	certManagerCertificateNameAnnotation = "cert-manager.io/certificate-name"
)

var (
	certificateGVK = schema.GroupVersionKind{
		Group:   "cert-manager.io",
		Version: "v1",
		Kind:    "Certificate",
	}

	// Cached once per suite; Kind has no route.openshift.io.
	openShiftCluster *bool
)

// clusterIsOpenShift reports whether the API server exposes route.openshift.io.
// Kind CI does not. When no dedicated CA bundle is configured, OpenShift echo
// TLS uses the service-serving cert annotation instead of konflux-issuer.
func clusterIsOpenShift() bool {
	if openShiftCluster != nil {
		return *openShiftCluster
	}
	cfg, err := config.GetConfig()
	Expect(err).NotTo(HaveOccurred(), "load kubeconfig for OpenShift probe")
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	Expect(err).NotTo(HaveOccurred(), "create discovery client for OpenShift probe")
	groups, err := dc.ServerGroups()
	Expect(err).NotTo(HaveOccurred(), "list API groups for OpenShift probe")
	found := false
	for i := range groups.Groups {
		if groups.Groups[i].Name == "route.openshift.io" {
			found = true
			break
		}
	}
	openShiftCluster = &found
	return found
}

// echoServiceDNSNames returns the in-cluster DNS names the UI proxy dials.
func echoServiceDNSNames(serviceName, namespace string) []string {
	return []string{
		fmt.Sprintf("%s.%s.svc", serviceName, namespace),
		fmt.Sprintf("%s.%s.svc.cluster.local", serviceName, namespace),
	}
}

// konfluxIssuerCertificate builds a cert-manager Certificate that issues
// secretName from ClusterIssuer/konflux-issuer (same shape as Results on Kind).
func konfluxIssuerCertificate(name, namespace, secretName string, dnsNames []string) (*unstructured.Unstructured, error) {
	cert := &unstructured.Unstructured{}
	cert.SetGroupVersionKind(certificateGVK)
	cert.SetName(name)
	cert.SetNamespace(namespace)
	if err := unstructured.SetNestedStringSlice(cert.Object, dnsNames, "spec", "dnsNames"); err != nil {
		return nil, err
	}
	if err := unstructured.SetNestedField(cert.Object, konfluxIssuerCertificateDuration, "spec", "duration"); err != nil {
		return nil, err
	}
	if err := unstructured.SetNestedField(cert.Object, konfluxIssuerCertificateRenewBefore, "spec", "renewBefore"); err != nil {
		return nil, err
	}
	if err := unstructured.SetNestedField(cert.Object, secretName, "spec", "secretName"); err != nil {
		return nil, err
	}
	if err := unstructured.SetNestedStringMap(cert.Object, map[string]string{
		"kind":  "ClusterIssuer",
		"name":  konfluxIssuerName,
		"group": "cert-manager.io",
	}, "spec", "issuerRef"); err != nil {
		return nil, err
	}
	return cert, nil
}

// ensureEchoKonfluxIssuerTLS creates a konflux-issuer Certificate for the echo
// Service Secret and waits until that Certificate generation is Ready (and the
// Secret is populated). Call only on non-OpenShift (Kind). On OpenShift, when
// no dedicated CA is configured for the endpoint, echo uses the service-serving
// cert annotation instead.
//
// Fails the suite if the issuer/Secret never become Ready — that is the Kind CI
// signal that verified proxy→echo TLS cannot work with caBundleSecretRef.
func ensureEchoKonfluxIssuerTLS(ctx context.Context, cl crclient.Client, inst *echoInstance) {
	certName := inst.ServiceName
	secretName := inst.ServiceName + "-tls"
	dnsNames := echoServiceDNSNames(inst.ServiceName, inst.Namespace)

	By(fmt.Sprintf("Issuing %s/%s from %s for echo TLS", inst.Namespace, secretName, konfluxIssuerName))
	cert, err := konfluxIssuerCertificate(certName, inst.Namespace, secretName, dnsNames)
	Expect(err).NotTo(HaveOccurred())
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(certificateGVK)
	err = cl.Get(ctx, crclient.ObjectKey{Namespace: inst.Namespace, Name: certName}, existing)
	switch {
	case apierrors.IsNotFound(err):
		Expect(cl.Create(ctx, cert)).To(Succeed())
	case err == nil:
		cert.SetResourceVersion(existing.GetResourceVersion())
		Expect(cl.Update(ctx, cert)).To(Succeed())
	default:
		Expect(err).NotTo(HaveOccurred())
	}

	// Re-read after write: wait for Ready of this generation so an Update cannot
	// pass on a stale Secret from a prior issuance (echo loads TLS at startup).
	written := &unstructured.Unstructured{}
	written.SetGroupVersionKind(certificateGVK)
	Expect(cl.Get(ctx, crclient.ObjectKey{Namespace: inst.Namespace, Name: certName}, written)).To(Succeed())
	wantGeneration := written.GetGeneration()
	Expect(wantGeneration).To(BeNumerically(">", 0))

	Eventually(func(g Gomega) {
		current := &unstructured.Unstructured{}
		current.SetGroupVersionKind(certificateGVK)
		g.Expect(cl.Get(ctx, crclient.ObjectKey{Namespace: inst.Namespace, Name: certName}, current)).To(Succeed())
		ready, observed, found := certificateReadyCondition(current)
		g.Expect(found).To(BeTrue(), "Certificate %s/%s has no Ready condition", inst.Namespace, certName)
		g.Expect(ready).To(Equal("True"), "Certificate %s/%s not Ready for generation %d", inst.Namespace, certName, wantGeneration)
		g.Expect(observed).To(BeNumerically(">=", wantGeneration),
			"Certificate %s/%s Ready observedGeneration %d < generation %d", inst.Namespace, certName, observed, wantGeneration)

		secret := &corev1.Secret{}
		g.Expect(cl.Get(ctx, crclient.ObjectKey{
			Namespace: inst.Namespace,
			Name:      secretName,
		}, secret)).To(Succeed(), "waiting for cert-manager Secret %s/%s", inst.Namespace, secretName)
		g.Expect(secret.Data["tls.crt"]).NotTo(BeEmpty(), "tls.crt missing in %s/%s", inst.Namespace, secretName)
		g.Expect(secret.Data["tls.key"]).NotTo(BeEmpty(), "tls.key missing in %s/%s", inst.Namespace, secretName)
		// Do not dump secret.Annotations: last-applied-configuration can embed tls.key.
		g.Expect(secret.Annotations[certManagerCertificateNameAnnotation]).To(Equal(certName),
			"Secret %s/%s must be owned by cert-manager Certificate %s", inst.Namespace, secretName, certName)
	}).WithTimeout(echoCertificateReadyTimeout).WithPolling(echoCertificateReadyInterval).Should(Succeed())
}

// certificateReadyCondition returns status, observedGeneration, and whether a
// Ready condition exists on a cert-manager Certificate unstructured object.
func certificateReadyCondition(cert *unstructured.Unstructured) (status string, observedGeneration int64, found bool) {
	conditions, ok, err := unstructured.NestedSlice(cert.Object, "status", "conditions")
	if err != nil || !ok {
		return "", 0, false
	}
	for _, raw := range conditions {
		cond, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if condType, _, _ := unstructured.NestedString(cond, "type"); condType != "Ready" {
			continue
		}
		status, _, _ = unstructured.NestedString(cond, "status")
		observedGeneration, _, _ = unstructured.NestedInt64(cond, "observedGeneration")
		return status, observedGeneration, true
	}
	return "", 0, false
}
