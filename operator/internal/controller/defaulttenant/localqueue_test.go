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

package defaulttenant

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/testutil"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

func TestSyncLocalQueue_SkipsWhenDisabled(t *testing.T) {
	g := gomega.NewWithT(t)
	r, tc, dt := newLocalQueueTestHarness(t, nil)

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{}))
	g.Expect(cond).To(gomega.Equal(metav1.Condition{}))
}

func TestReconcile_LocalQueueDisabledOmitsCondition(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(appsv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid", Generation: 1},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(dt).
		WithObjects(dt).
		Build()

	r := &KonfluxDefaultTenantReconciler{
		Client:      cl,
		APIReader:   cl,
		Scheme:      scheme,
		ObjectStore: testutil.GetTestObjectStore(t),
	}

	_, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())

	updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{Name: CRName}, updated)).To(gomega.Succeed())
	g.Expect(meta.FindStatusCondition(updated.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)).
		To(gomega.BeNil(), "default-off must not publish LocalQueueProvisioned")
}

func TestReconcile_LocalQueueOptOutClearsCondition(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(appsv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid", Generation: 1},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled},
		},
	}
	defaultCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: DefaultLocalQueueClusterQueue},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(dt).
		WithObjects(dt, defaultCQ).
		Build()

	r := &KonfluxDefaultTenantReconciler{
		Client:      cl,
		APIReader:   cl,
		Scheme:      scheme,
		ObjectStore: testutil.GetTestObjectStore(t),
	}

	_, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())

	updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{Name: CRName}, updated)).To(gomega.Succeed())
	g.Expect(meta.FindStatusCondition(updated.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)).
		NotTo(gomega.BeNil())

	updated.Spec.LocalQueue = nil
	g.Expect(cl.Update(context.Background(), updated)).To(gomega.Succeed())

	_, err = r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())

	g.Expect(cl.Get(context.Background(), types.NamespacedName{Name: CRName}, updated)).To(gomega.Succeed())
	g.Expect(meta.FindStatusCondition(updated.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)).
		To(gomega.BeNil(), "opt-out must clear LocalQueueProvisioned via stale-condition cleanup")
}

func TestSyncLocalQueue_AppliesCustomNameAndClusterQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	r, tc, dt := newLocalQueueTestHarness(t, &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
		Enabled:      &enabled,
		Name:         "custom-queue",
		ClusterQueue: "custom-cq",
	})

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueProvisioned))
	g.Expect(cond.Status).To(gomega.Equal(metav1.ConditionTrue))

	lq := &tenantsync.LocalQueue{}
	g.Expect(r.Get(context.Background(), client.ObjectKey{
		Name:      "custom-queue",
		Namespace: DefaultTenantNamespace,
	}, lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("custom-cq"))
}

func TestSyncLocalQueue_RequeuesWhenLocalQueueAPIMissing(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	r, tc, dt := newLocalQueueTestHarness(t, &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
		Enabled: &enabled,
	}, withLocalQueueCreateError(&meta.NoKindMatchError{
		GroupKind: schema.GroupKind{Group: tenantsync.GroupVersion.Group, Kind: "LocalQueue"},
	}))

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueAPIMissing))
	g.Expect(cond.Status).To(gomega.Equal(metav1.ConditionFalse))
}

func TestSyncLocalQueue_ReturnsCreateError(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	r, tc, dt := newLocalQueueTestHarness(t, &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
		Enabled: &enabled,
	}, withLocalQueueCreateError(fmt.Errorf("simulated create failure")))

	result, _, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(result).To(gomega.Equal(ctrl.Result{}))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("create LocalQueue")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("simulated create failure")))
}

func TestSyncLocalQueue_CreateRequeuesWhenClusterQueueMissing(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	// No ClusterQueue seeded — create path must soft-fail, not ApplyOwned.
	r, tc, dt := newLocalQueueTestHarness(t, &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
		Enabled:      &enabled,
		ClusterQueue: "missing-target-cq",
	}, withoutSeededClusterQueue())

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueClusterQueueMissing))
	g.Expect(cond.Status).To(gomega.Equal(metav1.ConditionFalse))

	lq := &tenantsync.LocalQueue{}
	err = r.Get(context.Background(), client.ObjectKey{
		Name: DefaultLocalQueueName, Namespace: DefaultTenantNamespace,
	}, lq)
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue())
}

