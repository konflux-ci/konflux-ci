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
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	"github.com/konflux-ci/konflux-ci/operator/pkg/contenthash"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

// uiClusterScopedChildren are ClusterRoles/ClusterRoleBindings applied by the UI
// reconciler. envtest does not cascade-delete them when the parent KonfluxUI is
// removed, so tests that reconcile a KonfluxUI must clean them up explicitly.
var uiClusterScopedChildren = []client.Object{
	&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "konflux-proxy"}},
	&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "konflux-proxy-namespace-lister"}},
	&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: dexClusterRoleName}},
	&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "konflux-ui-proxy-metrics-reader"}},
	&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "konflux-proxy"}},
	&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "konflux-proxy-namespace-lister"}},
	&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: dexClusterRoleBindingName}},
	&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "prometheus-konflux-ui-proxy-metrics-reader"}},
}

func kubeArchiveTestCertificate(g Gomega, isCA bool) []byte {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	g.Expect(err).NotTo(HaveOccurred())
	certificate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  isCA,
		KeyUsage:              x509.KeyUsageDigitalSignature,
	}
	if isCA {
		certificate.KeyUsage |= x509.KeyUsageCertSign
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, publicKey, privateKey)
	g.Expect(err).NotTo(HaveOccurred())
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func kubeArchiveTestUI(namespace string) *konfluxv1alpha1.KonfluxUI {
	return &konfluxv1alpha1.KonfluxUI{
		ObjectMeta: metav1.ObjectMeta{Name: CRName},
		Spec: konfluxv1alpha1.KonfluxUISpec{KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{
			Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
				Replicas: 1,
				Endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
					KubeArchive: &konfluxv1alpha1.KubeArchiveEndpointSpec{
						EndpointSpec: konfluxv1alpha1.EndpointSpec{Enabled: true},
						CABundleSecretRef: &konfluxv1alpha1.CABundleSecretReference{
							Namespace: namespace,
							Name:      "kubearchive-ca",
							Key:       "ca.crt",
						},
					},
				},
			},
		}},
	}
}

func TestReconcileKubeArchiveCA(t *testing.T) {
	g := NewWithT(t)
	bundle := kubeArchiveTestCertificate(g, true)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())
	ui := kubeArchiveTestUI("kubearchive")
	ui.UID = types.UID("ui-test")
	source := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: "kubearchive"},
		Data: map[string][]byte{
			"ca.crt":  bundle,
			"tls.key": []byte("must not be copied"),
			"other":   []byte("unrelated data"),
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(source).Build()
	reconciler := &KonfluxUIReconciler{Client: c}
	tc := tracking.NewClientWithOwnership(c, tracking.OwnershipConfig{
		Owner:             ui,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         "ui",
		FieldManager:      FieldManager,
	})

	hash, err := reconciler.reconcileRouteCA(context.Background(), tc, ui, kubeArchiveRouteCA)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(hash).To(Equal(contenthash.String(string(bundle))))
	destination := &corev1.ConfigMap{}
	g.Expect(c.Get(context.Background(), client.ObjectKey{Name: "kubearchive-ca-bundle", Namespace: uiNamespace}, destination)).To(Succeed())
	g.Expect(destination.Data).To(Equal(map[string]string{"ca-bundle.crt": string(bundle)}))
	g.Expect(metav1.IsControlledBy(destination, ui)).To(BeTrue())

	lookupErr := errors.New("source Secret API unavailable")
	reconciler.SecretReader = kubeArchiveCAGetErrorClient{Client: c, err: lookupErr}
	hash, err = reconciler.reconcileRouteCA(context.Background(), tc, ui, kubeArchiveRouteCA)
	g.Expect(errors.Is(err, lookupErr)).To(BeTrue(), "reconcile error: %v", err)
	g.Expect(hash).To(BeEmpty())

	for _, tt := range []struct {
		name string
		ui   *konfluxv1alpha1.KonfluxUI
	}{
		{name: "no proxy configuration", ui: &konfluxv1alpha1.KonfluxUI{}},
		{name: "no endpoints", ui: &konfluxv1alpha1.KonfluxUI{Spec: konfluxv1alpha1.KonfluxUISpec{KonfluxUIConfigSpec: konfluxv1alpha1.KonfluxUIConfigSpec{Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{}}}}},
		{name: "disabled endpoint", ui: ui.DeepCopy()},
		{name: "no source reference", ui: ui.DeepCopy()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			if tt.name == "disabled endpoint" {
				tt.ui.Spec.Proxy.Endpoints.KubeArchive.Enabled = false
			}
			if tt.name == "no source reference" {
				tt.ui.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef = nil
			}
			hash, err := reconciler.reconcileRouteCA(context.Background(), tc, tt.ui, kubeArchiveRouteCA)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(hash).To(BeEmpty())
		})
	}
}

