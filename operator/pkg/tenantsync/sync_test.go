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
	"time"

	"github.com/go-logr/logr"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// shortNamespaceDeleteWait speeds up waitSpokeNamespaceGone in tests.
func shortNamespaceDeleteWait(t *testing.T) {
	t.Helper()
	prevTimeout, prevInterval := namespaceDeleteWaitTimeout, namespaceDeletePollInterval
	namespaceDeleteWaitTimeout = 200 * time.Millisecond
	namespaceDeletePollInterval = 20 * time.Millisecond
	t.Cleanup(func() {
		namespaceDeleteWaitTimeout = prevTimeout
		namespaceDeletePollInterval = prevInterval
	})
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1: %v", err)
	}
	if err := rbacv1.AddToScheme(scheme); err != nil {
		t.Fatalf("add rbacv1: %v", err)
	}
	if err := AddToScheme(scheme); err != nil {
		t.Fatalf("add tenantsync: %v", err)
	}
	return scheme
}

// multiKueueSpokeWorkloadDeps are ClusterRole + worker SA required before
// tenant-sync creates a MultiKueue RoleBinding (see requireSpokeMultiKueueWorkloadDeps).
func multiKueueSpokeWorkloadDeps() []client.Object {
	return []client.Object{
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: MultiKueueWorkloadClusterRoleName}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
			Name: MultiKueueServiceAccountName, Namespace: MultiKueueServiceAccountNamespace,
		}},
	}
}

// spokeObjects prepends MultiKueue workload deps for fake spoke clients that
// bypass newClient (interceptor builders).
func spokeObjects(objs ...client.Object) []client.Object {
	return append(multiKueueSpokeWorkloadDeps(), objs...)
}

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	// Include MultiKueue workload deps so spoke Sync create/replace paths work;
	// harmless on hub-only clients. Tests that assert missing deps build a bare fake client.
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(spokeObjects(objs...)...).Build()
}

func kubeSystem(uid string) *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: KubeSystemNamespace,
			UID:  types.UID(uid),
		},
	}
}

func tenantNS(name, uid string) *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			UID:  types.UID(uid),
			Labels: map[string]string{
				"konflux-ci.dev/type": "tenant",
			},
		},
	}
}

func stopPolicy(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

func hubLQ(ns, name, uid, cq, stop string) *LocalQueue {
	return &LocalQueue{
		TypeMeta: metav1.TypeMeta{
			APIVersion: GroupVersion.String(),
			Kind:       "LocalQueue",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			UID:       types.UID(uid),
		},
		Spec: LocalQueueSpec{
			ClusterQueue: cq,
			StopPolicy:   stopPolicy(stop),
		},
	}
}

func TestResolveHubID(t *testing.T) {
	g := gomega.NewWithT(t)
	hub := newClient(t, kubeSystem("hub-uid-1"))
	id, err := ResolveHubID(context.Background(), hub)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(id).To(gomega.Equal("hub-uid-1"))
}

func TestSyncCreatesNamespaceAndLocalQueueOnSpokes(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hubTenant := tenantNS("tenant-a", "ns-a")
	hubTenant.Labels["hub-only.example.com/policy"] = "do-not-copy"
	hub := newClient(t,
		kubeSystem("hub-1"),
		hubTenant,
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cluster-pipeline-queue", "None"),
	)
	spoke1 := newClient(t)
	spoke2 := newClient(t)

	s := &Syncer{
		Hub: hub,
		Spokes: []Spoke{
			{Name: "spoke-1", Client: spoke1},
			{Name: "spoke-2", Client: spoke2},
		},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	for _, c := range []client.Client{spoke1, spoke2} {
		var ns corev1.Namespace
		g.Expect(c.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
		g.Expect(ns.Annotations[AnnotationManagedBy]).To(gomega.Equal(ManagedByValue))
		g.Expect(ns.Annotations[AnnotationSourceHub]).To(gomega.Equal("hub-1"))
		g.Expect(ns.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a"))
		// Default TenantSelector keys only — hub-only labels stay on the hub.
		g.Expect(ns.Labels).To(gomega.Equal(map[string]string{
			"konflux-ci.dev/type": "tenant",
		}))

		var lq LocalQueue
		g.Expect(c.Get(ctx, types.NamespacedName{Name: "pipelines-queue", Namespace: "tenant-a"}, &lq)).To(gomega.Succeed())
		g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal(DefaultSpokeClusterQueue))
		g.Expect(lq.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("None")))
		g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))

		var rb rbacv1.RoleBinding
		g.Expect(c.Get(ctx, types.NamespacedName{
			Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
		}, &rb)).To(gomega.Succeed())
		g.Expect(rb.Annotations[AnnotationManagedBy]).To(gomega.Equal(ManagedByValue))
		g.Expect(rb.Annotations[AnnotationSourceHub]).To(gomega.Equal("hub-1"))
		g.Expect(rb.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a"))
		g.Expect(rb.RoleRef).To(gomega.Equal(rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     MultiKueueWorkloadClusterRoleName,
		}))
		g.Expect(rb.Subjects).To(gomega.Equal([]rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      MultiKueueServiceAccountName,
			Namespace: MultiKueueServiceAccountNamespace,
		}}))
	}
}

