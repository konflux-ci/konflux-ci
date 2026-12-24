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
	"errors"
	"testing"

	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/pkg/contenthash"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

func kiteUI(enabled bool, ref *konfluxv1alpha1.CABundleSecretReference) *konfluxv1alpha1.KonfluxUI {
	return &konfluxv1alpha1.KonfluxUI{Spec: konfluxv1alpha1.KonfluxUISpec{
		Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{
			Endpoints: &konfluxv1alpha1.ProxyEndpointsSpec{
				Kite: &konfluxv1alpha1.KiteEndpointSpec{
					EndpointSpec:      konfluxv1alpha1.EndpointSpec{Enabled: enabled},
					CABundleSecretRef: ref,
				},
			},
		},
	}}
}

func TestKiteCASecretRef(t *testing.T) {
	ref := &konfluxv1alpha1.CABundleSecretReference{
		Namespace: "konflux-kite",
		Name:      "kite-tls",
		Key:       "ca.crt",
	}
	tests := []struct {
		name string
		ui   *konfluxv1alpha1.KonfluxUI
		want *konfluxv1alpha1.CABundleSecretReference
	}{
		{
			name: "no proxy configuration",
			ui:   &konfluxv1alpha1.KonfluxUI{},
		},
		{
			name: "no endpoints configured",
			ui: &konfluxv1alpha1.KonfluxUI{Spec: konfluxv1alpha1.KonfluxUISpec{
				Proxy: &konfluxv1alpha1.ProxyDeploymentSpec{},
			}},
		},
		{
			name: "endpoint enabled without a reference",
			ui:   kiteUI(true, nil),
		},
		{
			// The route is not configured, so its bundle must not be published.
			name: "reference ignored while the endpoint is disabled",
			ui:   kiteUI(false, ref),
		},
		{
			name: "reference returned when enabled",
			ui:   kiteUI(true, ref),
			want: ref,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(kiteRouteCA.secretRef(tt.ui)).To(Equal(tt.want))
		})
	}
}

func TestApplyKiteCA(t *testing.T) {
	tests := []struct {
		name           string
		deploymentName string
		hash           string
		wantSelected   bool
	}{
		{
			name:           "proxy selects the bundle with a hash",
			deploymentName: proxyDeploymentName,
			hash:           "hash-a",
			wantSelected:   true,
		},
		{
			name:           "proxy leaves the bundle unselected with an empty hash",
			deploymentName: proxyDeploymentName,
		},
		{
			name:           "Dex is left alone",
			deploymentName: dexDeploymentName,
			hash:           "hash-a",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			deployment := getUIDeployment(t, tt.deploymentName)

			applyRouteCA(deployment, kiteRouteCA, tt.hash)

			if !tt.wantSelected {
				g.Expect(deployment.Spec.Template.Annotations).NotTo(HaveKey(kiteCAHashAnnotation))
				expectNoKiteCAPath(g, deployment)
				return
			}
			g.Expect(deployment.Spec.Template.Annotations).To(HaveKeyWithValue(kiteCAHashAnnotation, tt.hash))
			expectKiteCAPath(g, deployment)
		})
	}
}

// Caddy opens the path at runtime, so the init container alone is not enough.
func TestKiteCAIsMountedOnBothContainers(t *testing.T) {
	g := NewWithT(t)
	deployment := getUIDeployment(t, proxyDeploymentName)
	pod := deployment.Spec.Template.Spec

	volume := kubernetes.FindVolume(pod.Volumes, "kite-ca")
	g.Expect(volume).NotTo(BeNil())
	g.Expect(volume.ConfigMap).NotTo(BeNil())
	g.Expect(volume.ConfigMap.Name).To(Equal(kiteCAConfigMapName))
	g.Expect(volume.ConfigMap.Optional).To(HaveValue(BeTrue()))

	initContainer := kubernetes.FindContainer(pod.InitContainers, generateProxyConfigContainerName)
	g.Expect(initContainer).NotTo(BeNil())
	g.Expect(kubernetes.FindVolumeMount(initContainer.VolumeMounts, "kite-ca")).NotTo(BeNil())

	proxyContainer := kubernetes.FindContainer(pod.Containers, reverseProxyContainerName)
	g.Expect(proxyContainer).NotTo(BeNil())
	g.Expect(kubernetes.FindVolumeMount(proxyContainer.VolumeMounts, "kite-ca")).NotTo(BeNil())
}

func TestApplyKiteCAIsIdempotent(t *testing.T) {
	g := NewWithT(t)
	deployment := getUIDeployment(t, proxyDeploymentName)

	applyRouteCA(deployment, kiteRouteCA, "hash-a")
	applyRouteCA(deployment, kiteRouteCA, "hash-b")

	g.Expect(deployment.Spec.Template.Annotations).To(HaveKeyWithValue(kiteCAHashAnnotation, "hash-b"))
	initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
	g.Expect(initContainer).NotTo(BeNil())
	var count int
	for _, env := range initContainer.Env {
		if env.Name == kiteCAPathEnv {
			count++
		}
	}
	g.Expect(count).To(Equal(1))
}