func TestValidateKubeArchiveCABundle(t *testing.T) {
	g := NewWithT(t)
	ca := kubeArchiveTestCertificate(g, true)
	leaf := kubeArchiveTestCertificate(g, false)
	privateKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("private material")})
	tests := []struct {
		name   string
		bundle []byte
		valid  bool
	}{
		{name: "CA certificate", bundle: ca, valid: true},
		{name: "multiple CA certificates", bundle: append(append([]byte{}, ca...), ca...), valid: true},
		{name: "empty bundle"},
		{name: "invalid PEM", bundle: []byte("not a certificate")},
		{name: "non-CA certificate", bundle: leaf},
		{name: "private key", bundle: privateKey},
		{name: "CA followed by private key", bundle: append(append([]byte{}, ca...), privateKey...)},
		{name: "leading junk", bundle: append([]byte("not PEM\n"), ca...)},
		{name: "trailing junk", bundle: append(append([]byte{}, ca...), []byte("not PEM\n")...)},
		{name: "malformed certificate", bundle: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("bad DER")})},
		{name: "malformed block before valid CA", bundle: append([]byte("-----BEGIN CERTIFICATE-----\ninvalid base64!\n-----END CERTIFICATE-----\n"), ca...)},
		// A block can carry the CERTIFICATE prefix and still not be one a trust
		// pool will load, so headers are rejected rather than stripped.
		{name: "certificate block with PEM headers", bundle: pem.EncodeToMemory(&pem.Block{
			Type:    "CERTIFICATE",
			Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"},
			Bytes:   []byte("bad DER"),
		})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCABundle(tt.bundle)
			if (err == nil) != tt.valid {
				t.Errorf("validateCABundle() error = %v, want valid %t", err, tt.valid)
			}
		})
	}
}

type kubeArchiveCAGetErrorClient struct {
	client.Client
	err error
}

func (c kubeArchiveCAGetErrorClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.Secret); ok && key == (client.ObjectKey{Name: "kubearchive-ca", Namespace: "kubearchive"}) {
		return c.err
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestKubeArchiveCADeploymentCustomization(t *testing.T) {
	tests := []struct {
		name           string
		deploymentName string
		hash           string
	}{
		{name: "proxy selects the CA with a hash", deploymentName: proxyDeploymentName, hash: "hash-a"},
		{name: "proxy leaves the CA unselected with an empty hash", deploymentName: proxyDeploymentName},
		{name: "Dex does not receive hash", deploymentName: dexDeploymentName, hash: "hash-a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			deployment := getUIDeployment(t, tt.deploymentName)
			ui := &konfluxv1alpha1.KonfluxUI{}
			g.Expect(applyUIDeploymentCustomizations(deployment, ui, uiApplyConfig{kubeArchiveCAHash: tt.hash, endpoint: testEndpoint})).To(Succeed())
			if tt.deploymentName == proxyDeploymentName {
				expectProxyKubeArchiveCA(g, deployment, tt.hash)
			} else {
				g.Expect(deployment.Spec.Template.Annotations).NotTo(HaveKey(kubeArchiveCAHashAnnotation))
			}
		})
	}
}