func TestSyncCopiesLabelsFromCustomTenantSelector(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hubNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "workspace-a",
			UID:  "ws-a",
			Labels: map[string]string{
				"konflux-ci.dev/workspace":  "team-a",
				"hub-only.example.com/skip": "yes",
			},
		},
	}
	hub := newClient(t, kubeSystem("hub-1"), hubNS)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{
			HubID:          "hub-1",
			TenantSelector: "konflux-ci.dev/workspace=team-a",
			Logger:         logr.Discard(),
		},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "workspace-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Labels).To(gomega.Equal(map[string]string{
		"konflux-ci.dev/workspace": "team-a",
	}))
}

func TestSyncIgnoresUnlabeledNamespaces(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	other := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "multikueue-smoke", UID: "smoke"}}
	hub := newClient(t, kubeSystem("hub-1"), other)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var ns corev1.Namespace
	err := spoke.Get(ctx, types.NamespacedName{Name: "multikueue-smoke"}, &ns)
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue())
}

func TestSyncPreservesUnmanagedSpokeNamespaceAndLocalQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-b", "ns-b"),
		hubLQ("tenant-b", "pipelines-queue", "lq-b", "cluster-pipeline-queue", ""),
	)
	unmanagedNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tenant-b", UID: "pre"}}
	unmanagedLQ := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{Name: "pipelines-queue", Namespace: "tenant-b", UID: "pre-lq"},
		Spec:       LocalQueueSpec{ClusterQueue: "cluster-pipeline-queue"},
	}
	spoke := newClient(t, unmanagedNS, unmanagedLQ)

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-b"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceHub]).To(gomega.BeEmpty())

	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-b",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Annotations[AnnotationSourceHub]).To(gomega.BeEmpty())
	g.Expect(lq.UID).To(gomega.Equal(types.UID("pre-lq")))
}

func TestSyncReconcilesStopPolicy(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "extra-queue", "lq-e", "ignored-hub-cq", "None"),
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	// Change hub stopPolicy and re-sync.
	var hubLQObj LocalQueue
	g.Expect(hub.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &hubLQObj)).To(gomega.Succeed())
	hubLQObj.Spec.StopPolicy = stopPolicy("Hold")
	g.Expect(hub.Update(ctx, &hubLQObj)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var spokeLQ LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &spokeLQ)).To(gomega.Succeed())
	g.Expect(spokeLQ.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("Hold")))
	g.Expect(spokeLQ.Spec.ClusterQueue).To(gomega.Equal(DefaultSpokeClusterQueue))
}

func TestSyncClearsStopPolicyWhenHubUnsets(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "extra-queue", "lq-e", "ignored-hub-cq", "Hold"),
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var spokeLQ LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &spokeLQ)).To(gomega.Succeed())
	g.Expect(spokeLQ.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("Hold")))

	var hubLQObj LocalQueue
	g.Expect(hub.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &hubLQObj)).To(gomega.Succeed())
	hubLQObj.Spec.StopPolicy = nil
	g.Expect(hub.Update(ctx, &hubLQObj)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &spokeLQ)).To(gomega.Succeed())
	g.Expect(spokeLQ.Spec.StopPolicy).To(gomega.BeNil(),
		"hub unset stopPolicy must clear the spoke field via merge patch")
}

func TestSyncReconcilesManagedLocalQueueViaMergePatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "extra-queue", "lq-e", "ignored-hub-cq", "None"),
	)

	scheme := testScheme(t)
	var lqUpdates, lqPatches int
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(
				ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok {
					lqUpdates++
				}
				return c.Update(ctx, obj, opts...)
			},
			Patch: func(
				ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok {
					lqPatches++
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).Build()

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(lqUpdates).To(gomega.Equal(0), "create path must not Update LocalQueues")

	var hubLQObj LocalQueue
	g.Expect(hub.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &hubLQObj)).To(gomega.Succeed())
	hubLQObj.Spec.StopPolicy = stopPolicy("Hold")
	g.Expect(hub.Update(ctx, &hubLQObj)).To(gomega.Succeed())

	lqPatches = 0
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(lqUpdates).To(gomega.Equal(0), "reconcile must Patch owned fields, not Update")
	g.Expect(lqPatches).To(gomega.BeNumerically(">=", 1))

	var spokeLQ LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &spokeLQ)).To(gomega.Succeed())
	g.Expect(spokeLQ.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("Hold")))
}

func TestLocalQueueOwnedFieldsMergePatchOmitsUnmodeledSpec(t *testing.T) {
	g := gomega.NewWithT(t)

	original := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "extra-queue",
			Namespace:       "tenant-a",
			ResourceVersion: "7",
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "lq-e",
			},
		},
		Spec: LocalQueueSpec{ClusterQueue: "old-cq", StopPolicy: stopPolicy("None")},
	}
	modified := original.DeepCopy()
	modified.Spec.ClusterQueue = DefaultSpokeClusterQueue
	modified.Spec.StopPolicy = stopPolicy("Hold")

	data, err := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{}).Data(modified)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(string(data)).NotTo(gomega.ContainSubstring("fairSharing"),
		"merge patch must not clear unmodeled Spec fields")
	g.Expect(string(data)).To(gomega.ContainSubstring("clusterQueue"))
	g.Expect(string(data)).To(gomega.ContainSubstring("stopPolicy"))
	g.Expect(string(data)).To(gomega.ContainSubstring("resourceVersion"),
		"optimistic lock must precondition on resourceVersion")

	// Nil StopPolicy must appear as JSON null so the spoke field can clear.
	cleared := original.DeepCopy()
	cleared.Spec.StopPolicy = nil
	clearData, err := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{}).Data(cleared)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(string(clearData)).To(gomega.ContainSubstring(`"stopPolicy":null`))
}