func TestSyncLocalQueue_GetNoMatchRequeues(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	r, tc, dt := newLocalQueueTestHarness(t, &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
		Enabled: &enabled,
	}, withLocalQueueGetError(&meta.NoKindMatchError{
		GroupKind: schema.GroupKind{Group: tenantsync.GroupVersion.Group, Kind: "LocalQueue"},
	}))

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueAPIMissing))
}

func TestSyncLocalQueue_GetError(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	r, tc, dt := newLocalQueueTestHarness(t, &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
		Enabled: &enabled,
	}, withLocalQueueGetError(fmt.Errorf("simulated get failure")))

	_, _, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get LocalQueue")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("simulated get failure")))
}

func TestReplaceOwnedLocalQueue_RefusesWhenNotControlled(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled, ClusterQueue: "new-cq"},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	newCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: "new-cq"},
	}

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing, newCQ).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner: dt, OwnerLabelKey: constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	_, _, err := r.replaceOwnedLocalQueue(context.Background(), tc, dt, existing, desiredLocalQueue(DefaultLocalQueueName, "new-cq"))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("refusing LocalQueue replace")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not controlled")))
}

func TestEnsureClusterQueueExists_GetError(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*tenantsync.ClusterQueue); ok {
				return fmt.Errorf("simulated cq get failure")
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()

	err := ensureClusterQueueExists(context.Background(), cl, "any-cq")
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get ClusterQueue")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("simulated cq get failure")))
}

func TestReplaceOwnedLocalQueue_UsesAPIReader(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled, ClusterQueue: "new-cq"},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})
	newCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: "new-cq"},
	}

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	deleted := false
	// Cached Client refuses ClusterQueue Gets (simulating missing list/watch
	// informer) and LocalQueue Gets after deletion (simulating a stale cache).
	cached := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				deleted = true
			}
			return c.Delete(ctx, obj, opts...)
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*tenantsync.ClusterQueue); ok {
				return fmt.Errorf("cached client must not Get ClusterQueue")
			}
			if deleted {
				if _, ok := obj.(*tenantsync.LocalQueue); ok {
					return fmt.Errorf("cached client must not poll LocalQueue deletion")
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	uncached := fake.NewClientBuilder().WithScheme(scheme).WithObjects(newCQ).Build()

	r := &KonfluxDefaultTenantReconciler{Client: cached, APIReader: uncached, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cached, tracking.OwnershipConfig{
		Owner: dt, OwnerLabelKey: constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	_, _, err := r.replaceOwnedLocalQueue(context.Background(), tc, dt, existing, desiredLocalQueue(DefaultLocalQueueName, "new-cq"))
	g.Expect(err).NotTo(gomega.HaveOccurred())

	deleted = false
	lq := &tenantsync.LocalQueue{}
	g.Expect(cached.Get(context.Background(), client.ObjectKey{
		Name: DefaultLocalQueueName, Namespace: DefaultTenantNamespace,
	}, lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("new-cq"))
}

func TestClusterQueueReader_FallsBackToClient(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl}
	g.Expect(r.clusterQueueReader()).To(gomega.Equal(cl))
	r.APIReader = fake.NewClientBuilder().WithScheme(scheme).Build()
	g.Expect(r.clusterQueueReader()).To(gomega.Equal(r.APIReader))
}

func TestWaitLocalQueueGone_GetError(t *testing.T) {
	g := gomega.NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				return fmt.Errorf("simulated wait get failure")
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()

	err := waitLocalQueueGone(context.Background(), cl, DefaultTenantNamespace, DefaultLocalQueueName, "lq-uid")
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("simulated wait get failure")))
}

func TestWaitLocalQueueGone_AcceptsDifferentUID(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := runtime.NewScheme()
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	replacement := desiredLocalQueue(DefaultLocalQueueName, "new-cq")
	replacement.UID = "replacement-uid"
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(replacement).Build()

	g.Expect(waitLocalQueueGone(ctx, cl, DefaultTenantNamespace, DefaultLocalQueueName, "old-uid")).To(gomega.Succeed())
}

func TestWaitLocalQueueGone_WaitsForSameUID(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	scheme := runtime.NewScheme()
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()

	err := waitLocalQueueGone(ctx, cl, DefaultTenantNamespace, DefaultLocalQueueName, existing.UID)
	g.Expect(errors.Is(err, context.DeadlineExceeded)).To(gomega.BeTrue())
}

func TestSyncLocalQueue_ReplacePropagatesNoMatch(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled, ClusterQueue: "new-cq"},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*tenantsync.ClusterQueue); ok {
				return &meta.NoKindMatchError{
					GroupKind: schema.GroupKind{Group: tenantsync.GroupVersion.Group, Kind: "ClusterQueue"},
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner: dt, OwnerLabelKey: constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueAPIMissing))
}

