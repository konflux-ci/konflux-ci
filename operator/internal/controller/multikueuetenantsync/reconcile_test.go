/*
Copyright 2025 Konflux CI.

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

package multikueuetenantsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/operatorimage"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

type fakeManifestSource struct {
	objects []client.Object
	err     error
}

func (f *fakeManifestSource) GetForComponent(_ manifests.Component) ([]client.Object, error) {
	if f.err != nil {
		return nil, f.err
	}
	// Deep-copy so a second Reconcile does not reuse ApplyOwned-mutated objects.
	out := make([]client.Object, len(f.objects))
	for i, o := range f.objects {
		out[i] = o.DeepCopyObject().(client.Object)
	}
	return out, nil
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	g := gomega.NewWithT(t)
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(appsv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(batchv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	return scheme
}

func newCR(spec konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec) *konfluxv1alpha1.KonfluxMultiKueueTenantSync {
	return &konfluxv1alpha1.KonfluxMultiKueueTenantSync{
		ObjectMeta: metav1.ObjectMeta{
			Name: CRName,
			UID:  types.UID("multikueue-tenant-sync-uid"),
		},
		Spec: spec,
	}
}

func tenantSyncNamespaceManifest() *corev1.Namespace {
	return &corev1.Namespace{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{Name: tenantSyncNamespace},
	}
}

// baseManifests returns Namespace + CronJob in apply order (Namespace first).
func baseManifests() []client.Object {
	return []client.Object{tenantSyncNamespaceManifest(), baseCronJob()}
}

func trackingClient(cl client.Client, cr *konfluxv1alpha1.KonfluxMultiKueueTenantSync) *tracking.Client {
	return tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner:             cr,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.MultiKueueTenantSync),
		FieldManager:      FieldManager,
	})
}

func TestReconcileNotFound(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cl := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{Client: cl, Scheme: scheme}
	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())
}

func TestReconcileSuccess(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "spoke-a", SpokeName: "spoke-a"},
		},
	})
	spokeSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke-a", Namespace: tenantSyncNamespace},
		Data:       map[string][]byte{tenantsync.SpokeKubeconfigFileName: []byte("kc")},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(cr, spokeSecret).
		WithStatusSubresource(cr).
		Build()

	r := &KonfluxMultiKueueTenantSyncReconciler{
		Client:        cl,
		Scheme:        scheme,
		ObjectStore:   &fakeManifestSource{objects: baseManifests()},
		operatorImage: "quay.io/konflux-ci/konflux-operator:test",
	}
	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())

	updated := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{Name: CRName}, updated)).To(gomega.Succeed())
	g.Expect(updated.Status.Conditions).NotTo(gomega.BeEmpty())
}

func TestReconcileRejectsEmptySpokeRefs(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{})
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(cr).
		WithStatusSubresource(cr).
		Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{
		Client:        cl,
		Scheme:        scheme,
		ObjectStore:   &fakeManifestSource{objects: baseManifests()},
		operatorImage: "quay.io/konflux-ci/konflux-operator:test",
	}
	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("spokeKubeconfigSecretRefs must contain at least one")))
}

func TestReconcileSecretMissing(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "missing-secret"},
		},
	})
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(cr).
		WithStatusSubresource(cr).
		Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{
		Client: cl, Scheme: scheme,
		ObjectStore:   &fakeManifestSource{objects: baseManifests()},
		operatorImage: "img:test",
	}
	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("not found"))
}

func TestReconcileCleanInstallVerifiesSpokeSecretAfterNamespace(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "spoke-a", SpokeName: "spoke-a"},
		},
	})
	src := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke-a", Namespace: tenantSyncNamespace},
		Data:       map[string][]byte{tenantsync.SpokeKubeconfigFileName: []byte("kc")},
	}

	var sawTenantSyncNS bool
	var gotSecretBeforeNS bool
	// Regression: Secret verify runs after applyManifests creates tenant-sync NS.
	// Pre-create the Secret in the client store; Get must not run before NS apply.
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(cr, src).
		WithStatusSubresource(cr).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context,
				c client.WithWatch,
				obj client.Object,
				patch client.Patch,
				opts ...client.PatchOption,
			) error {
				if ns, ok := obj.(*corev1.Namespace); ok && ns.Name == tenantSyncNamespace {
					sawTenantSyncNS = true
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				if _, ok := obj.(*corev1.Secret); ok &&
					key.Namespace == tenantSyncNamespace && key.Name == "spoke-a" &&
					!sawTenantSyncNS {
					gotSecretBeforeNS = true
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).
		Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{
		Client:        cl,
		Scheme:        scheme,
		ObjectStore:   &fakeManifestSource{objects: baseManifests()},
		operatorImage: "img:test",
	}
	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: CRName}})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(sawTenantSyncNS).To(gomega.BeTrue())
	g.Expect(gotSecretBeforeNS).To(gomega.BeFalse(),
		"must not verify spoke Secret before tenant-sync Namespace is applied")
}

func TestReconcileRejectsCrossNamespaceSpokeSecret(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "spoke-a", Namespace: "other-ns", SpokeName: "spoke-a"},
		},
	})
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(cr).
		WithStatusSubresource(cr).
		Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{
		Client:        cl,
		Scheme:        scheme,
		ObjectStore:   &fakeManifestSource{objects: baseManifests()},
		operatorImage: "img:test",
	}
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: CRName}})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("cross-namespace copy is not supported")))
}

func TestReconcileRemovesOrphanedLegacySecretCopies(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "spoke-a", SpokeName: "spoke-a"},
		},
	})
	spokeSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke-a", Namespace: tenantSyncNamespace},
		Data:       map[string][]byte{tenantsync.SpokeKubeconfigFileName: []byte("kc-a")},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(cr, spokeSecret).
		WithStatusSubresource(cr).
		Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{
		Client:        cl,
		Scheme:        scheme,
		ObjectStore:   &fakeManifestSource{objects: baseManifests()},
		operatorImage: "img:test",
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: CRName}}
	_, err := r.Reconcile(ctx, req)
	g.Expect(err).NotTo(gomega.HaveOccurred())

	// Seed owned leftovers from the pre-removal path: copy-* Secrets and the
	// former tenant-sync-secrets Role/RoleBinding (listed in CleanupGVKs).
	var live konfluxv1alpha1.KonfluxMultiKueueTenantSync
	g.Expect(cl.Get(ctx, types.NamespacedName{Name: CRName}, &live)).To(gomega.Succeed())
	tc := trackingClient(cl, &live)
	legacySecret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "copy-other-ns-spoke-b",
			Namespace: tenantSyncNamespace,
		},
		Data: map[string][]byte{tenantsync.SpokeKubeconfigFileName: []byte("kc-b")},
	}
	legacyRole := &rbacv1.Role{
		TypeMeta: metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "tenant-sync-secrets",
			Namespace: tenantSyncNamespace,
		},
	}
	legacyRoleBinding := &rbacv1.RoleBinding{
		TypeMeta: metav1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "RoleBinding"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "tenant-sync-secrets",
			Namespace: tenantSyncNamespace,
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "Role",
			Name:     "tenant-sync-secrets",
		},
	}
	g.Expect(tc.ApplyOwned(ctx, legacySecret)).To(gomega.Succeed())
	g.Expect(tc.ApplyOwned(ctx, legacyRole)).To(gomega.Succeed())
	g.Expect(tc.ApplyOwned(ctx, legacyRoleBinding)).To(gomega.Succeed())

	// New tracking client for the next reconcile (fresh tracked set).
	_, err = r.Reconcile(ctx, req)
	g.Expect(err).NotTo(gomega.HaveOccurred())

	nn := types.NamespacedName{Name: "copy-other-ns-spoke-b", Namespace: tenantSyncNamespace}
	g.Expect(apierrors.IsNotFound(cl.Get(ctx, nn, &corev1.Secret{}))).To(gomega.BeTrue(),
		"legacy copy-* Secret must be orphan-cleaned")
	secretsRbacNN := types.NamespacedName{Name: "tenant-sync-secrets", Namespace: tenantSyncNamespace}
	g.Expect(apierrors.IsNotFound(cl.Get(ctx, secretsRbacNN, &rbacv1.Role{}))).To(gomega.BeTrue(),
		"legacy tenant-sync-secrets Role must be orphan-cleaned")
	g.Expect(apierrors.IsNotFound(cl.Get(ctx, secretsRbacNN, &rbacv1.RoleBinding{}))).To(gomega.BeTrue(),
		"legacy tenant-sync-secrets RoleBinding must be orphan-cleaned")
}

func TestEnsureSpokeKubeconfigSecrets(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{})
	dstNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tenantSyncNamespace}}
	sameNS := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "local-spoke", Namespace: tenantSyncNamespace},
		Data:       map[string][]byte{tenantsync.SpokeKubeconfigFileName: []byte("kc")},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, dstNS, sameNS).Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{Client: cl, Scheme: scheme}

	g.Expect(r.ensureSpokeKubeconfigSecrets(ctx, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "local-spoke"},
		},
	})).To(gomega.Succeed())

	g.Expect(r.ensureSpokeKubeconfigSecrets(ctx, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "spoke-a", Namespace: "other-ns"},
		},
	})).To(gomega.MatchError(gomega.ContainSubstring("cross-namespace copy is not supported")))
}

func TestEnsureSpokeKubeconfigSecretsErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{})
	src := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "spoke-a", Namespace: tenantSyncNamespace},
		Data:       map[string][]byte{"wrong-key": []byte("kc")},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, src).Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{Client: cl, Scheme: scheme}

	err := r.ensureSpokeKubeconfigSecrets(ctx, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "spoke-a"},
		},
	})
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("missing key")))
}

func TestApplyManifestsFailures(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{})
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	tc := trackingClient(cl, cr)

	r := &KonfluxMultiKueueTenantSyncReconciler{
		Client: cl, Scheme: scheme,
		ObjectStore:   &fakeManifestSource{err: errors.New("boom")},
		operatorImage: "img:test",
	}
	err := r.applyManifests(context.Background(), tc, &cr.Spec)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("failed to get manifests")))

	badCJ := baseCronJob()
	badCJ.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Name = "wrong"
	r.ObjectStore = &fakeManifestSource{objects: []client.Object{badCJ}}
	err = r.applyManifests(context.Background(), tc, &cr.Spec)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("failed to customize CronJob")))

	prevRetry := operatorimage.DefaultRetry
	operatorimage.DefaultRetry = wait.Backoff{Steps: 1}
	t.Cleanup(func() { operatorimage.DefaultRetry = prevRetry })
	r.operatorImage = ""
	r.ObjectStore = &fakeManifestSource{objects: []client.Object{baseCronJob()}}
	err = r.applyManifests(context.Background(), tc, &cr.Spec)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("failed to resolve operator image")))
}

func TestApplyManifestsApplyOwnedFailure(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{})
	ns := &corev1.Namespace{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{Name: "apply-fail-ns"},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(
			ctx context.Context,
			c client.WithWatch,
			obj client.Object,
			patch client.Patch,
			opts ...client.PatchOption,
		) error {
			if obj.GetName() == "apply-fail-ns" {
				return fmt.Errorf("simulated apply failure")
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	tc := trackingClient(cl, cr)
	r := &KonfluxMultiKueueTenantSyncReconciler{
		Client: cl, Scheme: scheme,
		ObjectStore:   &fakeManifestSource{objects: []client.Object{ns}},
		operatorImage: "img:test",
	}
	err := r.applyManifests(context.Background(), tc, &cr.Spec)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("simulated apply failure")))
}

func TestCachedOperatorImage(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "op", Namespace: "konflux-operator"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: operatorimage.ManagerContainerName, Image: "img:from-pod",
			}},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pod).Build()
	t.Setenv(operatorimage.PodNameEnv, "op")
	t.Setenv(operatorimage.PodNamespaceEnv, "konflux-operator")

	r := &KonfluxMultiKueueTenantSyncReconciler{Client: cl, Scheme: scheme, APIReader: cl}
	img, err := r.cachedOperatorImage(context.Background())
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(img).To(gomega.Equal("img:from-pod"))

	// Cached on second call.
	r.Client = nil
	r.APIReader = nil
	img, err = r.cachedOperatorImage(context.Background())
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(img).To(gomega.Equal("img:from-pod"))
}

func TestMapSpokeSecret(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR(konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "local-secret"},
		},
	})
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	r := &KonfluxMultiKueueTenantSyncReconciler{Client: cl, Scheme: scheme}

	g.Expect(r.mapSpokeSecret(context.Background(), &corev1.ConfigMap{})).To(gomega.BeNil())

	// Foreign namespaces are ignored (no cross-namespace copy / watch mapping).
	g.Expect(r.mapSpokeSecret(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "local-secret", Namespace: "other-ns"},
	})).To(gomega.BeEmpty())

	reqs := r.mapSpokeSecret(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "local-secret", Namespace: tenantSyncNamespace},
	})
	g.Expect(reqs).To(gomega.HaveLen(1))
	g.Expect(reqs[0].Name).To(gomega.Equal(CRName))

	g.Expect(r.mapSpokeSecret(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: tenantSyncNamespace},
	})).To(gomega.BeEmpty())
}

func TestCleanupGVKsAreNamespacedWhileAllowListNil(t *testing.T) {
	g := gomega.NewWithT(t)
	// tracking.IsAllowed(nil, cluster-scoped, ...) is allow-all. Safety for this
	// component is that CleanupGVKs stays namespaced-only while the allow list is nil.
	g.Expect(ClusterScopedAllowList).To(gomega.BeNil())

	// Kinds that are cluster-scoped in the APIs this controller touches.
	clusterScopedKind := map[string]struct{}{
		"Namespace":                {},
		"ClusterRole":              {},
		"ClusterRoleBinding":       {},
		"PersistentVolume":         {},
		"CustomResourceDefinition": {},
	}
	for _, gvk := range CleanupGVKs {
		_, bad := clusterScopedKind[gvk.Kind]
		g.Expect(bad).To(gomega.BeFalse(),
			"CleanupGVKs must not include cluster-scoped kind %s while ClusterScopedAllowList is nil", gvk)
	}
}

func TestSpokeNameValidationAndHelpers(t *testing.T) {
	g := gomega.NewWithT(t)
	g.Expect(validateSpokeName("konflux-spoke-1")).To(gomega.Succeed())
	g.Expect(validateSpokeName("../etc")).To(gomega.HaveOccurred())
	g.Expect(validateSpokeName("foo.bar")).To(gomega.HaveOccurred())
	g.Expect(validateSpokeName(strings.Repeat("a", maxSpokeNameLen+1))).To(gomega.HaveOccurred())
	g.Expect(validateSpokeName(strings.Repeat("a", maxSpokeNameLen))).To(gomega.Succeed())
	g.Expect(volumeNameForSpoke("spoke-1")).To(gomega.Equal("spoke-spoke-1"))
	g.Expect(volumeNameForSpoke(strings.Repeat("a", maxSpokeNameLen))).To(gomega.HaveLen(63))
	g.Expect(containerIndex([]corev1.Container{{Name: "x"}}, "tenantsync")).To(gomega.Equal(-1))
	g.Expect(containerIndex([]corev1.Container{{Name: cronJobContainerName}}, cronJobContainerName)).To(gomega.Equal(0))
}

func TestCustomizeCronJobDefaultsAndMissingContainer(t *testing.T) {
	g := gomega.NewWithT(t)
	oneSpoke := &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: []konfluxv1alpha1.SpokeKubeconfigSecretRef{
			{Name: "spoke-a", SpokeName: "spoke-a"},
		},
	}
	cj := baseCronJob()
	cj.Spec.Schedule = ""
	g.Expect(customizeCronJob(cj, oneSpoke, "img:1")).To(gomega.Succeed())
	g.Expect(cj.Spec.Schedule).To(gomega.Equal(defaultSchedule))
	g.Expect(cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds).NotTo(gomega.BeNil())
	g.Expect(*cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds).To(gomega.Equal(defaultActiveDeadlineSeconds))

	custom := int64(120)
	cj2 := baseCronJob()
	g.Expect(customizeCronJob(cj2, &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{
		SpokeKubeconfigSecretRefs: oneSpoke.SpokeKubeconfigSecretRefs,
		CronJob: &konfluxv1alpha1.MultiKueueTenantSyncCronJobSpec{
			ActiveDeadlineSeconds: &custom,
		},
	}, "img:1")).To(gomega.Succeed())
	g.Expect(*cj2.Spec.JobTemplate.Spec.ActiveDeadlineSeconds).To(gomega.Equal(int64(120)))

	g.Expect(customizeCronJob(baseCronJob(), nil, "img:1")).To(gomega.MatchError(
		gomega.ContainSubstring("spokeKubeconfigSecretRefs must contain at least one")))

	bad := baseCronJob()
	bad.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Name = "other"
	g.Expect(customizeCronJob(bad, oneSpoke, "img:1")).To(gomega.HaveOccurred())
}