func expectProxyKubeArchiveCA(g Gomega, deployment *appsv1.Deployment, hash string) {
	pod := deployment.Spec.Template.Spec
	volume := kubernetes.FindVolume(pod.Volumes, "kubearchive-ca")
	g.Expect(volume).NotTo(BeNil())
	g.Expect(volume.ConfigMap).NotTo(BeNil())
	g.Expect(volume.ConfigMap.Optional).To(HaveValue(BeTrue()))

	initContainer := kubernetes.FindContainer(pod.InitContainers, generateProxyConfigContainerName)
	reverseProxy := kubernetes.FindContainer(pod.Containers, reverseProxyContainerName)
	for _, container := range []*corev1.Container{initContainer, reverseProxy} {
		g.Expect(container).NotTo(BeNil())
		mount := kubernetes.FindVolumeMount(container.VolumeMounts, "kubearchive-ca")
		g.Expect(mount).NotTo(BeNil())
		g.Expect(mount.MountPath).To(Equal("/mnt/kubearchive-ca"))
	}

	annotations := deployment.Spec.Template.Annotations
	env := envToMap(initContainer.Env)
	g.Expect(env).NotTo(HaveKey("KUBEARCHIVE_CA_HASH"))
	if hash == "" {
		g.Expect(annotations).NotTo(HaveKey(kubeArchiveCAHashAnnotation))
		g.Expect(env).NotTo(HaveKey("KUBEARCHIVE_CA_PATH"))
		return
	}
	g.Expect(annotations).To(HaveKeyWithValue(kubeArchiveCAHashAnnotation, hash))
	g.Expect(env).To(HaveKeyWithValue("KUBEARCHIVE_CA_PATH", "/mnt/kubearchive-ca/ca-bundle.crt"))
}

func TestMapKubeArchiveCAConfigMapToUI(t *testing.T) {
	reconciler := &KonfluxUIReconciler{}
	tests := []struct {
		name        string
		object      client.Object
		wantRequest bool
	}{
		{name: "selected ConfigMap", object: &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca-bundle", Namespace: uiNamespace}}, wantRequest: true},
		{name: "same name in another namespace", object: &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca-bundle", Namespace: "other"}}},
		{name: "other ConfigMap in UI namespace", object: &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: uiNamespace}}},
		{name: "different object kind", object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca-bundle", Namespace: uiNamespace}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			got := reconciler.mapCAConfigMapToUI(kubeArchiveRouteCA)(context.Background(), tt.object)
			if tt.wantRequest {
				g.Expect(got).To(Equal([]ctrl.Request{{NamespacedName: types.NamespacedName{Name: CRName}}}))
			} else {
				g.Expect(got).To(BeEmpty())
			}
		})
	}
}

func TestMapKubeArchiveCASecretToUI(t *testing.T) {
	tests := []struct {
		name        string
		object      client.Object
		configure   func(*konfluxv1alpha1.KonfluxUI)
		noUI        bool
		wantRequest bool
	}{
		{name: "selected Secret", object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: "kubearchive"}}, wantRequest: true},
		{name: "same name in other namespace", object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: "other"}}},
		{name: "other Secret", object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "kubearchive"}}},
		{name: "different object kind", object: &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: "kubearchive"}}},
		{name: "disabled endpoint", object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: "kubearchive"}}, configure: func(ui *konfluxv1alpha1.KonfluxUI) { ui.Spec.Proxy.Endpoints.KubeArchive.Enabled = false }},
		{name: "no source reference", object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: "kubearchive"}}, configure: func(ui *konfluxv1alpha1.KonfluxUI) { ui.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef = nil }},
		{name: "no proxy configuration", object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: "kubearchive"}}, configure: func(ui *konfluxv1alpha1.KonfluxUI) { ui.Spec.Proxy = nil }},
		{name: "no UI", object: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: "kubearchive"}}, noUI: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			scheme := runtime.NewScheme()
			g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())
			ui := kubeArchiveTestUI("kubearchive")
			if tt.configure != nil {
				tt.configure(ui)
			}
			builder := fake.NewClientBuilder().WithScheme(scheme)
			if !tt.noUI {
				builder = builder.WithObjects(ui)
			}
			reconciler := &KonfluxUIReconciler{Client: builder.Build()}
			got := reconciler.mapCASecretToUI(kubeArchiveRouteCA)(context.Background(), tt.object)
			if tt.wantRequest {
				g.Expect(got).To(Equal([]ctrl.Request{{NamespacedName: types.NamespacedName{Name: CRName}}}))
			} else {
				g.Expect(got).To(BeEmpty())
			}
		})
	}
}