func TestSyncReplacesLocalQueueWhenClusterQueueDiffers(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "Hold"),
	)
	scheme := testScheme(t)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	oldUID := types.UID("spoke-lq-old")
	managedLQ := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pipelines-queue",
			Namespace: "tenant-a",
			UID:       oldUID,
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "lq-a",
			},
		},
		// Immutable field differs from Config SpokeClusterQueue default.
		Spec: LocalQueueSpec{ClusterQueue: "old-cluster-queue", StopPolicy: stopPolicy("None")},
	}
	var deletedUIDs []types.UID
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedNS, managedLQ, defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if lq, ok := obj.(*LocalQueue); ok {
					deletedUIDs = append(deletedUIDs, lq.UID)
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()

	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	g.Expect(deletedUIDs).To(gomega.ContainElement(oldUID))
	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal(DefaultSpokeClusterQueue))
	g.Expect(lq.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("Hold")))
	g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))
}

func TestSyncRefusesLocalQueueReplaceWhenClusterQueueMissing(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "Hold"),
	)
	// No ClusterQueue on the spoke — replace must refuse and keep the old LQ.
	spoke := newClient(t, managedSpokeTenantNS(), managedLocalQueueWrongCQ())
	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("ClusterQueue")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("refusing LocalQueue replace"))

	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("old-cluster-queue"))
	g.Expect(lq.UID).To(gomega.Equal(types.UID("spoke-lq-old")))
}

func TestSyncLocalQueuePatchConflictSurfaces(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	managedLQ := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "pipelines-queue",
			Namespace:       "tenant-a",
			UID:             "spoke-lq-1",
			ResourceVersion: "1",
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "lq-a",
			},
		},
		// Matching CQ so reconcile takes the mutable patch path (not replace).
		Spec: LocalQueueSpec{ClusterQueue: DefaultSpokeClusterQueue, StopPolicy: stopPolicy("Hold")},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedNS, managedLQ)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok {
					data, err := patch.Data(obj)
					if err != nil {
						return err
					}
					g.Expect(string(data)).To(gomega.ContainSubstring("resourceVersion"),
						"LocalQueue reconcile patch must use optimistic lock")
					return apierrors.NewConflict(
						schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
						obj.GetName(),
						fmt.Errorf("simulated resourceVersion conflict"),
					)
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("patch LocalQueue")))
}

func TestSyncDeletesOrphanLocalQueue(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
		hubLQ("tenant-a", "extra-queue", "lq-e", "cq", "None"),
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var extra LocalQueue
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: "extra-queue", Namespace: "tenant-a"}, &extra)).To(gomega.Succeed())
	g.Expect(hub.Delete(ctx, &extra)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue())

	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &LocalQueue{})).To(gomega.Succeed())
}

func TestSyncKeepsSpokeNamespaceWhenTenantLabelRemoved(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var hubNS corev1.Namespace
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &hubNS)).To(gomega.Succeed())
	hubNS.Labels = nil
	g.Expect(hub.Update(ctx, &hubNS)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &corev1.Namespace{})).To(gomega.Succeed())
}

func TestSyncGCsLocalQueuesAfterTenantLabelRemoved(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
		hubLQ("tenant-a", "keep-on-hub", "lq-keep", "cq", "None"),
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	unmanaged := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "unmanaged-queue", Namespace: "tenant-a", UID: "um-1",
		},
		Spec: LocalQueueSpec{ClusterQueue: "other"},
	}
	g.Expect(spoke.Create(ctx, unmanaged)).To(gomega.Succeed())

	// Deselect hub NS (label removal); hub objects still exist.
	var hubNS corev1.Namespace
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &hubNS)).To(gomega.Succeed())
	hubNS.Labels = nil
	g.Expect(hub.Update(ctx, &hubNS)).To(gomega.Succeed())

	// Delete one hub LQ while deselected; the other remains.
	var gone LocalQueue
	g.Expect(hub.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &gone)).To(gomega.Succeed())
	g.Expect(hub.Delete(ctx, &gone)).To(gomega.Succeed())

	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	// Spoke NS kept; deleted hub LQ GC'd; remaining hub LQ and unmanaged stay.
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &corev1.Namespace{})).To(gomega.Succeed())
	err := spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"managed spoke LQ must GC via direct hub lookup after label removal")
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "keep-on-hub", Namespace: "tenant-a",
	}, &LocalQueue{})).To(gomega.Succeed(),
		"spoke LQ must remain while hub LQ still exists")
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "unmanaged-queue", Namespace: "tenant-a",
	}, &LocalQueue{})).To(gomega.Succeed())
}

func TestSyncDeletesSpokeNamespaceWhenHubNamespaceGone(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var hubNS corev1.Namespace
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &hubNS)).To(gomega.Succeed())
	g.Expect(hub.Delete(ctx, &hubNS)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &corev1.Namespace{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue())
}

func TestSyncPreservesPreexistingUnmanagedNamespace(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t, kubeSystem("hub-1"))
	pre := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "preexisting-unmanaged", UID: "pre"}}
	spoke := newClient(t, pre)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "preexisting-unmanaged"}, &corev1.Namespace{})).To(gomega.Succeed())
}