func TestReplaceOwnedLocalQueue_DeleteError(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled, ClusterQueue: "new-cq"},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})
	newCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: "new-cq"},
	}

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing, newCQ).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				return fmt.Errorf("simulated delete failure")
			}
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner: dt, OwnerLabelKey: constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	_, _, err := r.replaceOwnedLocalQueue(context.Background(), tc, dt, existing, desiredLocalQueue(DefaultLocalQueueName, "new-cq"))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("delete LocalQueue")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("simulated delete failure")))
}

func TestReplaceOwnedLocalQueue_WaitTimeoutSoftRequeues(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled, ClusterQueue: "new-cq"},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})
	newCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: "new-cq"},
	}

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	// Accept delete but leave the object (resource-in-use finalizer hold).
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing, newCQ).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				return nil
			}
			return c.Delete(ctx, obj, opts...)
		},
	}).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner: dt, OwnerLabelKey: constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	result, cond, err := r.replaceOwnedLocalQueue(ctx, tc, dt, existing, desiredLocalQueue(DefaultLocalQueueName, "new-cq"))
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}))
	g.Expect(cond.Type).To(gomega.Equal(constant.ConditionTypeLocalQueueProvisioned))
	g.Expect(cond.Status).To(gomega.Equal(metav1.ConditionFalse))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueReplacing))
}

func TestReplaceOwnedLocalQueue_WaitGoneError(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled, ClusterQueue: "new-cq"},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})
	newCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: "new-cq"},
	}

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	deleted := false
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing, newCQ).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				deleted = true
			}
			return c.Delete(ctx, obj, opts...)
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if deleted {
				if _, ok := obj.(*tenantsync.LocalQueue); ok {
					return fmt.Errorf("simulated wait-gone failure")
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner: dt, OwnerLabelKey: constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	_, _, err := r.replaceOwnedLocalQueue(context.Background(), tc, dt, existing, desiredLocalQueue(DefaultLocalQueueName, "new-cq"))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("wait for LocalQueue")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("simulated wait-gone failure")))
}

func TestReplaceOwnedLocalQueue_ApplyAfterReplaceError(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled, ClusterQueue: "new-cq"},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})
	newCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: "new-cq"},
	}

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing, newCQ).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				return fmt.Errorf("simulated recreate failure")
			}
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner: dt, OwnerLabelKey: constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	_, _, err := r.replaceOwnedLocalQueue(context.Background(), tc, dt, existing, desiredLocalQueue(DefaultLocalQueueName, "new-cq"))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("create LocalQueue")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("simulated recreate failure")))
}

func TestSyncLocalQueue_ReplacesOwnedWhenClusterQueueDiffers(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
				Enabled:      &enabled,
				ClusterQueue: "new-cq",
			},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})
	newCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: "new-cq"},
	}

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing, newCQ).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner:             dt,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueProvisioned))

	lq := &tenantsync.LocalQueue{}
	g.Expect(r.Get(context.Background(), client.ObjectKey{
		Name: DefaultLocalQueueName, Namespace: DefaultTenantNamespace,
	}, lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("new-cq"))
	g.Expect(lq.UID).NotTo(gomega.Equal(types.UID("lq-uid")))
}

