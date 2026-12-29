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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func registryDockerSecret(name, uid string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "tenant-a",
			UID:       types.UID(uid),
			Labels: map[string]string{
				ImageControllerInternalSecretLabel: "true",
			},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: data,
	}
}

func hubImageRepository(pushSecret string) *ImageRepository {
	return &ImageRepository{
		TypeMeta: metav1.TypeMeta{
			APIVersion: ImageRepositoryGroupVersion.String(),
			Kind:       "ImageRepository",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp",
			Namespace: "tenant-a",
			UID:       types.UID("ir-comp"),
		},
		Status: ImageRepositoryStatus{
			Credentials: ImageRepositoryCredentials{
				PushSecretName: pushSecret,
			},
		},
	}
}

// secretAlreadyExistsThenGetFail returns AlreadyExists on Secret create, then
// fails the subsequent Get (createAttempted gates the Get failure so wait/NotFound
// paths still work during replace).
func secretAlreadyExistsThenGetFail(createAttempted *atomic.Bool, getErr string) interceptor.Funcs {
	return interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if sec, ok := obj.(*corev1.Secret); ok && sec.Name == "comp-img-push" {
				createAttempted.Store(true)
				return apierrors.NewAlreadyExists(corev1.Resource("secrets"), sec.Name)
			}
			return c.Create(ctx, obj, opts...)
		},
		Get: func(
			ctx context.Context,
			c client.WithWatch,
			key client.ObjectKey,
			obj client.Object,
			opts ...client.GetOption,
		) error {
			if _, ok := obj.(*corev1.Secret); ok && key.Name == "comp-img-push" && createAttempted.Load() {
				return fmt.Errorf("%s", getErr)
			}
			return c.Get(ctx, key, obj, opts...)
		},
	}
}

func TestResolveHubRegistrySecretsSelectsPushAndNamespacePull(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-push", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"push"}}}`),
	})
	nsPull := registryDockerSecret(ComponentsNamespacePullSecretName, "sec-nspull", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"pull"}}}`),
	})
	// Labeled pull-only Secret not referenced by ImageRepository status.
	orphanPull := registryDockerSecret("comp-img-pull", "sec-pull", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	pac := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pac-gitauth-abc",
			Namespace: "tenant-a",
			UID:       "sec-pac",
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"token": []byte("nope")},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push, nsPull, orphanPull, pac,
	)
	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}

	selected, err := s.resolveHubRegistrySecrets(ctx, logr.Discard(), "tenant-a")
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(selected).To(gomega.HaveLen(2))
	names := []string{selected[0].Name, selected[1].Name}
	g.Expect(names).To(gomega.ConsistOf("comp-img-push", ComponentsNamespacePullSecretName))
}

func TestResolveHubRegistrySecretsSkipsWithoutImageRepository(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-push", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a"), push)
	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}

	selected, err := s.resolveHubRegistrySecrets(ctx, logr.Discard(), "tenant-a")
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(selected).To(gomega.BeEmpty())
}

func TestSyncCopiesReferencedRegistrySecretsToSpokes(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"one"}}}`),
	})
	nsPull := registryDockerSecret(ComponentsNamespacePullSecretName, "sec-nspull", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"ns"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push, nsPull,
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
		var got corev1.Secret
		g.Expect(c.Get(ctx, types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}, &got)).To(gomega.Succeed())
		g.Expect(got.Type).To(gomega.Equal(corev1.SecretTypeDockerConfigJson))
		g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal([]byte(`{"auths":{"quay.io":{"auth":"one"}}}`)))
		g.Expect(got.Annotations[AnnotationManagedBy]).To(gomega.Equal(ManagedByValue))
		g.Expect(got.Annotations[AnnotationSourceHub]).To(gomega.Equal("hub-1"))
		g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-a"))
		g.Expect(got.OwnerReferences).To(gomega.BeEmpty())

		var gotPull corev1.Secret
		g.Expect(c.Get(ctx, types.NamespacedName{
			Name: ComponentsNamespacePullSecretName, Namespace: "tenant-a",
		}, &gotPull)).To(gomega.Succeed())
		g.Expect(gotPull.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-nspull"))
	}
}

func TestSyncSkipsUnreferencedLabeledSecrets(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	orphanPull := registryDockerSecret("comp-img-pull", "sec-pull", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push, orphanPull,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	pushNN := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	g.Expect(spoke.Get(ctx, pushNN, &corev1.Secret{})).To(gomega.Succeed())
	err := spoke.Get(ctx, types.NamespacedName{Name: "comp-img-pull", Namespace: "tenant-a"}, &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "unreferenced pull Secret must not be copied: %v", err)
}

func TestSyncSkipsNonImageControllerSecrets(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	pac := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pac-gitauth-xyz",
			Namespace: "tenant-a",
			UID:       "sec-pac",
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"token": []byte("secret")},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("pac-gitauth-xyz"),
		pac,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	// Referenced but ineligible push: do not copy, and defer spoke dispatch.
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not an Image Controller dockerconfig")))

	err = spoke.Get(ctx, types.NamespacedName{Name: "pac-gitauth-xyz", Namespace: "tenant-a"}, &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "non-IC secrets must not be copied: %v", err)
}

func TestSyncRotatesRegistrySecretData(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var current corev1.Secret
	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	g.Expect(hub.Get(ctx, nn, &current)).To(gomega.Succeed())
	current.Data[corev1.DockerConfigJsonKey] = []byte(`{"auths":{"quay.io":{"auth":"new"}}}`)
	g.Expect(hub.Update(ctx, &current)).To(gomega.Succeed())

	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var got corev1.Secret
	g.Expect(spoke.Get(ctx, nn, &got)).To(gomega.Succeed())
	g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal([]byte(`{"auths":{"quay.io":{"auth":"new"}}}`)))
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-a"))
}