func TestSyncIdempotent(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("default-tenant", "ns-d"),
		hubLQ("default-tenant", "pipelines-queue", "lq-d", "cq", "None"),
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var list LocalQueueList
	g.Expect(spoke.List(ctx, &list, client.InNamespace("default-tenant"))).To(gomega.Succeed())
	g.Expect(list.Items).To(gomega.HaveLen(1))
}

func TestSyncReplacesNamespaceWhenHubUIDChanges(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a-new"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "Hold"),
	)
	// Spoke copy still points at a previous hub namespace UID.
	stale := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-obj-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a-old",
			},
		},
	}
	spoke := newClient(t, stale)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a-new"))
	g.Expect(ns.Labels).To(gomega.Equal(map[string]string{
		"konflux-ci.dev/type": "tenant",
	}))

	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal(DefaultSpokeClusterQueue))
}

func TestSyncDoesNotGCLocalQueuesWhenSpokeNamespaceSourceUIDIncomplete(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	// Hub tenant selected; spoke has this hub's markers but empty source UID
	// (incomplete) — leave-alone, and do not GC LocalQueues inside.
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a-new"),
	)
	incompleteNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-obj-1",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "hub-1",
				// AnnotationSourceNamespaceUID intentionally omitted.
			},
		},
	}
	staleLQ := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "pipelines-queue", Namespace: "tenant-a", UID: "lq-old",
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "lq-old-hub",
			},
		},
		Spec: LocalQueueSpec{ClusterQueue: "keep-me"},
	}
	spoke := newClient(t, incompleteNS, staleLQ)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &LocalQueue{})).To(gomega.Succeed(),
		"must not GC LocalQueues inside a leave-alone spoke Namespace (incomplete source UID)")
}

func TestSyncDoesNotCreateLocalQueueInUnmanagedNamespace(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-b", "ns-b"),
		hubLQ("tenant-b", "pipelines-queue", "lq-b", "cq", "None"),
	)
	// Pre-existing namespace with no ownership annotations and no LocalQueue.
	unmanagedNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tenant-b", UID: "pre"}}
	spoke := newClient(t, unmanagedNS)

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-b"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceHub]).To(gomega.BeEmpty())

	err := spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-b",
	}, &LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"must not create LocalQueue in an unmanaged spoke namespace")
}

func TestSyncDoesNotCreateLocalQueueInOtherHubNamespace(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	other := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "other-hub",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	spoke := newClient(t, other)

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"must not create LocalQueue in a namespace owned by another hub")
}

func TestSyncSkipsNamespaceDeleteWhenHubLookupErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	managed := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-obj-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	spoke := newClient(t, managed)

	scheme := testScheme(t)
	hub := fake.NewClientBuilder().WithScheme(scheme).WithObjects(kubeSystem("hub-1")).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				if key.Name == "tenant-a" {
					return fmt.Errorf("simulated hub API outage")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &corev1.Namespace{})).To(gomega.Succeed())
}

func TestSyncSkipsLocalQueueDeleteWhenHubLookupErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	hubNS := tenantNS("tenant-a", "ns-a")
	managedLQ := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "extra-queue",
			Namespace: "tenant-a",
			UID:       "spoke-lq-1",
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "lq-extra",
			},
		},
		Spec: LocalQueueSpec{ClusterQueue: DefaultSpokeClusterQueue},
	}
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-ns-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	spoke := newClient(t, managedNS, managedLQ)

	scheme := testScheme(t)
	hub := fake.NewClientBuilder().WithScheme(scheme).WithObjects(kubeSystem("hub-1"), hubNS).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok && key.Name == "extra-queue" {
					return fmt.Errorf("simulated hub API outage")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &LocalQueue{})).To(gomega.Succeed())
}

func TestSyncRequiresHubClient(t *testing.T) {
	g := gomega.NewWithT(t)
	err := (&Syncer{}).Sync(context.Background())
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("hub client is required")))
}

func TestSyncResolvesHubIDFromKubeSystem(t *testing.T) {
	g := gomega.NewWithT(t)
	hub := newClient(t, kubeSystem("resolved-hub"), tenantNS("tenant-a", "ns-a"))
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(context.Background())).To(gomega.Succeed())
	var ns corev1.Namespace
	g.Expect(spoke.Get(context.Background(), types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceHub]).To(gomega.Equal("resolved-hub"))
}

func TestResolveHubIDErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	_, err := ResolveHubID(context.Background(), newClient(t))
	g.Expect(err).To(gomega.HaveOccurred())

	emptyUID := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: KubeSystemNamespace}}
	_, err = ResolveHubID(context.Background(), newClient(t, emptyUID))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("empty UID")))
}

func TestSyncInvalidTenantSelector(t *testing.T) {
	g := gomega.NewWithT(t)
	s := &Syncer{
		Hub:    newClient(t, kubeSystem("hub-1")),
		Config: Config{HubID: "hub-1", TenantSelector: "!!!", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(context.Background())).To(gomega.HaveOccurred())
}

func TestSyncKeepsNamespaceOwnedByOtherHub(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a"))
	other := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-1",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "other-hub",
			},
		},
	}
	spoke := newClient(t, other)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceHub]).To(gomega.Equal("other-hub"))
}

func TestSyncKeepsLocalQueueOwnedByOtherHub(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	otherLQ := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "pipelines-queue", Namespace: "tenant-a", UID: "other-lq",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "other-hub",
			},
		},
		Spec: LocalQueueSpec{ClusterQueue: "keep-me"},
	}
	spoke := newClient(t, managedNS, otherLQ)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("keep-me"))
}