func TestSyncLocalQueue_LeavesUnmanagedAlone(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled},
		},
	}
	unmanaged := desiredLocalQueue(DefaultLocalQueueName, "admin-cq")
	unmanaged.UID = "admin-lq"
	unmanaged.SetLabels(map[string]string{"managed-by": "admin"})

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, unmanaged).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner:             dt,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueConflict))
	g.Expect(cond.Status).To(gomega.Equal(metav1.ConditionFalse))

	lq := &tenantsync.LocalQueue{}
	g.Expect(r.Get(context.Background(), client.ObjectKey{
		Name: DefaultLocalQueueName, Namespace: DefaultTenantNamespace,
	}, lq)).To(gomega.Succeed())
	g.Expect(lq.UID).To(gomega.Equal(types.UID("admin-lq")))
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("admin-cq"))
	g.Expect(lq.GetOwnerReferences()).To(gomega.BeEmpty())
	g.Expect(lq.GetLabels()).NotTo(gomega.HaveKey(constant.KonfluxOwnerLabel))
}

func TestSyncLocalQueue_DoesNotAdoptConcurrentlyCreatedUnmanagedQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled},
		},
	}
	defaultCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: DefaultLocalQueueClusterQueue},
	}
	unmanaged := desiredLocalQueue(DefaultLocalQueueName, "admin-cq")
	unmanaged.UID = "admin-lq"
	unmanaged.SetLabels(map[string]string{"managed-by": "administrator"})

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	localQueueResource := schema.GroupResource{Group: tenantsync.GroupVersion.Group, Resource: "localqueues"}
	cached := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				return apierrors.NewNotFound(localQueueResource, key.Name)
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				return apierrors.NewAlreadyExists(localQueueResource, obj.GetName())
			}
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	uncached := fake.NewClientBuilder().WithScheme(scheme).WithObjects(defaultCQ, unmanaged).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cached, APIReader: uncached, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cached, tracking.OwnershipConfig{
		Owner:             dt,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueConflict))
	g.Expect(cond.Status).To(gomega.Equal(metav1.ConditionFalse))

	live := &tenantsync.LocalQueue{}
	g.Expect(uncached.Get(context.Background(), client.ObjectKey{
		Name:      DefaultLocalQueueName,
		Namespace: DefaultTenantNamespace,
	}, live)).To(gomega.Succeed())
	g.Expect(live.UID).To(gomega.Equal(types.UID("admin-lq")))
	g.Expect(live.Spec.ClusterQueue).To(gomega.Equal("admin-cq"))
	g.Expect(live.GetOwnerReferences()).To(gomega.BeEmpty())
	g.Expect(live.GetLabels()).NotTo(gomega.HaveKey(constant.KonfluxOwnerLabel))
}

func TestReplaceOwnedLocalQueue_DoesNotAdoptConcurrentlyCreatedUnmanagedQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
				Enabled:      &enabled,
				ClusterQueue: "new-cq",
			},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})
	newCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: "new-cq"},
	}
	unmanaged := desiredLocalQueue(DefaultLocalQueueName, "admin-cq")
	unmanaged.UID = "admin-lq"
	unmanaged.SetLabels(map[string]string{"managed-by": "administrator"})

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	localQueueResource := schema.GroupResource{Group: tenantsync.GroupVersion.Group, Resource: "localqueues"}
	cached := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*tenantsync.LocalQueue); ok {
				return apierrors.NewAlreadyExists(localQueueResource, obj.GetName())
			}
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	uncached := fake.NewClientBuilder().WithScheme(scheme).WithObjects(newCQ, unmanaged).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cached, APIReader: uncached, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cached, tracking.OwnershipConfig{
		Owner:             dt,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	result, cond, err := r.replaceOwnedLocalQueue(
		context.Background(), tc, dt, existing, desiredLocalQueue(DefaultLocalQueueName, "new-cq"))
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueConflict))
	g.Expect(cond.Status).To(gomega.Equal(metav1.ConditionFalse))

	live := &tenantsync.LocalQueue{}
	g.Expect(uncached.Get(context.Background(), client.ObjectKey{
		Name:      DefaultLocalQueueName,
		Namespace: DefaultTenantNamespace,
	}, live)).To(gomega.Succeed())
	g.Expect(live.UID).To(gomega.Equal(types.UID("admin-lq")))
	g.Expect(live.Spec.ClusterQueue).To(gomega.Equal("admin-cq"))
	g.Expect(live.GetOwnerReferences()).To(gomega.BeEmpty())
	g.Expect(live.GetLabels()).NotTo(gomega.HaveKey(constant.KonfluxOwnerLabel))
}

