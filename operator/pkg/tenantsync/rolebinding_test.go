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

package tenantsync

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/go-logr/logr"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func hubWithTenantA(t *testing.T) client.Client {
	t.Helper()
	return newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cluster-pipeline-queue", ""),
	)
}

func managedSpokeTenantANS() *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-ns-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
			Labels: map[string]string{"konflux-ci.dev/type": "tenant"},
		},
	}
}

func TestSyncLeavesUnmanagedMultiKueueRoleBindingAlone(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	preexisting := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      MultiKueueWorkloadRoleBindingName,
			Namespace: "tenant-a",
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     "other-role",
		},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      "other-sa",
			Namespace: "other-ns",
		}},
	}
	spoke := newClient(t, preexisting)

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var rb rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rb)).To(gomega.Succeed())
	g.Expect(rb.Annotations[AnnotationManagedBy]).To(gomega.BeEmpty())
	g.Expect(rb.RoleRef.Name).To(gomega.Equal("other-role"))
	g.Expect(rb.Subjects[0].Name).To(gomega.Equal("other-sa"))
}

func TestSyncKeepsOtherHubMultiKueueRoleBinding(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	otherHub := desiredSpokeMultiKueueRoleBinding("hub-other", "tenant-a", "ns-other")
	otherHub.UID = "rb-other"
	otherHub.ResourceVersion = "1"
	spoke := newClient(t, otherHub)

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var rb rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rb)).To(gomega.Succeed())
	g.Expect(rb.Annotations[AnnotationSourceHub]).To(gomega.Equal("hub-other"))
	g.Expect(rb.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-other"))
}

func TestSyncReconcilesDriftedMultiKueueRoleBinding(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	drifted := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a")
	drifted.UID = "rb-1"
	drifted.ResourceVersion = "1"
	drifted.Subjects = []rbacv1.Subject{{
		Kind:      rbacv1.ServiceAccountKind,
		Name:      "wrong-sa",
		Namespace: MultiKueueServiceAccountNamespace,
	}}
	spoke := newClient(t, drifted)

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var rb rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rb)).To(gomega.Succeed())
	g.Expect(rb.Subjects).To(gomega.Equal([]rbacv1.Subject{{
		Kind:      rbacv1.ServiceAccountKind,
		Name:      MultiKueueServiceAccountName,
		Namespace: MultiKueueServiceAccountNamespace,
	}}))
	g.Expect(rb.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a"))
}

func TestSyncReconcilesMultiKueueRoleBindingRoleRefDrift(t *testing.T) {
	// roleRef is immutable on a real API server; repair must delete+recreate
	// (fake client would accept a Patch of roleRef and hide the bug).
	g := gomega.NewWithT(t)
	ctx := context.Background()

	drifted := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a")
	drifted.UID = "rb-1"
	drifted.ResourceVersion = "1"
	drifted.RoleRef.Name = "wrong-cluster-role"

	var patched, deleted atomic.Bool
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).WithObjects(spokeObjects(drifted)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption,
			) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					patched.Store(true)
					return fmt.Errorf("RoleBinding.roleRef is immutable")
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					deleted.Store(true)
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	g.Expect(patched.Load()).To(gomega.BeFalse(), "RoleRef drift must not Patch")
	g.Expect(deleted.Load()).To(gomega.BeTrue(), "RoleRef drift must Delete before recreate")

	var rb rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rb)).To(gomega.Succeed())
	g.Expect(rb.RoleRef.Name).To(gomega.Equal(MultiKueueWorkloadClusterRoleName))
}

func TestMultiKueueRoleBindingSpecEqualSubjectLenMismatch(t *testing.T) {
	g := gomega.NewWithT(t)
	want := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a")
	have := want.DeepCopy()
	have.Subjects = nil
	g.Expect(multiKueueRoleBindingSpecEqual(have, want)).To(gomega.BeFalse())
}

func TestSyncFailsCreateWhenMultiKueueClusterRoleMissing(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	// SA present, ClusterRole absent — bare fake client (no spokeObjects).
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
			Name: MultiKueueServiceAccountName, Namespace: MultiKueueServiceAccountNamespace,
		}},
	).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("ClusterRole")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(MultiKueueWorkloadClusterRoleName)))

	err = spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "no RoleBinding when ClusterRole missing: %v", err)
}

func TestSyncFailsCreateWhenMultiKueueServiceAccountMissing(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: MultiKueueWorkloadClusterRoleName}},
	).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("ServiceAccount")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(MultiKueueServiceAccountName)))

	err = spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "no RoleBinding when SA missing: %v", err)
}