// Each route must carry its own anchor, so one route's bundle must never land
// on another's env var.
func TestBackendCARoutesAreIndependent(t *testing.T) {
	g := NewWithT(t)
	deployment := getUIDeployment(t, proxyDeploymentName)

	applyRouteCA(deployment, kiteRouteCA, "kite-hash")

	g.Expect(deployment.Spec.Template.Annotations).To(HaveKeyWithValue(kiteCAHashAnnotation, "kite-hash"))
	g.Expect(deployment.Spec.Template.Annotations).NotTo(HaveKey(tektonResultsCAHashAnnotation))
	expectNoTektonResultsCAPath(g, deployment)

	applyRouteCA(deployment, tektonResultsRouteCA, "results-hash")

	initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
	g.Expect(initContainer).NotTo(BeNil())
	for _, env := range initContainer.Env {
		switch env.Name {
		case kiteCAPathEnv:
			g.Expect(env.Value).To(Equal(kiteCAPath))
		case tektonResultsCAPathEnv:
			g.Expect(env.Value).To(Equal(tektonResultsCAPath))
		}
	}
}

func expectKiteCAPath(g Gomega, deployment *appsv1.Deployment) {
	initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
	g.Expect(initContainer).NotTo(BeNil())
	g.Expect(initContainer.Env).To(ContainElement(HaveField("Name", kiteCAPathEnv)))
	for _, env := range initContainer.Env {
		if env.Name == kiteCAPathEnv {
			g.Expect(env.Value).To(Equal(kiteCAPath))
		}
	}
}

func expectNoKiteCAPath(g Gomega, deployment *appsv1.Deployment) {
	initContainer := kubernetes.FindContainer(deployment.Spec.Template.Spec.InitContainers, generateProxyConfigContainerName)
	if initContainer == nil {
		return
	}
	g.Expect(initContainer.Env).NotTo(ContainElement(HaveField("Name", kiteCAPathEnv)))
}

func kiteReconcileTestUI(namespace string) *konfluxv1alpha1.KonfluxUI {
	ui := kiteUI(true, &konfluxv1alpha1.CABundleSecretReference{
		Namespace: namespace,
		Name:      "kite-ca",
		Key:       "ca.crt",
	})
	ui.ObjectMeta = metav1.ObjectMeta{Name: CRName}
	ui.Spec.Proxy.Replicas = 1
	return ui
}

type kiteCAGetErrorClient struct {
	client.Client
	err error
}