func TestSyncLocalQueue_RequeuesWhenClusterQueueMissingOnReplace(t *testing.T) {
	g := gomega.NewWithT(t)
	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid"},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
				Enabled:      &enabled,
				ClusterQueue: "missing-cq",
			},
		},
	}
	existing := desiredLocalQueue(DefaultLocalQueueName, "old-cq")
	existing.UID = "lq-uid"
	existing.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: konfluxv1alpha1.GroupVersion.String(),
		Kind:       "KonfluxDefaultTenant",
		Name:       CRName,
		UID:        dt.UID,
		Controller: boolPtr(true),
	}})

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(dt, existing).Build()
	r := &KonfluxDefaultTenantReconciler{Client: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner:             dt,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})

	result, cond, err := r.syncLocalQueue(context.Background(), tc, dt)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}))
	g.Expect(cond.Reason).To(gomega.Equal(condition.ReasonLocalQueueClusterQueueMissing))
	g.Expect(cond.Status).To(gomega.Equal(metav1.ConditionFalse))

	lq := &tenantsync.LocalQueue{}
	g.Expect(r.Get(context.Background(), client.ObjectKey{
		Name: DefaultLocalQueueName, Namespace: DefaultTenantNamespace,
	}, lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("old-cq"))
}

func boolPtr(v bool) *bool { return &v }

func TestReconcile_LocalQueueApplyError(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid", Generation: 1},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled},
		},
	}
	defaultCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: DefaultLocalQueueClusterQueue},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(dt).
		WithObjects(dt, defaultCQ).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*tenantsync.LocalQueue); ok {
					return fmt.Errorf("simulated create failure")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).
		Build()

	r := &KonfluxDefaultTenantReconciler{
		Client:      cl,
		APIReader:   cl,
		Scheme:      scheme,
		ObjectStore: testutil.GetTestObjectStore(t),
	}

	_, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("create LocalQueue"))
}

func TestEarlierRequeue(t *testing.T) {
	t.Parallel()
	g := gomega.NewWithT(t)

	g.Expect(earlierRequeue(ctrl.Result{}, ctrl.Result{})).To(gomega.Equal(ctrl.Result{}))
	g.Expect(earlierRequeue(ctrl.Result{RequeueAfter: 10 * time.Second}, ctrl.Result{})).
		To(gomega.Equal(ctrl.Result{RequeueAfter: 10 * time.Second}))
	g.Expect(earlierRequeue(ctrl.Result{}, ctrl.Result{RequeueAfter: 10 * time.Second})).
		To(gomega.Equal(ctrl.Result{RequeueAfter: 10 * time.Second}))
	g.Expect(earlierRequeue(
		ctrl.Result{RequeueAfter: 30 * time.Second},
		ctrl.Result{RequeueAfter: 10 * time.Second},
	)).To(gomega.Equal(ctrl.Result{RequeueAfter: 10 * time.Second}))
	g.Expect(earlierRequeue(
		ctrl.Result{RequeueAfter: 5 * time.Second},
		ctrl.Result{RequeueAfter: 10 * time.Second},
	)).To(gomega.Equal(ctrl.Result{RequeueAfter: 5 * time.Second}))
}