func TestSyncGCsMultiKueueRoleBindingWhenHubNamespaceGone(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t, kubeSystem("hub-1"))
	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-gone",
			UID:  "spoke-ns-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "old-ns",
			},
		},
	}
	spokeRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-gone", "old-ns")
	spokeRB.UID = "rb-gone"
	spokeRB.ResourceVersion = "1"
	// Extra RoleBinding in the namespace is ignored by name filter.
	otherRB := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "other-binding", Namespace: "tenant-gone"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "x"},
	}
	spoke := newClient(t, spokeNS, spokeRB, otherRB)

	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-gone",
	}, &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "RoleBinding should be GC'd: %v", err)

	err = spoke.Get(ctx, types.NamespacedName{Name: "tenant-gone"}, &corev1.Namespace{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "Namespace should be GC'd: %v", err)
}

func TestSyncKeepsMultiKueueRoleBindingWhenHubNamespaceUnlabeled(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hubNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant-a", UID: "ns-a"},
	}
	hub := newClient(t, kubeSystem("hub-1"), hubNS)
	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-ns-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	spokeRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a")
	spokeRB.UID = "rb-a"
	spokeRB.ResourceVersion = "1"
	spoke := newClient(t, spokeNS, spokeRB)

	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rbacv1.RoleBinding{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &corev1.Namespace{})).To(gomega.Succeed())
}

func TestSyncDoesNotCreateMultiKueueRoleBindingInUnmanagedNamespace(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant-a", UID: "preexisting"},
	}
	spoke := newClient(t, spokeNS)

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "no RoleBinding in unmanaged NS: %v", err)
}

func TestSyncReplacesMultiKueueRoleBindingSourceUIDWithoutNamespaceReplace(t *testing.T) {
	// Managed NS already matches hub UID; only the RoleBinding carries a stale
	// source-namespace-uid — exercises replaceSpokeMultiKueueRoleBinding directly.
	g := gomega.NewWithT(t)
	ctx := context.Background()

	staleRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a-old")
	staleRB.UID = "rb-old"
	staleRB.ResourceVersion = "1"
	spoke := newClient(t, managedSpokeTenantANS(), staleRB)

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var rb rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rb)).To(gomega.Succeed())
	g.Expect(rb.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a"))
	g.Expect(rb.Subjects[0].Name).To(gomega.Equal(MultiKueueServiceAccountName))
}

func TestSyncReplacesMultiKueueRoleBindingAfterHubNamespaceUIDChange(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	shortNamespaceDeleteWait(t)

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a-new"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cluster-pipeline-queue", ""),
	)
	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a-old",
			},
			Labels: map[string]string{"konflux-ci.dev/type": "tenant"},
		},
	}
	oldRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a-old")
	oldRB.UID = "rb-old"
	oldRB.ResourceVersion = "1"
	spoke := newClient(t, spokeNS, oldRB)

	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "spoke-1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a-new"))

	var rb rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rb)).To(gomega.Succeed())
	g.Expect(rb.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a-new"))
}

func TestSyncToleratesMultiKueueRoleBindingAlreadyExists(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	var created atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).WithObjects(spokeObjects()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(
				ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption,
			) error {
				if rb, ok := obj.(*rbacv1.RoleBinding); ok && rb.Name == MultiKueueWorkloadRoleBindingName {
					if !created.Load() {
						created.Store(true)
						desired := obj.DeepCopyObject().(client.Object)
						if err := c.Create(ctx, desired); err != nil {
							return err
						}
						return apierrors.NewAlreadyExists(
							schema.GroupResource{Group: rbacv1.GroupName, Resource: "rolebindings"},
							rb.Name)
					}
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rbacv1.RoleBinding{})).To(gomega.Succeed())
}

func TestSyncMultiKueueRoleBindingCreateError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					return fmt.Errorf("create rolebinding denied")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("create RoleBinding")))
}

func TestSyncMultiKueueRoleBindingAlreadyExistsGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	var createReturnedAlreadyExists atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if rb, ok := obj.(*rbacv1.RoleBinding); ok {
					createReturnedAlreadyExists.Store(true)
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Group: rbacv1.GroupName, Resource: "rolebindings"},
						rb.Name)
				}
				return c.Create(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				// Initial Get must be NotFound so we enter Create; only the
				// post-AlreadyExists Get fails.
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					if createReturnedAlreadyExists.Load() {
						return fmt.Errorf("get denied after AlreadyExists")
					}
					return apierrors.NewNotFound(
						schema.GroupResource{Group: rbacv1.GroupName, Resource: "rolebindings"},
						key.Name)
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after AlreadyExists")))
}