func (c kiteCAGetErrorClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.Secret); ok && key == (client.ObjectKey{Name: "kite-ca", Namespace: "konflux-kite"}) {
		return c.err
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestReconcileKiteCA(t *testing.T) {
	g := NewWithT(t)
	bundle := kubeArchiveTestCertificate(g, true)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())
	ui := kiteReconcileTestUI("konflux-kite")
	ui.UID = types.UID("ui-test")
	source := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kite-ca", Namespace: "konflux-kite"},
		Data: map[string][]byte{
			"ca.crt":  bundle,
			"tls.key": []byte("must not be copied"),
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

	hash, err := reconciler.reconcileRouteCA(context.Background(), tc, ui, kiteRouteCA)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(hash).To(Equal(contenthash.String(string(bundle))))

	destination := &corev1.ConfigMap{}
	g.Expect(c.Get(context.Background(), client.ObjectKey{Name: kiteCAConfigMapName, Namespace: uiNamespace}, destination)).To(Succeed())
	// Only the selected key is copied: the private key must not travel with it.
	g.Expect(destination.Data).To(Equal(map[string]string{"ca-bundle.crt": string(bundle)}))
	g.Expect(metav1.IsControlledBy(destination, ui)).To(BeTrue())

	lookupErr := errors.New("source Secret API unavailable")
	reconciler.SecretReader = kiteCAGetErrorClient{Client: c, err: lookupErr}
	hash, err = reconciler.reconcileRouteCA(context.Background(), tc, ui, kiteRouteCA)
	g.Expect(errors.Is(err, lookupErr)).To(BeTrue(), "reconcile error: %v", err)
	g.Expect(hash).To(BeEmpty())
	reconciler.SecretReader = nil

	t.Run("rejects an incomplete reference", func(t *testing.T) {
		g := NewWithT(t)
		incomplete := ui.DeepCopy()
		incomplete.Spec.Proxy.Endpoints.Kite.CABundleSecretRef.Namespace = ""
		_, err := reconciler.reconcileRouteCA(context.Background(), tc, incomplete, kiteRouteCA)
		g.Expect(err).To(MatchError(ContainSubstring("requires namespace, name, and key")))
	})

	t.Run("rejects a missing key", func(t *testing.T) {
		g := NewWithT(t)
		wrongKey := ui.DeepCopy()
		wrongKey.Spec.Proxy.Endpoints.Kite.CABundleSecretRef.Key = "absent"
		_, err := reconciler.reconcileRouteCA(context.Background(), tc, wrongKey, kiteRouteCA)
		g.Expect(err).To(MatchError(ContainSubstring("key not found")))
	})

	t.Run("rejects a certificate that is not a CA", func(t *testing.T) {
		g := NewWithT(t)
		leafOnly := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "leaf-ca", Namespace: "konflux-kite"},
			Data:       map[string][]byte{"ca.crt": kubeArchiveTestCertificate(g, false)},
		}
		g.Expect(c.Create(context.Background(), leafOnly)).To(Succeed())
		leafUI := ui.DeepCopy()
		leafUI.Spec.Proxy.Endpoints.Kite.CABundleSecretRef.Name = "leaf-ca"
		_, err := reconciler.reconcileRouteCA(context.Background(), tc, leafUI, kiteRouteCA)
		g.Expect(err).To(MatchError(ContainSubstring("not a CA")))
	})

	// A rejected apply must surface rather than report a hash for a bundle the
	// proxy was never pointed at.
	t.Run("returns the apply failure", func(t *testing.T) {
		g := NewWithT(t)
		applyErr := errors.New("ConfigMap apply rejected")
		failing := fake.NewClientBuilder().WithScheme(scheme).WithObjects(source.DeepCopy()).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
					if obj.GetName() == kiteCAConfigMapName {
						return applyErr
					}
					return nil
				},
			}).Build()
		failingTC := tracking.NewClientWithOwnership(failing, tracking.OwnershipConfig{
			Owner:             ui,
			OwnerLabelKey:     constant.KonfluxOwnerLabel,
			ComponentLabelKey: constant.KonfluxComponentLabel,
			Component:         "ui",
			FieldManager:      FieldManager,
		})
		failingReconciler := &KonfluxUIReconciler{Client: failing}
		hash, err := failingReconciler.reconcileRouteCA(context.Background(), failingTC, ui, kiteRouteCA)
		g.Expect(errors.Is(err, applyErr)).To(BeTrue(), "reconcile error: %v", err)
		g.Expect(hash).To(BeEmpty())
	})

	// Disabling the route must stop the bundle being published, even with a
	// reference still in the spec.
	for _, tt := range []struct {
		name string
		ui   *konfluxv1alpha1.KonfluxUI
	}{
		{name: "no proxy configuration", ui: &konfluxv1alpha1.KonfluxUI{}},
		{name: "disabled endpoint", ui: ui.DeepCopy()},
		{name: "no source reference", ui: ui.DeepCopy()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			switch tt.name {
			case "disabled endpoint":
				tt.ui.Spec.Proxy.Endpoints.Kite.Enabled = false
			case "no source reference":
				tt.ui.Spec.Proxy.Endpoints.Kite.CABundleSecretRef = nil
			}
			hash, err := reconciler.reconcileRouteCA(context.Background(), tc, tt.ui, kiteRouteCA)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(hash).To(BeEmpty())
		})
	}
}

func TestMapKiteCAConfigMapToUI(t *testing.T) {
	g := NewWithT(t)
	reconciler := &KonfluxUIReconciler{}
	tests := []struct {
		name string
		obj  client.Object
		want int
	}{
		{
			name: "published bundle enqueues the UI",
			obj:  &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: kiteCAConfigMapName, Namespace: uiNamespace}},
			want: 1,
		},
		{
			name: "another ConfigMap is ignored",
			obj:  &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "something-else", Namespace: uiNamespace}},
		},
		{
			name: "same name in another namespace is ignored",
			obj:  &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: kiteCAConfigMapName, Namespace: "other"}},
		},
		{
			name: "a non-ConfigMap is ignored",
			obj:  &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: kiteCAConfigMapName, Namespace: uiNamespace}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g.Expect(reconciler.mapCAConfigMapToUI(kiteRouteCA)(context.Background(), tt.obj)).To(HaveLen(tt.want))
		})
	}
}

func TestMapKiteCASecretToUI(t *testing.T) {
	g := NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())
	ui := kiteReconcileTestUI("konflux-kite")
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ui).Build()
	reconciler := &KonfluxUIReconciler{Client: c}

	tests := []struct {
		name string
		obj  client.Object
		want int
	}{
		{
			name: "the referenced Secret enqueues the UI",
			obj:  &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kite-ca", Namespace: "konflux-kite"}},
			want: 1,
		},
		{
			name: "an unrelated Secret is ignored",
			obj:  &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "konflux-kite"}},
		},
		{
			name: "a non-Secret is ignored",
			obj:  &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kite-ca", Namespace: "konflux-kite"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g.Expect(reconciler.mapCASecretToUI(kiteRouteCA)(context.Background(), tt.obj)).To(HaveLen(tt.want))
		})
	}
}