func TestWaitSpokeSecretOldUIDGoneAllowsConcurrentRecreate(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	// Same name, different UID — old object is gone; wait must not block on name.
	recreated := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "spoke-new",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-b",
			},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	spoke := newClient(t, recreated)
	g.Expect(waitSpokeSecretOldUIDGone(ctx, Spoke{Name: "s1", Client: spoke},
		"tenant-a", "comp-img-push", "spoke-old")).To(gomega.Succeed())
}

func TestWaitSpokeSecretOldUIDGoneTimesOutWhileSameUID(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	shortNamespaceDeleteWait(t)

	stuck := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "spoke-old",
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	spoke := newClient(t, stuck)
	err := waitSpokeSecretOldUIDGone(ctx, Spoke{Name: "s1", Client: spoke},
		"tenant-a", "comp-img-push", "spoke-old")
	g.Expect(err).To(gomega.HaveOccurred())
}

func TestSyncPatchesRegistrySecretWhenHubUIDChanges(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	secretDeletes := 0
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					secretDeletes++
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).WithObjects(spokeObjects()...).Build()
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	var before corev1.Secret
	g.Expect(spoke.Get(ctx, nn, &before)).To(gomega.Succeed())
	g.Expect(before.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-a"))

	// Recreate hub Secret under the same name with a new UID and credentials.
	// Do not Sync between Delete and Create, or GC would remove the spoke copy first.
	g.Expect(hub.Delete(ctx, push)).To(gomega.Succeed())
	recreated := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"recreated"}}}`),
	})
	g.Expect(hub.Create(ctx, recreated)).To(gomega.Succeed())

	secretDeletes = 0
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(secretDeletes).To(gomega.BeZero(),
		"same-hub source UID change must patch in place (no delete-wait-create)")

	var got corev1.Secret
	g.Expect(spoke.Get(ctx, nn, &got)).To(gomega.Succeed())
	g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal(
		[]byte(`{"auths":{"quay.io":{"auth":"recreated"}}}`)))
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-b"))
	g.Expect(got.Annotations[AnnotationManagedBy]).To(gomega.Equal(ManagedByValue))
}

func TestSyncReplacesImmutableRegistrySecretWhenHubUIDChanges(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	secretDeletes := 0
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					secretDeletes++
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).WithObjects(spokeObjects()...).Build()
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	var spokeSecret corev1.Secret
	g.Expect(spoke.Get(ctx, nn, &spokeSecret)).To(gomega.Succeed())
	immutable := true
	spokeSecret.Immutable = &immutable
	g.Expect(spoke.Update(ctx, &spokeSecret)).To(gomega.Succeed())

	g.Expect(hub.Delete(ctx, push)).To(gomega.Succeed())
	recreated := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"recreated"}}}`),
	})
	g.Expect(hub.Create(ctx, recreated)).To(gomega.Succeed())

	secretDeletes = 0
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(secretDeletes).To(gomega.Equal(1),
		"immutable spoke Secret with new hub credentials must delete-wait-create")

	var got corev1.Secret
	g.Expect(spoke.Get(ctx, nn, &got)).To(gomega.Succeed())
	g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal(
		[]byte(`{"auths":{"quay.io":{"auth":"recreated"}}}`)))
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-b"))
	g.Expect(got.Immutable == nil || !*got.Immutable).To(gomega.BeTrue(),
		"replacement should not inherit immutable:true")
}

func TestSyncDefersRegistrySecretGCOnlyForFailedTenantAndSpoke(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	data := map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)}
	old := registryDockerSecret("push-old", "sec-old", data)
	replacement := registryDockerSecret("push-new", "sec-new", data)
	other := registryDockerSecret("push-other", "sec-other", data)
	other.Namespace = "tenant-b"
	ir := hubImageRepository(old.Name)
	otherIR := hubImageRepository(other.Name)
	otherIR.Namespace = other.Namespace
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a"), tenantNS("tenant-b", "ns-b"),
		ir, otherIR, old, replacement, other)

	reject := true
	first := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(spokeObjects()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if sec, ok := obj.(*corev1.Secret); ok && reject && sec.Name == replacement.Name {
					return fmt.Errorf("replacement denied")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
	second := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: first}, {Name: "s2", Client: second}},
		Config: Config{Logger: logr.Discard()},
	}
	get := func(c client.Client, secret *corev1.Secret) error {
		return c.Get(ctx, client.ObjectKeyFromObject(secret), &corev1.Secret{})
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(get(first, other)).To(gomega.Succeed())
	g.Expect(get(second, old)).To(gomega.Succeed())

	g.Expect(hub.Get(ctx, client.ObjectKeyFromObject(ir), ir)).To(gomega.Succeed())
	ir.Status.Credentials.PushSecretName = replacement.Name
	g.Expect(hub.Update(ctx, ir)).To(gomega.Succeed())
	g.Expect(hub.Delete(ctx, otherIR)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.MatchError(gomega.ContainSubstring("replacement denied")))
	g.Expect(get(first, old)).To(gomega.Succeed())
	g.Expect(apierrors.IsNotFound(get(first, replacement))).To(gomega.BeTrue())
	g.Expect(apierrors.IsNotFound(get(first, other))).To(gomega.BeTrue())
	g.Expect(get(second, replacement)).To(gomega.Succeed())
	g.Expect(apierrors.IsNotFound(get(second, old))).To(gomega.BeTrue())

	reject = false
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(get(first, replacement)).To(gomega.Succeed())
	g.Expect(apierrors.IsNotFound(get(first, old))).To(gomega.BeTrue())
}