var _ = Describe("KubeArchive CA Secret publication", Serial, func() {
	It("copies, repairs, and rotates the public CA, then removes it when the reference is cleared", func(ctx context.Context) {
		g := NewWithT(GinkgoT())
		firstCA := kubeArchiveTestCertificate(g, true)
		secondCA := kubeArchiveTestCertificate(g, true)
		sourceNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca-rollout"}}
		Expect(k8sClient.Create(ctx, sourceNamespace)).To(Succeed())
		DeferCleanup(func(ctx context.Context) { Expect(k8sClient.Delete(ctx, sourceNamespace)).To(Succeed()) })
		source := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: sourceNamespace.Name},
			Data:       map[string][]byte{"ca.crt": firstCA, "tls.key": []byte("must not be copied")},
		}

		mgr := testutil.NewTestManager(testEnv)
		Expect((&KonfluxUIReconciler{
			Client:       mgr.GetClient(),
			SecretReader: mgr.GetAPIReader(),
			Scheme:       mgr.GetScheme(),
			ObjectStore:  objectStore,
		}).SetupWithManager(mgr)).To(Succeed())
		mgrCtx, cancel := context.WithCancel(testEnv.Ctx)
		waitForStop := testutil.StartManagerWithContext(mgrCtx, mgr)
		DeferCleanup(func() {
			cancel()
			waitForStop()
		})
		ui := kubeArchiveTestUI(sourceNamespace.Name)
		ref := ui.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef
		ui.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef = nil
		Expect(k8sClient.Create(ctx, ui)).To(Succeed())
		children := append([]client.Object{}, uiClusterScopedChildren...)
		children = append(children, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca-bundle", Namespace: uiNamespace}})
		testutil.DeferCleanupParentAndChildren(k8sClient, ui, children...)
		deploymentKey := client.ObjectKey{Name: proxyDeploymentName, Namespace: uiNamespace}
		destinationKey := client.ObjectKey{Name: "kubearchive-ca-bundle", Namespace: uiNamespace}
		readDeployment := func(g Gomega) *appsv1.Deployment {
			deployment := &appsv1.Deployment{}
			g.Expect(k8sClient.Get(ctx, deploymentKey, deployment)).To(Succeed())
			return deployment
		}
		Eventually(func(g Gomega) {
			expectProxyKubeArchiveCA(g, readDeployment(g), "")
		}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

		By("waiting for a source Secret created after the reference")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ui), ui)).To(Succeed())
		ui.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef = ref
		Expect(k8sClient.Update(ctx, ui)).To(Succeed())
		Expect(k8sClient.Create(ctx, source)).To(Succeed())
		DeferCleanup(testutil.DeleteAndWait, k8sClient, source)
		expectBundle := func(g Gomega, bundle []byte) {
			expectProxyKubeArchiveCA(g, readDeployment(g), contenthash.String(string(bundle)))
			destination := &corev1.ConfigMap{}
			g.Expect(k8sClient.Get(ctx, destinationKey, destination)).To(Succeed())
			g.Expect(destination.Data).To(Equal(map[string]string{"ca-bundle.crt": string(bundle)}))
			g.Expect(metav1.IsControlledBy(destination, ui)).To(BeTrue())
		}
		Eventually(func(g Gomega) { expectBundle(g, firstCA) }).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

		By("keeping the hash when unrelated source data changes")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(source), source)).To(Succeed())
		source.Data["unrelated"] = []byte("ignored")
		Expect(k8sClient.Update(ctx, source)).To(Succeed())
		Consistently(func(g Gomega) { expectBundle(g, firstCA) }).WithTimeout(2 * testutil.EventuallyPolling).WithPolling(testutil.EventuallyPolling).Should(Succeed())

		By("rolling the proxy when the source CA rotates")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(source), source)).To(Succeed())
		source.Data["ca.crt"] = secondCA
		Expect(k8sClient.Update(ctx, source)).To(Succeed())
		Eventually(func(g Gomega) { expectBundle(g, secondCA) }).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

		By("recreating the published bundle when it is deleted")
		Expect(k8sClient.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: destinationKey.Name, Namespace: destinationKey.Namespace}})).To(Succeed())
		Eventually(func(g Gomega) { expectBundle(g, secondCA) }).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())

		By("deselecting the dedicated CA and removing the owned bundle after the reference is cleared")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ui), ui)).To(Succeed())
		ui.Spec.Proxy.Endpoints.KubeArchive.CABundleSecretRef = nil
		Expect(k8sClient.Update(ctx, ui)).To(Succeed())
		Eventually(func(g Gomega) {
			expectProxyKubeArchiveCA(g, readDeployment(g), "")
			g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, destinationKey, &corev1.ConfigMap{}))).To(BeTrue())
		}).WithTimeout(testutil.EventuallyTimeout).WithPolling(testutil.EventuallyPolling).Should(Succeed())
	})

	It("preserves the applied proxy and public bundle when a configured source is invalid or missing", func(ctx context.Context) {
		g := NewWithT(GinkgoT())
		sourceNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca-preserve"}}
		Expect(k8sClient.Create(ctx, sourceNamespace)).To(Succeed())
		DeferCleanup(func(ctx context.Context) { Expect(k8sClient.Delete(ctx, sourceNamespace)).To(Succeed()) })
		source := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca", Namespace: sourceNamespace.Name},
			Data:       map[string][]byte{"ca.crt": kubeArchiveTestCertificate(g, true)},
		}
		Expect(k8sClient.Create(ctx, source)).To(Succeed())
		DeferCleanup(testutil.DeleteAndWait, k8sClient, source)
		ui := kubeArchiveTestUI(sourceNamespace.Name)
		Expect(k8sClient.Create(ctx, ui)).To(Succeed())
		children := append([]client.Object{}, uiClusterScopedChildren...)
		children = append(children, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kubearchive-ca-bundle", Namespace: uiNamespace}})
		testutil.DeferCleanupParentAndChildren(k8sClient, ui, children...)
		reconciler := &KonfluxUIReconciler{Client: k8sClient, SecretReader: k8sClient, Scheme: k8sClient.Scheme(), ObjectStore: objectStore}
		request := ctrl.Request{NamespacedName: types.NamespacedName{Name: CRName}}
		_, err := reconciler.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		deploymentKey := client.ObjectKey{Name: proxyDeploymentName, Namespace: uiNamespace}
		destinationKey := client.ObjectKey{Name: "kubearchive-ca-bundle", Namespace: uiNamespace}
		before := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, deploymentKey, before)).To(Succeed())
		beforeBundle := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, destinationKey, beforeBundle)).To(Succeed())
		expectProxyKubeArchiveCA(g, before, contenthash.String(string(source.Data["ca.crt"])))

		for _, testCase := range []struct {
			name   string
			data   map[string][]byte
			remove bool
		}{
			{name: "invalid CA", data: map[string][]byte{"ca.crt": []byte("invalid PEM")}},
			{name: "missing CA key", data: map[string][]byte{"other": []byte("ignored")}},
			{name: "missing Secret", remove: true},
		} {
			By("preserving the last applied state for " + testCase.name)
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(source), source)).To(Succeed())
			if testCase.remove {
				Expect(k8sClient.Delete(ctx, source)).To(Succeed())
			} else {
				source.Data = testCase.data
				Expect(k8sClient.Update(ctx, source)).To(Succeed())
			}
			_, err = reconciler.Reconcile(ctx, request)
			Expect(err).To(HaveOccurred())
			after := &appsv1.Deployment{}
			Expect(k8sClient.Get(ctx, deploymentKey, after)).To(Succeed())
			Expect(after.Spec.Template).To(Equal(before.Spec.Template))
			afterBundle := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, destinationKey, afterBundle)).To(Succeed())
			Expect(afterBundle.Data).To(Equal(beforeBundle.Data))
		}

		By("removing trust when the endpoint is disabled even if its source is missing")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ui), ui)).To(Succeed())
		ui.Spec.Proxy.Endpoints.KubeArchive.Enabled = false
		Expect(k8sClient.Update(ctx, ui)).To(Succeed())
		_, err = reconciler.Reconcile(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		after := &appsv1.Deployment{}
		Expect(k8sClient.Get(ctx, deploymentKey, after)).To(Succeed())
		expectProxyKubeArchiveCA(g, after, "")
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, destinationKey, &corev1.ConfigMap{}))).To(BeTrue())
	})
})
