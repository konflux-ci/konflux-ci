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
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// Envtest coverage for registry Secret replacement. Fake clients do not enforce
// Secret type or data immutability. This file
// exercises replaceSpokeSecret against a real API server (Qodo #1 on #10853).

const registryEnvtestNamespace = "tenant-registry-envtest"

var (
	registryEnvOnce   sync.Once
	registryEnv       *envtest.Environment
	registryEnvClient client.Client
	registryEnvErr    error
)

// TestMain only stops envtest if a test started it. Startup stays lazy so
// fake-client unit tests do not require envtest binaries.
func TestMain(m *testing.M) {
	code := m.Run()
	if registryEnv != nil {
		_ = registryEnv.Stop()
	}
	os.Exit(code)
}

func getRegistryEnvtestClient(t *testing.T) client.Client {
	t.Helper()
	registryEnvOnce.Do(func() {
		scheme := runtime.NewScheme()
		if err := corev1.AddToScheme(scheme); err != nil {
			registryEnvErr = fmt.Errorf("scheme: %w", err)
			return
		}
		if err := AddToScheme(scheme); err != nil {
			registryEnvErr = fmt.Errorf("scheme tenantsync: %w", err)
			return
		}

		testEnv := &envtest.Environment{}
		// Inline binary lookup: do not import internal/controller/testutil
		// (it imports tenantsync → import cycle in tests).
		if binDir := firstEnvTestBinaryDir("../.."); binDir != "" {
			testEnv.BinaryAssetsDirectory = binDir
		}

		cfg, err := testEnv.Start()
		if err != nil {
			registryEnvErr = fmt.Errorf("start envtest: %w", err)
			return
		}

		c, err := client.New(cfg, client.Options{Scheme: scheme})
		if err != nil {
			_ = testEnv.Stop()
			registryEnvErr = fmt.Errorf("client: %w", err)
			return
		}
		registryEnv = testEnv
		registryEnvClient = c
	})
	if registryEnvErr != nil {
		t.Fatalf("%v", registryEnvErr)
	}
	return registryEnvClient
}

// firstEnvTestBinaryDir returns operator/bin/k8s/<version> when present (same
// layout as make setup-envtest / testutil.GetFirstFoundEnvTestBinaryDir).
func firstEnvTestBinaryDir(operatorRoot string) string {
	binPath := filepath.Join(operatorRoot, "bin", "k8s")
	entries, err := os.ReadDir(binPath)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return filepath.Join(binPath, entry.Name())
		}
	}
	return ""
}

func ensureRegistryEnvtestNamespace(t *testing.T, c client.Client) {
	t.Helper()
	g := gomega.NewWithT(t)
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: registryEnvtestNamespace}}
	err := c.Create(ctx, ns)
	if err != nil && !apierrors.IsAlreadyExists(err) {
		g.Expect(err).NotTo(gomega.HaveOccurred())
	}
}