func TestSyncGCsRegistrySecretWhenNoLongerReferenced(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	ir := hubImageRepository("comp-img-push")
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		ir, push,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	g.Expect(spoke.Get(ctx, nn, &corev1.Secret{})).To(gomega.Succeed())

	g.Expect(hub.Delete(ctx, ir)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, nn, &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"spoke Secret must be GC'd when ImageRepository no longer references it: %v", err)
}

func TestSyncGCsRegistrySecretWhenHubDeleted(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	g.Expect(hub.Delete(ctx, push)).To(gomega.Succeed())
	// IR still names the push Secret: sync waits (error) but GC keep-set omits
	// the missing hub Secret so the spoke copy is removed.
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not found on hub yet")))

	err = spoke.Get(ctx, types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"},
		&corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "managed spoke Secret must be GC'd: %v", err)
}

func TestSyncKeepsRegistrySecretWhenTenantLabelRemoved(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"keep"}}}`),
	})
	nsPull := registryDockerSecret(ComponentsNamespacePullSecretName, "sec-nspull", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push, nsPull,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	// Deselect hub NS (label removal); hub ImageRepository and Secrets remain.
	var hubNS corev1.Namespace
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &hubNS)).To(gomega.Succeed())
	hubNS.Labels = nil
	g.Expect(hub.Update(ctx, &hubNS)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	var got corev1.Secret
	g.Expect(spoke.Get(ctx, nn, &got)).To(gomega.Succeed(),
		"spoke registry Secret must remain while hub source is still referenced")
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-a"))
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: ComponentsNamespacePullSecretName, Namespace: "tenant-a",
	}, &corev1.Secret{})).To(gomega.Succeed())
}

func TestSyncGCsRegistrySecretWhenHubDeletedWhileDeselected(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	ir := hubImageRepository("comp-img-push")
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		ir, push,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var hubNS corev1.Namespace
	g.Expect(hub.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &hubNS)).To(gomega.Succeed())
	hubNS.Labels = nil
	g.Expect(hub.Update(ctx, &hubNS)).To(gomega.Succeed())
	g.Expect(hub.Delete(ctx, push)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"},
		&corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"deselected spoke Secret must GC when hub source is deleted: %v", err)
}

func TestSyncPreservesUnmanagedSpokeSecret(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"hub"}}}`),
	})
	unmanaged := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "spoke-unmanaged",
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"spoke"}}}`)},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
			Labels: map[string]string{"konflux-ci.dev/type": "tenant"},
		},
	}
	spoke := newClient(t, spokeNS, unmanaged)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var got corev1.Secret
	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	g.Expect(spoke.Get(ctx, nn, &got)).To(gomega.Succeed())
	g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal([]byte(`{"auths":{"quay.io":{"auth":"spoke"}}}`)))
	g.Expect(got.Annotations[AnnotationManagedBy]).To(gomega.BeEmpty())
}

func TestSyncPreservesOtherHubRegistrySecret(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"hub"}}}`),
	})
	otherHub := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "spoke-other",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "other-hub",
				AnnotationSourceSecretUID: "other-sec",
			},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"other"}}}`)},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
			Labels: map[string]string{"konflux-ci.dev/type": "tenant"},
		},
	}
	spoke := newClient(t, spokeNS, otherHub)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var got corev1.Secret
	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	g.Expect(spoke.Get(ctx, nn, &got)).To(gomega.Succeed())
	g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal(
		[]byte(`{"auths":{"quay.io":{"auth":"other"}}}`)))
	g.Expect(got.Annotations[AnnotationSourceHub]).To(gomega.Equal("other-hub"))
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("other-sec"))
}

func TestSyncPreservesIncompleteOwnershipRegistrySecret(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"hub"}}}`),
	})
	// This hub's markers but empty source UID — leave alone (do not replace or patch).
	incomplete := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "spoke-incomplete",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "hub-1",
			},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"stale"}}}`)},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	spokeNS := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          "hub-1",
				AnnotationSourceNamespaceUID: "ns-a",
			},
			Labels: map[string]string{"konflux-ci.dev/type": "tenant"},
		},
	}
	spoke := newClient(t, spokeNS, incomplete)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var got corev1.Secret
	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	g.Expect(spoke.Get(ctx, nn, &got)).To(gomega.Succeed())
	g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal(
		[]byte(`{"auths":{"quay.io":{"auth":"stale"}}}`)))
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.BeEmpty())
}

func TestSyncGCsRegistrySecretWhenInternalLabelRemoved(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	g.Expect(spoke.Get(ctx, nn, &corev1.Secret{})).To(gomega.Succeed())

	var current corev1.Secret
	g.Expect(hub.Get(ctx, nn, &current)).To(gomega.Succeed())
	delete(current.Labels, ImageControllerInternalSecretLabel)
	g.Expect(hub.Update(ctx, &current)).To(gomega.Succeed())

	// Sync defers dispatch (ineligible referenced push) while GC keep-set omits
	// the Secret so the spoke copy is removed.
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not an Image Controller dockerconfig")))

	err = spoke.Get(ctx, nn, &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"spoke Secret must be GC'd when hub Secret loses Image Controller label: %v", err)
}

func TestSyncSkipsRegistrySecretInUnclaimedNamespace(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	// Pre-existing unmanaged namespace — claimed=false, so Secrets must not sync.
	unmanagedNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tenant-a", UID: "pre"}}
	spoke := newClient(t, unmanagedNS)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	err := spoke.Get(ctx, types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"},
		&corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"must not sync registry Secret into an unclaimed spoke namespace: %v", err)
}

func TestSyncRegistrySecretIdempotent(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"stable"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	nn := types.NamespacedName{Name: "comp-img-push", Namespace: "tenant-a"}
	var first corev1.Secret
	g.Expect(spoke.Get(ctx, nn, &first)).To(gomega.Succeed())

	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var second corev1.Secret
	g.Expect(spoke.Get(ctx, nn, &second)).To(gomega.Succeed())
	g.Expect(second.UID).To(gomega.Equal(first.UID))
	g.Expect(second.ResourceVersion).To(gomega.Equal(first.ResourceVersion))
	g.Expect(second.Data).To(gomega.Equal(first.Data))
	g.Expect(second.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-a"))
}

func legacyHubImageRepository(name, pushSecret string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(ImageRepositoryLegacyGroupVersion.WithKind("ImageRepository"))
	obj.SetName(name)
	obj.SetNamespace("tenant-a")
	obj.SetUID(types.UID("ir-legacy-" + name))
	_ = unstructured.SetNestedField(obj.Object, pushSecret, "status", "credentials", "push-secret")
	return obj
}

func TestResolveHubRegistrySecretsIncludesLegacyImageRepository(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("legacy-img-push", "sec-legacy", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"legacy"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		legacyHubImageRepository("legacy-comp", "legacy-img-push"),
		push,
	)
	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}

	selected, err := s.resolveHubRegistrySecrets(ctx, logr.Discard(), "tenant-a")
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(selected).To(gomega.HaveLen(1))
	g.Expect(selected[0].Name).To(gomega.Equal("legacy-img-push"))
}

func TestSyncCopiesLegacyReferencedRegistrySecret(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("legacy-img-push", "sec-legacy", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"legacy"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		legacyHubImageRepository("legacy-comp", "legacy-img-push"),
		push,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var got corev1.Secret
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "legacy-img-push", Namespace: "tenant-a",
	}, &got)).To(gomega.Succeed())
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-legacy"))
}

func TestListHubImageRepositoriesTypedNoMatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	hub := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*ImageRepositoryList); ok {
					return &meta.NoKindMatchError{
						GroupKind: schema.GroupKind{
							Group: ImageRepositoryGroupVersion.Group,
							Kind:  "ImageRepository",
						},
					}
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()

	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	items, err := s.listHubImageRepositoriesTyped(ctx, "tenant-a")
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(items).To(gomega.BeEmpty())
}

func TestListHubImageRepositoriesTypedListError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	hub := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*ImageRepositoryList); ok {
					return fmt.Errorf("list denied")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()

	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	_, err := s.listHubImageRepositoriesTyped(ctx, "tenant-a")
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("list ImageRepositories")))
}

func TestListHubImageRepositoryPushSecretsUnstructuredNoMatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	hub := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				u, ok := list.(*unstructured.UnstructuredList)
				if ok && u.GroupVersionKind().GroupVersion() == ImageRepositoryLegacyGroupVersion {
					return &meta.NoKindMatchError{
						GroupKind: schema.GroupKind{
							Group: ImageRepositoryLegacyGroupVersion.Group,
							Kind:  "ImageRepository",
						},
					}
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()

	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	names, found, err := s.listHubImageRepositoryPushSecretsUnstructured(
		ctx, "tenant-a", ImageRepositoryLegacyGroupVersion)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(found).To(gomega.BeFalse())
	g.Expect(names).To(gomega.BeEmpty())
}

func TestResolveHubRegistrySecretsGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	hub := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(
			kubeSystem("hub-1"),
			tenantNS("tenant-a", "ns-a"),
			hubImageRepository("comp-img-push"),
		).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				if _, ok := obj.(*corev1.Secret); ok && key.Name == "comp-img-push" {
					return fmt.Errorf("get secret denied")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	_, err := s.resolveHubRegistrySecrets(ctx, logr.Discard(), "tenant-a")
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get Secret")))
}

func TestResolveHubRegistrySecretsPushSecretNotFound(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
	)
	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	_, err := s.resolveHubRegistrySecrets(ctx, logr.Discard(), "tenant-a")
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not found on hub yet")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("comp-img-push"))
}

func TestResolveHubRegistrySecretsIneligiblePushErrors(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	// Exists and is referenced, but lacks the Image Controller label / type.
	ineligible := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "sec-bad",
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"token": []byte("nope")},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		ineligible,
	)
	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	_, err := s.resolveHubRegistrySecrets(ctx, logr.Discard(), "tenant-a")
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not an Image Controller dockerconfig")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("comp-img-push"))

	// GC keep-set omits the ineligible push (no error) so spoke copies can GC.
	gcSecrets, gcErr := s.resolveHubRegistrySecretsForGC(ctx, logr.Discard(), "tenant-a")
	g.Expect(gcErr).NotTo(gomega.HaveOccurred())
	g.Expect(gcSecrets).To(gomega.BeEmpty())
}

func TestResolveHubRegistrySecretsSkipsIneligibleNamespacePull(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	badPull := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ComponentsNamespacePullSecretName,
			Namespace: "tenant-a",
			UID:       "sec-bad-pull",
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"token": []byte("nope")},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push, badPull,
	)
	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	selected, err := s.resolveHubRegistrySecrets(ctx, logr.Discard(), "tenant-a")
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(selected).To(gomega.HaveLen(1))
	g.Expect(selected[0].Name).To(gomega.Equal("comp-img-push"))
}

func TestResolveHubRegistrySecretsSkipsMissingNamespacePull(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	selected, err := s.resolveHubRegistrySecrets(ctx, logr.Discard(), "tenant-a")
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(selected).To(gomega.HaveLen(1))
	g.Expect(selected[0].Name).To(gomega.Equal("comp-img-push"))
}

func TestSyncDefersSpokeDispatchWhenPushIneligible(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ineligible := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "sec-bad",
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"token": []byte("nope")},
	}
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubLQ("tenant-a", "pipelines-queue", "lq-a", "cluster-pipeline-queue", "None"),
		hubImageRepository("comp-img-push"),
		ineligible,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not an Image Controller dockerconfig")))

	err = spoke.Get(ctx, types.NamespacedName{
		Name: "comp-img-push", Namespace: "tenant-a",
	}, &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"spoke must not copy ineligible Secret: %v", err)

	err = spoke.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: "tenant-a",
	}, &rbacv1.RoleBinding{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"RoleBinding must be deferred until push credential is eligible: %v", err)

	err = spoke.Get(ctx, types.NamespacedName{
		Name: "pipelines-queue", Namespace: "tenant-a",
	}, &LocalQueue{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(),
		"LocalQueue must be deferred until push credential is eligible: %v", err)
}

func TestSyncDefersRegistrySecretGCWhenHubResolveGetFails(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	pushA := registryDockerSecret("comp-a-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	pushB := registryDockerSecret("comp-b-push", "sec-b", pushA.Data)
	pushB.Namespace = "tenant-b"
	irB := hubImageRepository("comp-b-push")
	irB.Namespace = "tenant-b"
	hubBase := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		tenantNS("tenant-b", "ns-b"),
		hubImageRepository("comp-a-push"),
		irB, pushA, pushB,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub: hubBase, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	denyGetA := true
	s.Hub = fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(
			kubeSystem("hub-1"),
			tenantNS("tenant-a", "ns-a"),
			tenantNS("tenant-b", "ns-b"),
			hubImageRepository("comp-a-push"),
			irB, pushA, pushB,
		).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				if _, ok := obj.(*corev1.Secret); ok && denyGetA &&
					key.Namespace == "tenant-a" && key.Name == pushA.Name {
					return fmt.Errorf("get secret denied")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()

	// Drop tenant-b's IR so its spoke Secret would be GC'd if sync continues.
	g.Expect(s.Hub.Delete(ctx, irB)).To(gomega.Succeed())
	g.Expect(s.Hub.Delete(ctx, pushB)).To(gomega.Succeed())

	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get Secret")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("tenant-a"))
	g.Expect(spoke.Get(ctx, client.ObjectKeyFromObject(pushA), &corev1.Secret{})).
		To(gomega.Succeed(), "hub resolve Get failure must defer Secret GC")
	g.Expect(apierrors.IsNotFound(spoke.Get(ctx, client.ObjectKeyFromObject(pushB), &corev1.Secret{}))).
		To(gomega.BeTrue(), "other tenants must still GC")

	denyGetA = false
	g.Expect(s.Hub.Delete(ctx, hubImageRepository("comp-a-push"))).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(apierrors.IsNotFound(spoke.Get(ctx, client.ObjectKeyFromObject(pushA), &corev1.Secret{}))).
		To(gomega.BeTrue(), "retry must GC after hub resolve recovers")
}

func TestSyncWaitsForMissingPushSecretBeforeDispatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	queue := hubLQ("tenant-a", "pipelines-queue", "lq-a", "cluster-pipeline-queue", "None")
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		queue,
		hubImageRepository("comp-img-push"),
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("not found on hub yet")))
	g.Expect(apierrors.IsNotFound(spoke.Get(ctx, client.ObjectKey{Name: "tenant-a"}, &corev1.Namespace{}))).
		To(gomega.BeTrue(), "namespace must not sync before push Secret exists")
	g.Expect(apierrors.IsNotFound(spoke.Get(ctx, client.ObjectKeyFromObject(queue), &LocalQueue{}))).
		To(gomega.BeTrue())
	g.Expect(apierrors.IsNotFound(spoke.Get(ctx, client.ObjectKey{
		Namespace: "tenant-a", Name: MultiKueueWorkloadRoleBindingName,
	}, &rbacv1.RoleBinding{}))).To(gomega.BeTrue())

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	g.Expect(hub.Create(ctx, push)).To(gomega.Succeed())
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, client.ObjectKeyFromObject(push), &corev1.Secret{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, client.ObjectKeyFromObject(queue), &LocalQueue{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, client.ObjectKey{
		Namespace: "tenant-a", Name: MultiKueueWorkloadRoleBindingName,
	}, &rbacv1.RoleBinding{})).To(gomega.Succeed())
}

func TestSyncContinuesOtherTenantsWhenPushSecretMissing(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	pushB := registryDockerSecret("comp-b-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	pushB.Namespace = "tenant-b"
	irB := hubImageRepository("comp-b-push")
	irB.Namespace = "tenant-b"
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		tenantNS("tenant-b", "ns-b"),
		hubImageRepository("comp-a-push"),
		irB,
		pushB,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("tenant-a")))
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("comp-a-push")))
	g.Expect(apierrors.IsNotFound(spoke.Get(ctx, client.ObjectKey{Name: "tenant-a"}, &corev1.Namespace{}))).
		To(gomega.BeTrue())
	g.Expect(spoke.Get(ctx, client.ObjectKeyFromObject(pushB), &corev1.Secret{})).To(gomega.Succeed())
}

func TestSyncToleratesRegistrySecretAlreadyExists(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if sec, ok := obj.(*corev1.Secret); ok && sec.Name == "comp-img-push" {
					if err := c.Create(ctx, obj, opts...); err != nil {
						return err
					}
					return apierrors.NewAlreadyExists(corev1.Resource("secrets"), sec.Name)
				}
				return c.Create(ctx, obj, opts...)
			},
		}).WithObjects(spokeObjects()...).Build()

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "comp-img-push", Namespace: "tenant-a",
	}, &corev1.Secret{})).To(gomega.Succeed())
}

// Opaque→dockerconfigjson replace control-flow / race coverage on the fake
// client. API type immutability is covered by
// TestEnsureSpokeSecretReplacesTypeAgainstAPIServer (envtest).
func TestSyncReplaceRegistrySecretAlreadyExistsReclaims(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"new"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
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
			Labels: map[string]string{"konflux-ci.dev/type": "tenant"},
		},
	}
	// Opaque type forces delete-wait-create (Secret type is immutable).
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
			Labels: map[string]string{ImageControllerInternalSecretLabel: "true"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedNS, stale)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				sec, ok := obj.(*corev1.Secret)
				if !ok || sec.Name != "comp-img-push" {
					return c.Create(ctx, obj, opts...)
				}
				recreated := sec.DeepCopy()
				recreated.UID = "spoke-new"
				// Stale data so AlreadyExists path must patch.
				recreated.Data = map[string][]byte{
					corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"stale"}}}`),
				}
				if err := c.Create(ctx, recreated); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(corev1.Resource("secrets"), sec.Name)
			},
		}).Build()

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var got corev1.Secret
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "comp-img-push", Namespace: "tenant-a",
	}, &got)).To(gomega.Succeed())
	g.Expect(got.Type).To(gomega.Equal(corev1.SecretTypeDockerConfigJson))
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-b"))
	g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal(
		[]byte(`{"auths":{"quay.io":{"auth":"new"}}}`)))
}