func TestSyncSkipsNamespaceDeleteMissingSourceUID(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	managed := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "gone-tenant",
			UID:  "spoke-1",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "hub-1",
			},
		},
	}
	spoke := newClient(t, managed)
	s := &Syncer{
		Hub:    newClient(t, kubeSystem("hub-1")),
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "gone-tenant"}, &corev1.Namespace{})).To(gomega.Succeed())
}

func TestSyncSkipsLocalQueueDeleteMissingSourceUID(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hubNS := tenantNS("tenant-a", "ns-a")
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	orphanLQ := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "orphan-queue", Namespace: "tenant-a", UID: "lq-1",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "hub-1",
			},
		},
	}
	spoke := newClient(t, managedNS, orphanLQ)
	s := &Syncer{
		Hub:    newClient(t, kubeSystem("hub-1"), hubNS),
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "orphan-queue", Namespace: "tenant-a",
	}, &LocalQueue{})).To(gomega.Succeed())
}

func TestSyncDoesNotMutateLocalQueueWithoutManagedBy(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "Hold"),
	)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	// Forged: source-hub only — must not adopt / patch.
	forged := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "pipelines-queue", Namespace: "tenant-a", UID: "forged",
			Annotations: map[string]string{
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "lq-a",
			},
		},
		Spec: LocalQueueSpec{ClusterQueue: "keep-me", StopPolicy: stopPolicy("None")},
	}
	spoke := newClient(t, managedNS, forged)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("keep-me"))
	g.Expect(lq.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("None")))
	g.Expect(lq.Annotations[AnnotationManagedBy]).To(gomega.BeEmpty())
}

func TestSyncReplacesLocalQueueWhenHubUIDChanges(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "Hold"),
	)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	// Stale spoke copy from a previous hub LocalQueue UID (same name, recreated on hub).
	stale := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "pipelines-queue", Namespace: "tenant-a", UID: "spoke-lq-old",
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "other-uid",
			},
		},
		Spec: LocalQueueSpec{ClusterQueue: "keep-me", StopPolicy: stopPolicy("None")},
	}
	spoke := newClient(t, managedNS, stale, defaultSpokeClusterQueue())
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal(DefaultSpokeClusterQueue))
	g.Expect(lq.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("Hold")))
}

func TestSyncDoesNotGCLocalQueueWithoutManagedBy(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hubNS := tenantNS("tenant-a", "ns-a")
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	// Orphan from hub's POV (no hub LQ) but missing managed-by — must not delete.
	forgedOrphan := &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "extra-queue", Namespace: "tenant-a", UID: "lq-1",
			Annotations: map[string]string{
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "gone-uid",
			},
		},
	}
	spoke := newClient(t, managedNS, forgedOrphan)
	s := &Syncer{
		Hub:    newClient(t, kubeSystem("hub-1"), hubNS),
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "extra-queue", Namespace: "tenant-a",
	}, &LocalQueue{})).To(gomega.Succeed())
}

func TestSyncToleratesNamespaceAlreadyExists(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a"))
	scheme := testScheme(t)

	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(
				ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption,
			) error {
				if _, ok := obj.(*corev1.Namespace); ok {
					if err := c.Create(ctx, obj, opts...); err != nil {
						return err
					}
					return apierrors.NewAlreadyExists(
						corev1.Resource("namespaces"), obj.GetName())
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceHub]).To(gomega.Equal("hub-1"))
}

func TestSyncToleratesLocalQueueAlreadyExists(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}

	spoke := fake.NewClientBuilder().WithScheme(scheme).WithObjects(spokeObjects(managedNS)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(
				ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok {
					if err := c.Create(ctx, obj, opts...); err != nil {
						return err
					}
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
						obj.GetName())
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))
}

func TestSyncLocalQueueAlreadyExistsGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	var lqGets int
	spoke := fake.NewClientBuilder().WithScheme(scheme).WithObjects(spokeObjects(managedNS)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*LocalQueue); ok {
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
						obj.GetName())
				}
				return c.Create(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok {
					lqGets++
					// First Get is NotFound (missing); second is after AlreadyExists.
					if lqGets >= 2 {
						return fmt.Errorf("get denied after AlreadyExists")
					}
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after AlreadyExists")))
}

func TestSyncContinuesOtherSpokesWhenOneFails(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	badSpoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				return fmt.Errorf("spoke-bad API down")
			},
			List: func(
				ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption,
			) error {
				return fmt.Errorf("spoke-bad API down")
			},
		}).Build()
	goodSpoke := newClient(t)

	s := &Syncer{
		Hub: hub,
		Spokes: []Spoke{
			{Name: "spoke-bad", Client: badSpoke},
			{Name: "spoke-good", Client: goodSpoke},
		},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.HaveOccurred())
	g.Expect(err.Error()).To(gomega.ContainSubstring("spoke-bad"))

	// Healthy spoke still converged despite the other failure.
	var ns corev1.Namespace
	g.Expect(goodSpoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceHub]).To(gomega.Equal("hub-1"))
	var lq LocalQueue
	g.Expect(goodSpoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
}