func TestReconcile_InternalRegistrySecretWaitStillSyncsLocalQueue(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(appsv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid", Generation: 1},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled},
		},
	}
	defaultCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: DefaultLocalQueueClusterQueue},
	}
	registry := &konfluxv1alpha1.KonfluxInternalRegistry{
		ObjectMeta: metav1.ObjectMeta{Name: "konflux-internal-registry"},
	}
	ownedTarget := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      RegistryCredentialsSecretName,
			Namespace: DefaultTenantNamespace,
			Labels:    map[string]string{constant.KonfluxOwnerLabel: CRName},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: konfluxv1alpha1.GroupVersion.String(),
				Kind:       "KonfluxDefaultTenant",
				Name:       CRName,
				UID:        "dt-uid",
				Controller: boolPtr(true),
			}},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte("keep-me")},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(dt).
		WithObjects(dt, defaultCQ, registry, ownedTarget).
		Build()

	r := &KonfluxDefaultTenantReconciler{
		Client:      cl,
		APIReader:   cl,
		Scheme:      scheme,
		ObjectStore: testutil.GetTestObjectStore(t),
	}

	result, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: 10 * time.Second}))

	lq := &tenantsync.LocalQueue{}
	g.Expect(cl.Get(context.Background(), client.ObjectKey{
		Name:      DefaultLocalQueueName,
		Namespace: DefaultTenantNamespace,
	}, lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal(DefaultLocalQueueClusterQueue))

	kept := &corev1.Secret{}
	g.Expect(cl.Get(context.Background(), client.ObjectKey{
		Name:      RegistryCredentialsSecretName,
		Namespace: DefaultTenantNamespace,
	}, kept)).To(gomega.Succeed(), "owned registry credentials must survive missing source")
	g.Expect(kept.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal([]byte("keep-me")))

	updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{Name: CRName}, updated)).To(gomega.Succeed())
	updated.Spec.LocalQueue = nil
	g.Expect(cl.Update(context.Background(), updated)).To(gomega.Succeed())

	result, err = r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: 10 * time.Second}))

	err = cl.Get(context.Background(), client.ObjectKey{
		Name:      DefaultLocalQueueName,
		Namespace: DefaultTenantNamespace,
	}, &tenantsync.LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "owned LocalQueue should be cleaned up while secret wait requeues")

	g.Expect(cl.Get(context.Background(), client.ObjectKey{
		Name:      RegistryCredentialsSecretName,
		Namespace: DefaultTenantNamespace,
	}, kept)).To(gomega.Succeed(), "owned registry credentials must still survive after LQ opt-out cleanup")
}

func TestReconcile_LocalQueueAPIMissingRequeues(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(appsv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid", Generation: 1},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{Enabled: &enabled},
		},
	}
	defaultCQ := &tenantsync.ClusterQueue{
		TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
		ObjectMeta: metav1.ObjectMeta{Name: DefaultLocalQueueClusterQueue},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(dt).
		WithObjects(dt, defaultCQ).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*tenantsync.LocalQueue); ok {
					return &meta.NoKindMatchError{
						GroupKind: schema.GroupKind{Group: tenantsync.GroupVersion.Group, Kind: "LocalQueue"},
					}
				}
				return c.Create(ctx, obj, opts...)
			},
		}).
		Build()

	r := &KonfluxDefaultTenantReconciler{
		Client:      cl,
		APIReader:   cl,
		Scheme:      scheme,
		ObjectStore: testutil.GetTestObjectStore(t),
	}

	result, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}))

	updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{Name: CRName}, updated)).To(gomega.Succeed())
	lqCond := meta.FindStatusCondition(updated.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)
	g.Expect(lqCond).NotTo(gomega.BeNil())
	g.Expect(lqCond.Reason).To(gomega.Equal(condition.ReasonLocalQueueAPIMissing))
	g.Expect(lqCond.Status).To(gomega.Equal(metav1.ConditionFalse))
	readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
	g.Expect(readyCond).NotTo(gomega.BeNil())
	g.Expect(readyCond.Status).To(gomega.Equal(metav1.ConditionFalse))
	g.Expect(readyCond.Reason).To(gomega.Equal(condition.ReasonLocalQueueAPIMissing))
}