func TestSyncReplaceRegistrySecretAlreadyExistsOwnershipMismatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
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
			Labels: map[string]string{"konflux-ci.dev/type": "tenant"},
		},
	}
	// Opaque type forces delete-wait-create (Secret type is immutable).
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedNS, stale)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				sec, ok := obj.(*corev1.Secret)
				if !ok || sec.Name != "comp-img-push" {
					return c.Create(ctx, obj, opts...)
				}
				foreign := sec.DeepCopy()
				foreign.UID = "spoke-foreign"
				foreign.Annotations = map[string]string{
					AnnotationManagedBy:       ManagedByValue,
					AnnotationSourceHub:       "other-hub",
					AnnotationSourceSecretUID: "other",
				}
				if err := c.Create(ctx, foreign); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(corev1.Resource("secrets"), sec.Name)
			},
		}).Build()

	s := &Syncer{
		Hub:    hub,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("ownership mismatch")))
}

func TestSyncSkipsRegistrySecretGCWhenDeselectedResolveFails(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	otherPush := push.DeepCopy()
	otherPush.Namespace = "tenant-b"
	otherPush.UID = "sec-b"
	otherIR := hubImageRepository(push.Name)
	otherIR.Namespace = "tenant-b"
	hubBase := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push, tenantNS("tenant-b", "ns-b"), otherIR, otherPush,
	)
	spoke := newClient(t)
	s := &Syncer{
		Hub:    hubBase,
		Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	// Both credentials become orphaned, but only tenant-a loses hub read access.
	aNS := tenantNS("tenant-a", "ns-a")
	bNS := tenantNS("tenant-b", "ns-b")
	aNS.Labels, bNS.Labels = nil, nil
	denyRead := true
	s.Hub = fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(aNS, bNS, kubeSystem("hub-1")).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*ImageRepositoryList); ok && denyRead &&
					(&client.ListOptions{}).ApplyOptions(opts).Namespace == aNS.Name {
					return fmt.Errorf("list ImageRepositories denied")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()

	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("list ImageRepositories denied")))
	g.Expect(err.Error()).To(gomega.ContainSubstring("deselected namespace tenant-a"))
	key := client.ObjectKeyFromObject(push)
	var retained corev1.Secret
	g.Expect(spoke.Get(ctx, key, &retained)).To(gomega.Succeed())
	g.Expect(retained.Data).To(gomega.Equal(push.Data))
	err = spoke.Get(ctx, client.ObjectKeyFromObject(otherPush), &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "tenant-b cleanup must continue: %v", err)

	denyRead = false
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	err = spoke.Get(ctx, key, &corev1.Secret{})
	g.Expect(apierrors.IsNotFound(err)).To(gomega.BeTrue(), "retry must remove tenant-a orphan: %v", err)
}