func TestSyncMultiKueueRoleBindingInitialGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					return fmt.Errorf("get rolebinding denied")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get RoleBinding")))
}

func TestSyncMultiKueueRoleBindingPatchError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	drifted := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a")
	drifted.UID = "rb-1"
	drifted.ResourceVersion = "1"
	drifted.Subjects = []rbacv1.Subject{{
		Kind: rbacv1.ServiceAccountKind, Name: "wrong-sa", Namespace: MultiKueueServiceAccountNamespace,
	}}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS(), drifted)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption,
			) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					return fmt.Errorf("patch denied")
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("patch RoleBinding")))
}

func TestSyncReplaceMultiKueueRoleBindingDeleteError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	staleRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a-old")
	staleRB.UID = "rb-old"
	staleRB.ResourceVersion = "1"
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS(), staleRB)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					return fmt.Errorf("delete denied")
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("delete RoleBinding")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("for replace"))
}

func TestSyncReplaceMultiKueueRoleBindingCreateError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	staleRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a-old")
	staleRB.UID = "rb-old"
	staleRB.ResourceVersion = "1"
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS(), staleRB)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					return fmt.Errorf("create denied after replace")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after replace")))
}

func TestSyncReplaceMultiKueueRoleBindingAlreadyExistsReclaims(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	staleRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a-old")
	staleRB.UID = "rb-old"
	staleRB.ResourceVersion = "1"
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS(), staleRB)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if rb, ok := obj.(*rbacv1.RoleBinding); ok {
					desired := obj.DeepCopyObject().(client.Object)
					if err := c.Create(ctx, desired); err != nil && !apierrors.IsAlreadyExists(err) {
						return err
					}
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Group: rbacv1.GroupName, Resource: "rolebindings"},
						rb.Name)
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var rb rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rb)).To(gomega.Succeed())
	g.Expect(rb.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a"))
}

func TestSyncReplaceMultiKueueRoleBindingAlreadyExistsGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	staleRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a-old")
	staleRB.UID = "rb-old"
	staleRB.ResourceVersion = "1"
	var deleting atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS(), staleRB)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					deleting.Store(true)
				}
				return c.Delete(ctx, obj, opts...)
			},
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if rb, ok := obj.(*rbacv1.RoleBinding); ok {
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Group: rbacv1.GroupName, Resource: "rolebindings"},
						rb.Name)
				}
				return c.Create(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok && deleting.Load() {
					return fmt.Errorf("get denied after replace AlreadyExists")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after replace AlreadyExists")))
}

func TestSyncReplaceMultiKueueRoleBindingAlreadyExistsOwnershipMismatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	staleRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a-old")
	staleRB.UID = "rb-old"
	staleRB.ResourceVersion = "1"
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS(), staleRB)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if rb, ok := obj.(*rbacv1.RoleBinding); ok {
					// Race winner: unmanaged same-name RoleBinding (nested c is
					// the unintercepted fake client).
					race := rb.DeepCopy()
					race.ResourceVersion = ""
					race.UID = ""
					race.Annotations = nil
					race.Subjects = nil
					if err := c.Create(ctx, race); err != nil {
						return fmt.Errorf("plant unmanaged race winner: %w", err)
					}
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Group: rbacv1.GroupName, Resource: "rolebindings"},
						rb.Name)
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("ownership mismatch")))
}

func TestSyncReplaceMultiKueueRoleBindingAlreadyExistsSpecMismatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	staleRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a-old")
	staleRB.UID = "rb-old"
	staleRB.ResourceVersion = "1"
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantANS(), staleRB)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if rb, ok := obj.(*rbacv1.RoleBinding); ok {
					// Owned for this hub UID but drifted Subjects.
					race := rb.DeepCopy()
					race.ResourceVersion = ""
					race.UID = ""
					race.Annotations = map[string]string{
						AnnotationManagedBy:          ManagedByValue,
						AnnotationSourceHub:          "hub-1",
						AnnotationSourceNamespaceUID: "ns-a",
					}
					race.Subjects = []rbacv1.Subject{{
						Kind: rbacv1.ServiceAccountKind, Name: "wrong-sa",
						Namespace: MultiKueueServiceAccountNamespace,
					}}
					if err := c.Create(ctx, race); err != nil {
						return fmt.Errorf("plant owned race winner: %w", err)
					}
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Group: rbacv1.GroupName, Resource: "rolebindings"},
						rb.Name)
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("spec mismatch")))
}

func TestSyncGCMultiKueueRoleBindingGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-gone",
			UID:  "spoke-ns-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "old-ns",
			},
		},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).WithObjects(spokeObjects(spokeNS)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
				opts ...client.GetOption,
			) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					return fmt.Errorf("get rolebinding failed")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: newClient(t, kubeSystem("hub-1")), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get RoleBinding")))
}