func TestOwnershipHelpers(t *testing.T) {
	g := gomega.NewWithT(t)
	hubID := "hub-1"
	full := map[string]string{
		AnnotationManagedBy:           ManagedByValue,
		AnnotationSourceHub:           hubID,
		AnnotationSourceLocalQueueUID: "lq-a",
		AnnotationSourceNamespaceUID:  "ns-a",
	}
	g.Expect(ownedByThisHub(full, hubID)).To(gomega.BeTrue())
	g.Expect(localQueueOwnedForUpdate(full, hubID, "lq-a")).To(gomega.BeTrue())
	g.Expect(localQueueOwnedForUpdate(full, hubID, "other")).To(gomega.BeFalse())
	g.Expect(localQueueOwnedForGC(full, hubID)).To(gomega.BeTrue())
	g.Expect(namespaceOwnedForGC(full, hubID)).To(gomega.BeTrue())

	noManaged := map[string]string{
		AnnotationSourceHub:           hubID,
		AnnotationSourceLocalQueueUID: "lq-a",
	}
	g.Expect(ownedByThisHub(noManaged, hubID)).To(gomega.BeFalse())
	g.Expect(localQueueOwnedForUpdate(noManaged, hubID, "lq-a")).To(gomega.BeFalse())
	g.Expect(localQueueOwnedForGC(noManaged, hubID)).To(gomega.BeFalse())
}

func TestLocalQueueDeepCopyNilAndSchemeResource(t *testing.T) {
	g := gomega.NewWithT(t)
	var lq *LocalQueue
	g.Expect(lq.DeepCopy()).To(gomega.BeNil())
	var list *LocalQueueList
	g.Expect(list.DeepCopy()).To(gomega.BeNil())
	g.Expect(Resource("localqueues").Resource).To(gomega.Equal("localqueues"))
	g.Expect((&LocalQueue{}).DeepCopyObject()).NotTo(gomega.BeNil())
	g.Expect((&LocalQueueList{}).DeepCopyObject()).NotTo(gomega.BeNil())
}

func TestSyncPropagatesHubListAndSpokeErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)

	hubListFail := fake.NewClientBuilder().WithScheme(scheme).WithObjects(kubeSystem("hub-1")).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*corev1.NamespaceList); ok {
					return fmt.Errorf("list tenants failed")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
	err := (&Syncer{Hub: hubListFail, Config: Config{HubID: "hub-1", Logger: logr.Discard()}}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(ErrListHubTenants))

	hubLQFail := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a")).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*LocalQueueList); ok {
					return fmt.Errorf("list lq failed")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
	err = (&Syncer{
		Hub: hubLQFail, Spokes: []Spoke{{Name: "s1", Client: newClient(t)}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("list LocalQueues")))

	spokeCreateFail := fake.NewClientBuilder().WithScheme(scheme).WithObjects(spokeObjects()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(
				ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption,
			) error {
				return fmt.Errorf("create failed")
			},
		}).Build()
	err = (&Syncer{
		Hub:    newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a")),
		Spokes: []Spoke{{Name: "s1", Client: spokeCreateFail}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("create namespace")))
}

func TestSyncMissingHubIDSource(t *testing.T) {
	g := gomega.NewWithT(t)
	err := (&Syncer{
		Hub:    newClient(t),
		Config: Config{Logger: logr.Discard()},
	}).Sync(context.Background())
	g.Expect(err).To(gomega.HaveOccurred())
}

func staleManagedNamespace() *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			UID:  "spoke-obj-1",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a-old",
			},
		},
	}
}

func staleManagedLocalQueue() *LocalQueue {
	return &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "pipelines-queue", Namespace: "tenant-a", UID: "spoke-lq-old",
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "other-uid",
			},
		},
		Spec: LocalQueueSpec{ClusterQueue: "keep-me"},
	}
}

func TestSyncReplaceNamespaceDeleteError(t *testing.T) {
	testSyncReplaceNamespaceOpError(t, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*corev1.Namespace); ok {
				return fmt.Errorf("delete denied")
			}
			return c.Delete(ctx, obj, opts...)
		},
	}, "delete namespace", "hub UID replace")
}

func TestSyncReplaceNamespaceCreateError(t *testing.T) {
	testSyncReplaceNamespaceOpError(t, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*corev1.Namespace); ok {
				return fmt.Errorf("create denied")
			}
			return c.Create(ctx, obj, opts...)
		},
	}, "create namespace", "after hub UID replace")
}

func testSyncReplaceNamespaceOpError(t *testing.T, funcs interceptor.Funcs, wantSubstrs ...string) {
	t.Helper()
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a-new"))
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(staleManagedNamespace()).
		WithInterceptorFuncs(funcs).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	for _, want := range wantSubstrs {
		g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(want)))
	}
}

func TestSyncReplaceNamespaceAlreadyExistsReclaims(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a-new"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	// After delete+create race: Create reports AlreadyExists; Get returns a
	// Namespace already annotated for the new hub UID (another sync won).
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(staleManagedNamespace())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				ns, ok := obj.(*corev1.Namespace)
				if !ok {
					return c.Create(ctx, obj, opts...)
				}
				recreated := &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{
						Name: ns.Name,
						UID:  "spoke-obj-2",
						Annotations: map[string]string{
							AnnotationManagedBy:          ManagedByValue,
							AnnotationSourceHub:          "hub-1",
							AnnotationSourceNamespaceUID: "ns-a-new",
						},
					},
				}
				if err := c.Create(ctx, recreated); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(corev1.Resource("namespaces"), ns.Name)
			},
		}).Build()

	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a-new"))
}

