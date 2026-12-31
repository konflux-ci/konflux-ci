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

func newCR() *konfluxv1alpha1.KonfluxMultiKueueTenantSync {
	return &konfluxv1alpha1.KonfluxMultiKueueTenantSync{
		ObjectMeta: metav1.ObjectMeta{
			Name: CRName,
			UID:  types.UID("multikueue-tenant-sync-uid"),
		},
		Spec: konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{},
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
	cr := newCR()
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
	g.Expect(err).NotTo(gomega.HaveOccurred())

	updated := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{Name: CRName}, updated)).To(gomega.Succeed())
	g.Expect(updated.Status.Conditions).NotTo(gomega.BeEmpty())

	// Verify CronJob was applied with the selector arg.
	cj := &batchv1.CronJob{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{
		Name: cronJobName, Namespace: tenantSyncNamespace,
	}, cj)).To(gomega.Succeed())
	g.Expect(cj.Spec.Suspend).NotTo(gomega.BeNil())
	g.Expect(*cj.Spec.Suspend).To(gomega.BeFalse())
	g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args).To(
		gomega.ContainElement("--spoke-kubeconfig-selector=" + tenantsync.DefaultSpokeKubeconfigSelector))
}

func TestReconcileCustomSelector(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR()
	cr.Spec.SpokeKubeconfigSelector = "multikueue.konflux-ci.dev/spoke,environment=production"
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
	g.Expect(err).NotTo(gomega.HaveOccurred())

	cj := &batchv1.CronJob{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{
		Name: cronJobName, Namespace: tenantSyncNamespace,
	}, cj)).To(gomega.Succeed())
	g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args).To(
		gomega.ContainElement("--spoke-kubeconfig-selector=multikueue.konflux-ci.dev/spoke,environment=production"))
}

func TestReconcileRemovesOrphanedLegacySecretCopies(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	cr := newCR()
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

func TestApplyManifestsFailures(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR()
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
	r.ObjectStore = &fakeManifestSource{objects: []client.Object{
		tenantSyncNamespaceManifest(),
		badCJ,
	}}
	err = r.applyManifests(context.Background(), tc, &cr.Spec)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("failed to customize CronJob")))

	prevRetry := operatorimage.DefaultRetry
	operatorimage.DefaultRetry = wait.Backoff{Steps: 1}
	t.Cleanup(func() { operatorimage.DefaultRetry = prevRetry })
	r.operatorImage = ""
	r.ObjectStore = &fakeManifestSource{objects: baseManifests()}
	err = r.applyManifests(context.Background(), tc, &cr.Spec)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("failed to resolve operator image")))
}

func TestApplyManifestsApplyOwnedFailure(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := testScheme(t)
	cr := newCR()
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
	r := &KonfluxMultiKueueTenantSyncReconciler{}

	g.Expect(r.mapSpokeSecret(context.Background(), &corev1.ConfigMap{})).To(gomega.BeNil())

	// Foreign namespaces are ignored.
	g.Expect(r.mapSpokeSecret(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "some-secret", Namespace: "other-ns"},
	})).To(gomega.BeEmpty())

	// Any Secret in tenant-sync enqueues the singleton CR.
	reqs := r.mapSpokeSecret(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "some-secret", Namespace: tenantSyncNamespace},
	})
	g.Expect(reqs).To(gomega.Equal([]ctrl.Request{{
		NamespacedName: types.NamespacedName{Name: CRName},
	}}))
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

func TestContainerIndex(t *testing.T) {
	g := gomega.NewWithT(t)
	g.Expect(containerIndex([]corev1.Container{{Name: "x"}})).To(gomega.Equal(-1))
	g.Expect(containerIndex([]corev1.Container{{Name: cronJobContainerName}})).To(gomega.Equal(0))
}