func TestDeleteSpokeSecretIfOrphanSkipsIncompleteOwnership(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	spoke := newClient(t)
	incomplete := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			UID:       "spoke-1",
			Annotations: map[string]string{
				AnnotationManagedBy: ManagedByValue,
				AnnotationSourceHub: "hub-1",
				// missing source-secret-uid
			},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	g.Expect(spoke.Create(ctx, incomplete)).To(gomega.Succeed())

	s := &Syncer{Config: Config{Logger: logr.Discard()}}
	g.Expect(s.deleteSpokeSecretIfOrphan(ctx, logr.Discard(),
		Spoke{Name: "s1", Client: spoke}, "hub-1", "tenant-a", incomplete)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "comp-img-push", Namespace: "tenant-a",
	}, &corev1.Secret{})).To(gomega.Succeed())
}

func TestImageRepositoryDeepCopyNil(t *testing.T) {
	g := gomega.NewWithT(t)
	var ir *ImageRepository
	g.Expect(ir.DeepCopy()).To(gomega.BeNil())
	var list *ImageRepositoryList
	g.Expect(list.DeepCopy()).To(gomega.BeNil())
}

func TestListHubImageRepositoryPushSecretsUnstructuredListError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	hub := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				u, ok := list.(*unstructured.UnstructuredList)
				if ok && u.GroupVersionKind().GroupVersion() == ImageRepositoryLegacyGroupVersion {
					return fmt.Errorf("list legacy denied")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()

	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	_, _, err := s.listHubImageRepositoryPushSecretsUnstructured(
		ctx, "tenant-a", ImageRepositoryLegacyGroupVersion)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("list ImageRepositories")))
}