func TestReconcile_LocalQueueClusterQueueMissingRequeues(t *testing.T) {
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(appsv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(corev1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	enabled := true
	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName, UID: "dt-uid", Generation: 1},
		Spec: konfluxv1alpha1.KonfluxDefaultTenantSpec{
			LocalQueue: &konfluxv1alpha1.DefaultTenantLocalQueueSpec{
				Enabled:      &enabled,
				ClusterQueue: "absent-cq",
			},
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(dt).
		WithObjects(dt).
		Build()

	r := &KonfluxDefaultTenantReconciler{
		Client:      cl,
		APIReader:   cl,
		Scheme:      scheme,
		ObjectStore: testutil.GetTestObjectStore(t),
	}

	result, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: CRName},
	})
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(result).To(gomega.Equal(ctrl.Result{RequeueAfter: localQueueAPIRetryInterval}))

	updated := &konfluxv1alpha1.KonfluxDefaultTenant{}
	g.Expect(cl.Get(context.Background(), types.NamespacedName{Name: CRName}, updated)).To(gomega.Succeed())
	lqCond := meta.FindStatusCondition(updated.Status.Conditions, constant.ConditionTypeLocalQueueProvisioned)
	g.Expect(lqCond).NotTo(gomega.BeNil())
	g.Expect(lqCond.Reason).To(gomega.Equal(condition.ReasonLocalQueueClusterQueueMissing))
	g.Expect(lqCond.Status).To(gomega.Equal(metav1.ConditionFalse))
	readyCond := meta.FindStatusCondition(updated.Status.Conditions, condition.TypeReady)
	g.Expect(readyCond).NotTo(gomega.BeNil())
	g.Expect(readyCond.Status).To(gomega.Equal(metav1.ConditionFalse))
	g.Expect(readyCond.Reason).To(gomega.Equal(condition.ReasonLocalQueueClusterQueueMissing))
}

func TestLocalQueueWatchObjectIfInstalled(t *testing.T) {
	t.Parallel()

	t.Run("nil mapper", func(t *testing.T) {
		t.Parallel()
		if lq, ok := localQueueWatchObjectIfInstalled(nil); ok || lq != nil {
			t.Fatalf("expected nil mapper to skip watch object, got ok=%v lq=%v", ok, lq)
		}
	})

	t.Run("CRD absent", func(t *testing.T) {
		t.Parallel()
		mapper := meta.NewDefaultRESTMapper(nil)
		if lq, ok := localQueueWatchObjectIfInstalled(mapper); ok || lq != nil {
			t.Fatalf("expected absent CRD to skip watch object, got ok=%v lq=%v", ok, lq)
		}
	})

	t.Run("CRD present", func(t *testing.T) {
		t.Parallel()
		mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{localQueueGVK.GroupVersion()})
		mapper.Add(localQueueGVK, meta.RESTScopeNamespace)
		lq, ok := localQueueWatchObjectIfInstalled(mapper)
		if !ok || lq == nil {
			t.Fatal("expected watch object when LocalQueue CRD is mapped")
		}
		if lq.GroupVersionKind() != localQueueGVK {
			t.Fatalf("unexpected GVK: %#v", lq.GroupVersionKind())
		}
	})

	t.Run("non-NoMatch mapping error", func(t *testing.T) {
		t.Parallel()
		lq, ok := localQueueWatchObjectIfInstalled(errRESTMapper{err: errors.New("discovery unavailable")})
		if ok || lq != nil {
			t.Fatalf("expected non-NoMatch mapping error to skip watch object, got ok=%v lq=%v", ok, lq)
		}
	})
}

type errRESTMapper struct {
	err error
}