func TestSyncGCMultiKueueRoleBindingSkipsIncompleteMarkers(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-gone",
			UID:  "spoke-ns-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "old-ns",
			},
		},
	}
	// managed-by + source-hub set but empty source-namespace-uid → skip delete.
	incomplete := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      MultiKueueWorkloadRoleBindingName,
			Namespace: "tenant-gone",
			UID:       "rb-inc",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "hub-1",
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: MultiKueueWorkloadClusterRoleName,
		},
	}
	spoke := newClient(t, spokeNS, incomplete)

	g.Expect((&Syncer{
		Hub: newClient(t, kubeSystem("hub-1")), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	// Namespace GC still removes the managed NS; RoleBinding may go with it in
	// real clusters. Fake client keeps namespaced objects — incomplete RB must
	// not be deleted by RoleBinding GC before NS delete.
	// After Sync, NS is gone; incomplete RB may remain in the fake tracker.
	err := spoke.Get(ctx, types.NamespacedName{Name: "tenant-gone"}, &corev1.Namespace{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue())
}

func TestSyncGCMultiKueueRoleBindingSkipsHubLookupError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)

	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-gone",
			UID:  "spoke-ns-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "old-ns",
			},
		},
	}
	spokeRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-gone", "old-ns")
	spokeRB.UID = "rb-gone"
	spokeRB.ResourceVersion = "1"
	spoke := newClient(t, spokeNS, spokeRB)

	hub := fake.NewClientBuilder().WithScheme(scheme).WithObjects(kubeSystem("hub-1")).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if ns, ok := obj.(*corev1.Namespace); ok && key.Name == "tenant-gone" {
					_ = ns
					return fmt.Errorf("hub api unavailable")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	// Hub lookup error on orphan checks → skip deletes (NS + RoleBinding stay).
	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-gone",
	}, &rbacv1.RoleBinding{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-gone"}, &corev1.Namespace{})).To(gomega.Succeed())
}

func TestSyncGCMultiKueueRoleBindingDeleteError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)

	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-gone",
			UID:  "spoke-ns-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "old-ns",
			},
		},
	}
	spokeRB := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-gone", "old-ns")
	spokeRB.UID = "rb-gone"
	spokeRB.ResourceVersion = "1"
	spoke := fake.NewClientBuilder().WithScheme(scheme).WithObjects(spokeObjects(spokeNS, spokeRB)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*rbacv1.RoleBinding); ok {
					return fmt.Errorf("delete rolebinding denied")
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: newClient(t, kubeSystem("hub-1")), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("delete RoleBinding")))
}

func TestSyncGCSkipsUnmanagedNamedMultiKueueRoleBinding(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-gone",
			UID:  "spoke-ns-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "old-ns",
			},
		},
	}
	unmanaged := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-gone", UID: "u1",
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: MultiKueueWorkloadClusterRoleName,
		},
	}
	spoke := newClient(t, spokeNS, unmanaged)

	g.Expect((&Syncer{
		Hub: newClient(t, kubeSystem("hub-1")), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	// Unmanaged RoleBinding is not deleted by RoleBinding GC (!ownedByThisHub).
	// Namespace GC still removes the managed NS afterward.
	err := spoke.Get(ctx, types.NamespacedName{Name: "tenant-gone"}, &corev1.Namespace{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue())
}

func TestSyncKeepsMultiKueueRoleBindingWhenAlreadyEqual(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	rb := desiredSpokeMultiKueueRoleBinding("hub-1", "tenant-a", "ns-a")
	rb.UID = "rb-1"
	rb.ResourceVersion = "1"
	spoke := newClient(t, managedSpokeTenantANS(), rb)

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var got rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &got)).To(gomega.Succeed())
	g.Expect(got.UID).To(gomega.Equal(types.UID("rb-1")))
}

func TestSyncKeepsIncompleteSourceUIDMultiKueueRoleBinding(t *testing.T) {
	// This hub's markers but empty source-namespace-uid: not replace, not mutate.
	g := gomega.NewWithT(t)
	ctx := context.Background()

	incomplete := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      MultiKueueWorkloadRoleBindingName,
			Namespace: "tenant-a",
			UID:       "rb-inc",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "hub-1",
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "leave-me",
		},
	}
	spoke := newClient(t, incomplete)

	g.Expect((&Syncer{
		Hub: hubWithTenantA(t), Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var rb rbacv1.RoleBinding
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rb)).To(gomega.Succeed())
	g.Expect(rb.RoleRef.Name).To(gomega.Equal("leave-me"))
}