func TestSyncRegistrySecretCreateError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if sec, ok := obj.(*corev1.Secret); ok && sec.Name == "comp-img-push" {
					return fmt.Errorf("create secret denied")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).WithObjects(spokeObjects()...).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("create Secret")))
}

func TestSyncReplaceRegistrySecretDeleteError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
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
			Labels: map[string]string{"konflux-ci.dev/type": "tenant"},
		},
	}
	// Opaque type forces delete-wait-create (Secret type is immutable).
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "comp-img-push", Namespace: "tenant-a", UID: "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedNS, stale)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return fmt.Errorf("delete secret denied")
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("delete Secret")))
}

func TestListReferencedRegistrySecretNamesLegacyListError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	hub := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(tenantNS("tenant-a", "ns-a")).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				u, ok := list.(*unstructured.UnstructuredList)
				if ok && u.GroupVersionKind().GroupVersion() == ImageRepositoryLegacyGroupVersion {
					return fmt.Errorf("list legacy denied")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()

	s := &Syncer{Hub: hub, Config: Config{Logger: logr.Discard()}}
	_, err := s.listReferencedRegistrySecretNames(ctx, "tenant-a")
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("list ImageRepositories")))
}

func TestSyncRegistrySecretAlreadyExistsGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	var createAttempted atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(secretAlreadyExistsThenGetFail(
			&createAttempted, "get after already-exists denied")).
		WithObjects(spokeObjects()...).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after AlreadyExists")))
}

func TestSyncRegistrySecretInitialGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS())...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				if _, ok := obj.(*corev1.Secret); ok && key.Name == "comp-img-push" {
					return fmt.Errorf("get secret denied")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get Secret")))
}

func TestSyncRegistrySecretPatchError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	existing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "comp-img-push",
			Namespace: "tenant-a",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
			Labels: map[string]string{ImageControllerInternalSecretLabel: "true"},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"stale"}}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), existing)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context,
				c client.WithWatch,
				obj client.Object,
				patch client.Patch,
				opts ...client.PatchOption,
			) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return fmt.Errorf("patch secret denied")
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("patch Secret")))
}

func TestSyncReplaceRegistrySecretWaitError(t *testing.T) {
	g := gomega.NewWithT(t)
	shortNamespaceDeleteWait(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "comp-img-push", Namespace: "tenant-a", UID: "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), stale)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				// Pretend delete succeeded without removing the object so wait keeps seeing it.
				if _, ok := obj.(*corev1.Secret); ok {
					return nil
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("old UID gone")))
}

func TestSyncReplaceRegistrySecretCreateError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "comp-img-push", Namespace: "tenant-a", UID: "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), stale)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if sec, ok := obj.(*corev1.Secret); ok && sec.Name == "comp-img-push" {
					return fmt.Errorf("create after replace denied")
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("create Secret")))
}

func TestSyncReplaceRegistrySecretAlreadyExistsGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "comp-img-push", Namespace: "tenant-a", UID: "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	var createAttempted atomic.Bool
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), stale)...).
		WithInterceptorFuncs(secretAlreadyExistsThenGetFail(
			&createAttempted, "get after replace AlreadyExists denied")).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after replace AlreadyExists")))
}

func TestSyncReplaceRegistrySecretAlreadyExistsMatchingData(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"new"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "comp-img-push", Namespace: "tenant-a", UID: "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
			Labels: map[string]string{ImageControllerInternalSecretLabel: "true"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), stale)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				sec, ok := obj.(*corev1.Secret)
				if !ok || sec.Name != "comp-img-push" {
					return c.Create(ctx, obj, opts...)
				}
				recreated := sec.DeepCopy()
				recreated.UID = "spoke-new"
				if err := c.Create(ctx, recreated); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(corev1.Resource("secrets"), sec.Name)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	var got corev1.Secret
	g.Expect(spoke.Get(ctx, types.NamespacedName{
		Name: "comp-img-push", Namespace: "tenant-a",
	}, &got)).To(gomega.Succeed())
	g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal("sec-b"))
	g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal(
		[]byte(`{"auths":{"quay.io":{"auth":"new"}}}`)))
}