func (m errRESTMapper) KindFor(_ schema.GroupVersionResource) (schema.GroupVersionKind, error) {
	return schema.GroupVersionKind{}, m.err
}
func (m errRESTMapper) KindsFor(_ schema.GroupVersionResource) ([]schema.GroupVersionKind, error) {
	return nil, m.err
}
func (m errRESTMapper) ResourceFor(_ schema.GroupVersionResource) (schema.GroupVersionResource, error) {
	return schema.GroupVersionResource{}, m.err
}
func (m errRESTMapper) ResourcesFor(_ schema.GroupVersionResource) ([]schema.GroupVersionResource, error) {
	return nil, m.err
}
func (m errRESTMapper) RESTMapping(_ schema.GroupKind, _ ...string) (*meta.RESTMapping, error) {
	return nil, m.err
}
func (m errRESTMapper) RESTMappings(_ schema.GroupKind, _ ...string) ([]*meta.RESTMapping, error) {
	return nil, m.err
}
func (m errRESTMapper) ResourceSingularizer(_ string) (string, error) {
	return "", m.err
}

type localQueueHarnessConfig struct {
	seedClusterQueue bool
	builderOpts      []func(*fake.ClientBuilder)
}

type localQueueHarnessOption func(*localQueueHarnessConfig)

func withoutSeededClusterQueue() localQueueHarnessOption {
	return func(c *localQueueHarnessConfig) { c.seedClusterQueue = false }
}

func withLocalQueueCreateError(createErr error) localQueueHarnessOption {
	return func(c *localQueueHarnessConfig) {
		c.builderOpts = append(c.builderOpts, func(b *fake.ClientBuilder) {
			b.WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if _, ok := obj.(*tenantsync.LocalQueue); ok {
						return createErr
					}
					return cl.Create(ctx, obj, opts...)
				},
			})
		})
	}
}

func withLocalQueueGetError(getErr error) localQueueHarnessOption {
	return func(c *localQueueHarnessConfig) {
		c.builderOpts = append(c.builderOpts, func(b *fake.ClientBuilder) {
			b.WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*tenantsync.LocalQueue); ok {
						return getErr
					}
					return cl.Get(ctx, key, obj, opts...)
				},
			})
		})
	}
}

func newLocalQueueTestHarness(
	t *testing.T,
	lqSpec *konfluxv1alpha1.DefaultTenantLocalQueueSpec,
	opts ...localQueueHarnessOption,
) (*KonfluxDefaultTenantReconciler, *tracking.Client, *konfluxv1alpha1.KonfluxDefaultTenant) {
	t.Helper()
	g := gomega.NewWithT(t)

	scheme := runtime.NewScheme()
	g.Expect(konfluxv1alpha1.AddToScheme(scheme)).To(gomega.Succeed())
	g.Expect(tenantsync.AddToScheme(scheme)).To(gomega.Succeed())

	dt := &konfluxv1alpha1.KonfluxDefaultTenant{
		ObjectMeta: metav1.ObjectMeta{Name: CRName},
		Spec:       konfluxv1alpha1.KonfluxDefaultTenantSpec{LocalQueue: lqSpec},
	}

	cfg := &localQueueHarnessConfig{seedClusterQueue: lqSpec.IsEnabled()}
	for _, opt := range opts {
		opt(cfg)
	}

	objs := []client.Object{dt}
	if cfg.seedClusterQueue {
		cqName := DefaultLocalQueueClusterQueue
		if lqSpec != nil && lqSpec.ClusterQueue != "" {
			cqName = lqSpec.ClusterQueue
		}
		objs = append(objs, &tenantsync.ClusterQueue{
			TypeMeta:   metav1.TypeMeta{APIVersion: tenantsync.GroupVersion.String(), Kind: "ClusterQueue"},
			ObjectMeta: metav1.ObjectMeta{Name: cqName},
		})
	}

	builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...)
	for _, opt := range cfg.builderOpts {
		opt(builder)
	}
	cl := builder.Build()

	r := &KonfluxDefaultTenantReconciler{Client: cl, APIReader: cl, Scheme: scheme}
	tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
		Owner:             dt,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.DefaultTenant),
		FieldManager:      FieldManager,
	})
	return r, tc, dt
}
