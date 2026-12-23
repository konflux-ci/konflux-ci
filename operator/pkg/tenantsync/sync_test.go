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
	"testing"

	"github.com/go-logr/logr"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1: %v", err)
	}
	if err := AddToScheme(scheme); err != nil {
		t.Fatalf("add tenantsync: %v", err)
	}
	return scheme
}

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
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

	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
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

		var lq LocalQueue
		g.Expect(c.Get(ctx, types.NamespacedName{Name: "pipelines-queue", Namespace: "tenant-a"}, &lq)).To(gomega.Succeed())
		g.Expect(lq.Spec.ClusterQueue).To(gomega.Equal(DefaultSpokeClusterQueue))
		g.Expect(lq.Spec.StopPolicy).To(gomega.HaveValue(gomega.Equal("None")))
		g.Expect(lq.Annotations[AnnotationSourceLocalQueueUID]).To(gomega.Equal("lq-a"))
	}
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
			Name:      "extra-queue",
			Namespace: "tenant-a",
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

	data, err := client.MergeFrom(original).Data(modified)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(string(data)).NotTo(gomega.ContainSubstring("fairSharing"),
		"merge patch must not clear unmodeled Spec fields")
	g.Expect(string(data)).To(gomega.ContainSubstring("clusterQueue"))
	g.Expect(string(data)).To(gomega.ContainSubstring("stopPolicy"))

	// Nil StopPolicy must appear as JSON null so the spoke field can clear.
	cleared := original.DeepCopy()
	cleared.Spec.StopPolicy = nil
	clearData, err := client.MergeFrom(original).Data(cleared)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(string(clearData)).To(gomega.ContainSubstring(`"stopPolicy":null`))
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
	spoke := newClient(t, managedNS, stale)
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

	spoke := fake.NewClientBuilder().WithScheme(scheme).WithObjects(managedNS).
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

	spokeCreateFail := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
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