// TestEnsureSpokeSecretReplacesTypeAgainstAPIServer proves the Opaque →
// dockerconfigjson replace path against a real API server (type is immutable;
// patching Type fails, so ensureSpokeSecret must delete-wait-create).
//
// Calls ensureSpokeSecret directly: full Sync GC also Lists LocalQueues, which
// need the Kueue CRD installed in envtest. Fake-client tests cover Sync wiring;
// this file covers API immutability for the replace branch.
func TestEnsureSpokeSecretReplacesTypeAgainstAPIServer(t *testing.T) {
	const hubID = "hub-envtest-1"
	const newSecUID = "sec-docker-new"
	for _, tc := range []struct{ name, owner, sourceUID string }{
		{"changed source UID", hubID, "sec-opaque-old"},
		{"matching source UID", hubID, newSecUID},
		{"foreign ownership", "other-hub", newSecUID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			ctx := context.Background()
			spoke := getRegistryEnvtestClient(t)
			ensureRegistryEnvtestNamespace(t, spoke)

			const secretName = "comp-img-push"

			hubSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: registryEnvtestNamespace,
					UID:       types.UID(newSecUID),
					Labels: map[string]string{
						ImageControllerInternalSecretLabel: "true",
					},
				},
				Type: corev1.SecretTypeDockerConfigJson,
				Data: map[string][]byte{
					corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"recreated"}}}`),
				},
			}

			// Managed Opaque spoke Secret (same name) forces type-mismatch replace.
			opaque := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: registryEnvtestNamespace,
					Annotations: map[string]string{
						AnnotationManagedBy:       ManagedByValue,
						AnnotationSourceHub:       tc.owner,
						AnnotationSourceSecretUID: tc.sourceUID,
					},
					Labels: map[string]string{ImageControllerInternalSecretLabel: "true"},
				},
				Type: corev1.SecretTypeOpaque,
				Data: map[string][]byte{
					corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`),
				},
			}

			// Clean leftover Secrets from a previous run in the shared namespace.
			_ = spoke.Delete(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: registryEnvtestNamespace},
			})
			g.Expect(spoke.Create(ctx, opaque)).To(gomega.Succeed())
			t.Cleanup(func() {
				_ = spoke.Delete(context.Background(), &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: registryEnvtestNamespace},
				})
			})

			// Sanity: real API rejects Type mutation (why replace exists).
			var liveOpaque corev1.Secret
			g.Expect(spoke.Get(ctx, types.NamespacedName{
				Name: secretName, Namespace: registryEnvtestNamespace,
			}, &liveOpaque)).To(gomega.Succeed())
			patched := liveOpaque.DeepCopy()
			patched.Type = corev1.SecretTypeDockerConfigJson
			err := spoke.Patch(ctx, patched, client.MergeFrom(&liveOpaque))
			g.Expect(err).To(gomega.HaveOccurred(), "API server must reject Secret type mutation")

			s := &Syncer{Config: Config{Logger: logr.Discard()}}
			reconcile := func() corev1.Secret {
				t.Helper()
				g.Expect(s.ensureSpokeSecret(ctx, logr.Discard(),
					Spoke{Name: "envtest-spoke", Client: spoke},
					hubID, registryEnvtestNamespace, hubSecret)).To(gomega.Succeed())
				var got corev1.Secret
				g.Expect(spoke.Get(ctx, client.ObjectKeyFromObject(opaque), &got)).To(gomega.Succeed())
				return got
			}
			got := reconcile()
			if tc.owner != hubID {
				g.Expect(got.UID).To(gomega.Equal(liveOpaque.UID))
				g.Expect(got.ResourceVersion).To(gomega.Equal(liveOpaque.ResourceVersion))
				return
			}
			g.Expect(got.Annotations[AnnotationSourceHub]).To(gomega.Equal(hubID))
			g.Expect(got.Type).To(gomega.Equal(corev1.SecretTypeDockerConfigJson))
			g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal(newSecUID))
			g.Expect(got.Annotations[AnnotationManagedBy]).To(gomega.Equal(ManagedByValue))
			g.Expect(got.Data[corev1.DockerConfigJsonKey]).To(gomega.Equal(
				[]byte(`{"auths":{"quay.io":{"auth":"recreated"}}}`)))
			g.Expect(got.UID).NotTo(gomega.Equal(liveOpaque.UID),
				"type replace must recreate the Secret object")
			g.Expect(reconcile().UID).To(gomega.Equal(got.UID), "second sync must reuse the replacement")
		})
	}
}

func TestEnsureSpokeSecretReplacesImmutableSecretAgainstAPIServer(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx := context.Background()
	c := getRegistryEnvtestClient(t)
	ensureRegistryEnvtestNamespace(t, c)

	const hubID = "hub-envtest-immutable"
	hub := registryDockerSecret("immutable-push", "old-uid", map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"old"}}}`),
	})
	hub.Namespace = registryEnvtestNamespace
	old := desiredSpokeSecret(hubID, hub.Namespace, hub)
	immutable := true
	old.Immutable = &immutable
	g.Expect(c.Create(ctx, old)).To(gomega.Succeed())
	key := client.ObjectKeyFromObject(old)
	t.Cleanup(func() {
		_ = c.Delete(context.Background(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
		})
	})

	// Keep the type unchanged so only immutable data forces replacement.
	hub.UID = "new-uid"
	hub.Data = map[string][]byte{
		corev1.DockerConfigJsonKey: []byte(`{"auths":{"quay.io":{"auth":"new"}}}`),
	}
	patch := old.DeepCopy()
	patch.Data = hub.Data
	err := c.Patch(ctx, patch, client.MergeFrom(old))
	g.Expect(apierrors.IsInvalid(err)).To(gomega.BeTrue(), "expected immutable data rejection, got %v", err)

	s := &Syncer{Config: Config{Logger: logr.Discard()}}
	spoke := Spoke{Name: "envtest-spoke", Client: c}
	reconcile := func() types.UID {
		t.Helper()
		g.Expect(s.ensureSpokeSecret(ctx, logr.Discard(), spoke, hubID, hub.Namespace, hub)).To(gomega.Succeed())
		var got corev1.Secret
		g.Expect(c.Get(ctx, key, &got)).To(gomega.Succeed())
		g.Expect(got.Type).To(gomega.Equal(corev1.SecretTypeDockerConfigJson))
		g.Expect(got.Data).To(gomega.Equal(hub.Data))
		g.Expect(got.Annotations[AnnotationSourceSecretUID]).To(gomega.Equal(string(hub.UID)))
		g.Expect(got.Immutable == nil || !*got.Immutable).To(gomega.BeTrue())
		return got.UID
	}

	replacementUID := reconcile()
	g.Expect(replacementUID).NotTo(gomega.Equal(old.UID))
	g.Expect(reconcile()).To(gomega.Equal(replacementUID), "second sync must reuse the replacement")
}