func TestSyncReplaceRegistrySecretAlreadyExistsPatchError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-b", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"new"}}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	stale := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "comp-img-push", Namespace: "tenant-a", UID: "spoke-old",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
			Labels: map[string]string{ImageControllerInternalSecretLabel: "true"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS(), stale)...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				sec, ok := obj.(*corev1.Secret)
				if !ok || sec.Name != "comp-img-push" {
					return c.Create(ctx, obj, opts...)
				}
				recreated := sec.DeepCopy()
				recreated.UID = "spoke-new"
				recreated.Data = map[string][]byte{
					corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"stale"}}}`),
				}
				if err := c.Create(ctx, recreated); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return apierrors.NewAlreadyExists(corev1.Resource("secrets"), sec.Name)
			},
			Patch: func(
				ctx context.Context,
				c client.WithWatch,
				obj client.Object,
				patch client.Patch,
				opts ...client.PatchOption,
			) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return fmt.Errorf("patch after replace AlreadyExists denied")
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("after replace AlreadyExists")))
}

func TestWaitSpokeSecretOldUIDGoneGetError(t *testing.T) {
	g := gomega.NewWithT(t)
	shortNamespaceDeleteWait(t)
	ctx := context.Background()
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(
				ctx context.Context,
				c client.WithWatch,
				key client.ObjectKey,
				obj client.Object,
				opts ...client.GetOption,
			) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return fmt.Errorf("get during wait denied")
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
	err := waitSpokeSecretOldUIDGone(ctx, Spoke{Name: "s1", Client: spoke},
		"tenant-a", "comp-img-push", "spoke-old")
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("get during wait denied")))
}

func TestGCRegistrySecretsListError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*corev1.SecretList); ok {
					return fmt.Errorf("list secrets denied")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
	s := &Syncer{Config: Config{Logger: logr.Discard()}}
	err := s.gcRegistrySecretsInNamespace(ctx, logr.Discard(),
		Spoke{Name: "s1", Client: spoke}, "hub-1", "tenant-a", nil)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("list Secrets")))
}

func TestDeleteSpokeSecretIfOrphanDeleteError(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	scheme := testScheme(t)
	owned := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "comp-img-push", Namespace: "tenant-a", UID: "spoke-1",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "sec-a",
			},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(owned).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return fmt.Errorf("delete orphan denied")
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).Build()
	s := &Syncer{Config: Config{Logger: logr.Discard()}}
	err := s.deleteSpokeSecretIfOrphan(ctx, logr.Discard(),
		Spoke{Name: "s1", Client: spoke}, "hub-1", "tenant-a", owned)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("delete Secret")))
}

func TestSyncGCRegistrySecretsListErrorSelected(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hub := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(spokeObjects(managedSpokeTenantNS())...).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*corev1.SecretList); ok {
					return fmt.Errorf("list secrets denied")
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
	s := &Syncer{
		Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("list Secrets")))
}

func TestSyncGCRegistrySecretsDeleteErrorDeselected(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()

	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	hubBase := newClient(t,
		kubeSystem("hub-1"),
		tenantNS("tenant-a", "ns-a"),
		hubImageRepository("comp-img-push"),
		push,
	)
	scheme := testScheme(t)
	spoke := fake.NewClientBuilder().WithScheme(scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if sec, ok := obj.(*corev1.Secret); ok && sec.Name == "old-push" {
					return fmt.Errorf("delete orphan denied")
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).WithObjects(spokeObjects()...).Build()

	s := &Syncer{
		Hub: hubBase, Spokes: []Spoke{{Name: "s1", Client: spoke}},
		Config: Config{HubID: "hub-1", Logger: logr.Discard()},
	}
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())

	// Inject an extra managed Secret after the selected sync so GC must delete it.
	orphan := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "old-push", Namespace: "tenant-a", UID: "spoke-orphan",
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       "hub-1",
				AnnotationSourceSecretUID: "old-sec",
			},
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	g.Expect(spoke.Create(ctx, orphan)).To(gomega.Succeed())

	// Deselect tenant; hub IR/Secret remain so push stays in keep-set, but
	// orphan managed Secret must be GC'd and that Delete fails.
	var hubNS corev1.Namespace
	g.Expect(hubBase.Get(ctx, types.NamespacedName{Name: "tenant-a"}, &hubNS)).To(gomega.Succeed())
	hubNS.Labels = nil
	g.Expect(hubBase.Update(ctx, &hubNS)).To(gomega.Succeed())

	err := s.Sync(ctx)
	g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("delete Secret")))
}

func TestSyncProvisionsRegistrySecretBeforeDispatch(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	push := registryDockerSecret("comp-img-push", "sec-a", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`),
	})
	other := registryDockerSecret("comp-other-push", "sec-b", push.Data)
	otherIR := hubImageRepository(other.Name)
	otherIR.Name = "other"
	pull := registryDockerSecret(ComponentsNamespacePullSecretName, "sec-pull", push.Data)
	queue := hubLQ("tenant-a", "pipelines-queue", "lq-a", "cluster-pipeline-queue", "None")
	hub := newClient(t, kubeSystem("hub-1"), tenantNS("tenant-a", "ns-a"),
		queue, hubImageRepository(push.Name), push, otherIR, other, pull)
	reject := true
	spoke := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(spokeObjects()...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				switch obj.(type) {
				case *corev1.Secret:
					if reject && obj.GetName() != pull.Name {
						return fmt.Errorf("registry Secret denied: %s", obj.GetName())
					}
				case *LocalQueue, *rbacv1.RoleBinding:
					var installed corev1.Secret
					g.Expect(c.Get(ctx, client.ObjectKeyFromObject(push), &installed)).To(gomega.Succeed(),
						"registry credentials must exist before creating %T", obj)
					g.Expect(installed.Data).To(gomega.Equal(push.Data))
				}
				return c.Create(ctx, obj, opts...)
			},
		}).Build()
	s := &Syncer{Hub: hub, Spokes: []Spoke{{Name: "s1", Client: spoke}}, Config: Config{Logger: logr.Discard()}}
	rbKey := client.ObjectKey{Namespace: push.Namespace, Name: MultiKueueWorkloadRoleBindingName}
	queueKey := client.ObjectKeyFromObject(queue)

	err := s.Sync(ctx)
	for _, name := range []string{push.Name, other.Name} {
		g.Expect(err).To(gomega.MatchError(gomega.ContainSubstring("registry Secret denied: " + name)))
	}
	// The shared pull Secret sorts after both denied push Secrets.
	var installedPull corev1.Secret
	g.Expect(spoke.Get(ctx, client.ObjectKeyFromObject(pull), &installedPull)).To(gomega.Succeed())
	g.Expect(installedPull.Data).To(gomega.Equal(pull.Data))
	g.Expect(spoke.Get(ctx, client.ObjectKey{Name: push.Namespace}, &corev1.Namespace{})).To(gomega.Succeed())
	g.Expect(apierrors.IsNotFound(spoke.Get(ctx, queueKey, &LocalQueue{}))).To(gomega.BeTrue())
	g.Expect(apierrors.IsNotFound(spoke.Get(ctx, rbKey, &rbacv1.RoleBinding{}))).To(gomega.BeTrue())

	reject = false
	g.Expect(s.Sync(ctx)).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, client.ObjectKeyFromObject(other), &corev1.Secret{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, queueKey, &LocalQueue{})).To(gomega.Succeed())
	g.Expect(spoke.Get(ctx, rbKey, &rbacv1.RoleBinding{})).To(gomega.Succeed())
}