func TestSyncReplaceNamespaceAlreadyExistsGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a-new"))
	scheme := testScheme(t)
	var createSeen atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(staleManagedNamespace())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*corev1.Namespace); ok {
					createSeen.Store(true)
					return apierrors.NewAlreadyExists(corev1.Resource("namespaces"), obj.GetName())
				}
				return c.Create(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if _, ok := obj.(*corev1.Namespace); ok && key.Name == "tenant-a" && createSeen.Load() {
					// Fail only the AlreadyExists follow-up Get (after wait+Create).
					return fmt.Errorf("get denied after AlreadyExists")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after replace AlreadyExists")))
}

func TestSyncReplaceNamespaceWaitsOutTerminatingThenRecreates(t *testing.T) {
	g := gomega.NewWithT(t)
	shortNamespaceDeleteWait(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a-new"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	var deleted atomic.Bool
	var gone atomic.Bool
	var waitGets atomic.Int32
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(staleManagedNamespace())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*corev1.Namespace); ok && !gone.Load() {
					// Simulate API delete ack while object remains Terminating.
					deleted.Store(true)
					return nil
				}
				return c.Delete(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if _, ok := obj.(*corev1.Namespace); ok && key.Name == "tenant-a" && deleted.Load() && !gone.Load() {
					n := waitGets.Add(1)
					if n < 3 {
						// Still Terminating with the old UID / markers.
						return c.Get(ctx, key, obj, opts...)
					}
					// Finally gone — remove from store so Create can succeed.
					var stale corev1.Namespace
					if err := c.Get(ctx, key, &stale); err == nil {
						_ = c.Delete(ctx, &stale)
					}
					gone.Store(true)
					return apierrors.NewNotFound(corev1.Resource("namespaces"), key.Name)
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a-new"))

	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))
}

func TestSyncReplaceNamespaceStuckTerminatingErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	shortNamespaceDeleteWait(t)
	ctx := context.Background()
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a-new"))
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(staleManagedNamespace())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*corev1.Namespace); ok {
					// Ack delete but leave the object (stuck Terminating).
					return nil
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("wait for namespace")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("hub UID replace"))

	// Stale spoke NS must remain; Sync must not claim success / create LQ.
	var ns corev1.Namespace
	g.Expect(spoke.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &ns)).To(gomega.Succeed())
	g.Expect(ns.Annotations[AnnotationSourceNamespaceUID]).To(gomega.Equal("ns-a-old"))
}

func TestSyncReplaceNamespaceAlreadyExistsOldUIDErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a-new"))
	scheme := testScheme(t)
	// Wait sees NotFound after Delete; Create races and reports AlreadyExists
	// while the object still has the old source UID. Must error, not
	// claimed=false + exit 0.
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(staleManagedNamespace())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*corev1.Namespace); ok {
					stale := staleManagedNamespace()
					if err := c.Create(ctx, stale); err != nil && !apierrors.IsAlreadyExists(err) {
						return err
					}
					return apierrors.NewAlreadyExists(corev1.Resource("namespaces"), obj.GetName())
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("still present after hub UID replace")))
}

func TestSyncReplaceLocalQueueDeleteError(t *testing.T) {
	testSyncReplaceLocalQueueOpError(t, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*LocalQueue); ok {
				return fmt.Errorf("delete denied")
			}
			return c.Delete(ctx, obj, opts...)
		},
	}, "delete LocalQueue", "for replace")
}

func TestSyncReplaceLocalQueueCreateError(t *testing.T) {
	testSyncReplaceLocalQueueOpError(t, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*LocalQueue); ok {
				return fmt.Errorf("create denied")
			}
			return c.Create(ctx, obj, opts...)
		},
	}, "create LocalQueue", "after replace")
}

func testSyncReplaceLocalQueueOpError(t *testing.T, funcs interceptor.Funcs, wantSubstrs ...string) {
	t.Helper()
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(spokeObjects(managedNS, staleManagedLocalQueue(), defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(funcs).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	for _, want := range wantSubstrs {
		g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring(want)))
	}
}

func TestSyncReplaceLocalQueueAlreadyExistsOwnershipMismatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedNS, staleManagedLocalQueue(), defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				lq, ok := obj.(*LocalQueue)
				if !ok {
					return c.Create(ctx, obj, opts...)
				}
				// Race winner left an unmanaged copy under the same name.
				foreign := &LocalQueue{
					ObjectMeta: metav1.ObjectMeta{
						Name: lq.Name, Namespace: lq.Namespace, UID: "foreign",
					},
					Spec: LocalQueueSpec{ClusterQueue: "foreign-cq"},
				}
				if err := c.Create(ctx, foreign); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(
					schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
					lq.Name)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("ownership mismatch")))
}

func TestSyncReplaceLocalQueueAlreadyExistsReclaims(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "Hold"),
	)
	scheme := testScheme(t)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedNS, staleManagedLocalQueue(), defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				lq, ok := obj.(*LocalQueue)
				if !ok {
					return c.Create(ctx, obj, opts...)
				}
				recreated := lq.DeepCopy()
				recreated.UID = "spoke-lq-new"
				if err := c.Create(ctx, recreated); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(
					schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
					lq.Name)
			},
		}).Build()

	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal(DefaultSpokeClusterQueue))
}

func TestSyncReplaceLocalQueueAlreadyExistsGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	managedNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
	var createSeen atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedNS, staleManagedLocalQueue(), defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*LocalQueue); ok {
					createSeen.Store(true)
					return apierrors.NewAlreadyExists(
						schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
						obj.GetName())
				}
				return c.Create(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok && key.Name == "pipelines-queue" && createSeen.Load() {
					return fmt.Errorf("get denied after AlreadyExists")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after replace AlreadyExists")))
}

func managedLocalQueueWrongCQ() *LocalQueue {
	return &LocalQueue{
		ObjectMeta: metav1.ObjectMeta{
			Name: "pipelines-queue", Namespace: "tenant-a", UID: "spoke-lq-old",
			Annotations: map[string]string{
				AnnotationManagedBy:           ManagedByValue,
				AnnotationSourceHub:           "hub-1",
				AnnotationSourceLocalQueueUID: "lq-a",
			},
		},
		Spec: LocalQueueSpec{ClusterQueue: "old-cluster-queue", StopPolicy: stopPolicy("None")},
	}
}

func managedSpokeTenantNS() *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
		},
	}
}

// defaultSpokeClusterQueue is the target CQ for replace preflight in tests.
func defaultSpokeClusterQueue() *ClusterQueue {
	return &ClusterQueue{
		TypeMeta: metav1.TypeMeta{
			APIVersion: GroupVersion.String(),
			Kind:       "ClusterQueue",
		},
		ObjectMeta: metav1.ObjectMeta{Name: DefaultSpokeClusterQueue},
	}
}

func TestSyncReplaceLocalQueueWaitsOutTerminatingThenRecreates(t *testing.T) {
	g := gomega.NewWithT(t)
	shortNamespaceDeleteWait(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "Hold"),
	)
	scheme := testScheme(t)
	var deleted atomic.Bool
	var gone atomic.Bool
	var waitGets atomic.Int32
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), managedLocalQueueWrongCQ(), defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*LocalQueue); ok && !gone.Load() {
					deleted.Store(true)
					return nil
				}
				return c.Delete(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok && key.Name == "pipelines-queue" && deleted.Load() && !gone.Load() {
					n := waitGets.Add(1)
					if n < 3 {
						return c.Get(ctx, key, obj, opts...)
					}
					var stale LocalQueue
					if err := c.Get(ctx, key, &stale); err == nil {
						_ = c.Delete(ctx, &stale)
					}
					gone.Store(true)
					return apierrors.NewNotFound(
						schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
						key.Name)
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	g.Expect((&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)).To(gomega.Succeed())

	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal(DefaultSpokeClusterQueue))
	g.Expect(lq.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("Hold")))
	g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))
}

func TestSyncReplaceLocalQueueStuckTerminatingErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	shortNamespaceDeleteWait(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), managedLocalQueueWrongCQ(), defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*LocalQueue); ok {
					return nil
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("wait for LocalQueue")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("after replace"))

	var lq LocalQueue
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &lq)).To(gomega.Succeed())
	g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal("old-cluster-queue"))
}

func TestSyncReplaceLocalQueueAlreadyExistsTerminatingSameOwnershipErrors(t *testing.T) {
	// Avi: CQ replace keeps the same source UID. AlreadyExists on a still-
	// Terminating LQ must not succeed via ownership-only reclaim.
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	now := metav1.Now()
	terminating := managedLocalQueueWrongCQ()
	terminating.DeletionTimestamp = &now
	terminating.Finalizers = []string{"kueue.x-k8s.io/resource-in-use"}

	var deleted atomic.Bool
	var waited atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), terminating.DeepCopy(), defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*LocalQueue); ok {
					deleted.Store(true)
					return nil
				}
				return c.Delete(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				// One NotFound satisfies waitSpokeLocalQueueGone; later Gets
				// (AlreadyExists reclaim) see the Terminating object again.
				if _, ok := obj.(*LocalQueue); ok && key.Name == "pipelines-queue" && deleted.Load() && !waited.Load() {
					waited.Store(true)
					return apierrors.NewNotFound(
						schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
						key.Name)
				}
				return c.Get(ctx, key, obj, opts...)
			},
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				lq, ok := obj.(*LocalQueue)
				if !ok {
					return c.Create(ctx, obj, opts...)
				}
				stale := terminating.DeepCopy()
				stale.ResourceVersion = ""
				if err := c.Create(ctx, stale); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(
					schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
					lq.Name)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("still terminating after replace")))
}

func TestSyncReplaceLocalQueueAlreadyExistsStaleClusterQueueErrors(t *testing.T) {
	// AlreadyExists with matching ownership but old CQ (not Terminating) must
	// not count as a successful CQ replace.
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cq", "None"),
	)
	scheme := testScheme(t)
	var deleted atomic.Bool
	var waited atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), managedLocalQueueWrongCQ(), defaultSpokeClusterQueue())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*LocalQueue); ok {
					deleted.Store(true)
					return nil
				}
				return c.Delete(ctx, obj, opts...)
			},
			Get: func(
				ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
			) error {
				if _, ok := obj.(*LocalQueue); ok && key.Name == "pipelines-queue" && deleted.Load() && !waited.Load() {
					waited.Store(true)
					return apierrors.NewNotFound(
						schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
						key.Name)
				}
				return c.Get(ctx, key, obj, opts...)
			},
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				lq, ok := obj.(*LocalQueue)
				if !ok {
					return c.Create(ctx, obj, opts...)
				}
				stale := managedLocalQueueWrongCQ()
				stale.ResourceVersion = ""
				if err := c.Create(ctx, stale); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(
					schema.GroupResource{Group: GroupVersion.Group, Resource: "localqueues"},
					lq.Name)
			},
		}).Build()

	err := (&Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}).Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("clusterQueue")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("old-cluster-queue"))
}
