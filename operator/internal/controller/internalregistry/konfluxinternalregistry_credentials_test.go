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

package internalregistry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/crypto/bcrypt"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

var _ = Describe("Internal registry credential helpers", func() {
	It("builds a valid docker config JSON auth entry", func() {
		const registry = "registry-service.kind-registry"
		const user = "konflux"
		const pass = "test-password-123"

		s, err := buildDockerConfigJSON(registry, user, pass)
		Expect(err).NotTo(HaveOccurred())

		var parsed struct {
			Auths map[string]struct {
				Auth string `json:"auth"`
			} `json:"auths"`
		}
		Expect(json.Unmarshal([]byte(s), &parsed)).To(Succeed())
		entry, ok := parsed.Auths[registry]
		Expect(ok).To(BeTrue())
		decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(decoded)).To(Equal(user + ":" + pass))
	})

	It("generates URL-safe random secrets", func() {
		const n = 32
		s, err := generateRandomSecret(n)
		Expect(err).NotTo(HaveOccurred())
		// RawURLEncoding: ceil(32 * 8 / 6) = 43 chars without padding.
		Expect(len(s)).To(BeNumerically(">=", 40))
		Expect(strings.ContainsAny(s, "+/=")).To(BeFalse())
	})

	It("does not regenerate credential data when both secrets already exist and match", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())

		const existingPassword = "preset"
		hash, err := bcrypt.GenerateFromPassword([]byte(existingPassword), bcrypt.MinCost)
		Expect(err).NotTo(HaveOccurred())
		existingHtpasswd := []byte(fmt.Sprintf("%s:%s\n", RegistryAuthUsername, string(hash)))
		existingDockerStr, err := buildDockerConfigJSON(RegistryServiceHost, RegistryAuthUsername, existingPassword)
		Expect(err).NotTo(HaveOccurred())
		existingDocker := []byte(existingDockerStr)

		owner := &konfluxv1alpha1.KonfluxInternalRegistry{
			ObjectMeta: metav1.ObjectMeta{
				Name: CRName,
				UID:  types.UID("test-owner-uid"),
			},
		}
		htpasswd := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      HtpasswdSecretName,
				Namespace: RegistryNamespace,
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				"htpasswd": append([]byte(nil), existingHtpasswd...),
			},
		}
		docker := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      ClientCredentialsSecretName,
				Namespace: RegistryNamespace,
			},
			Type: corev1.SecretTypeDockerConfigJson,
			Data: map[string][]byte{
				corev1.DockerConfigJsonKey: append([]byte(nil), existingDocker...),
			},
		}

		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner, htpasswd, docker).Build()
		tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
			Owner:             owner,
			OwnerLabelKey:     constant.KonfluxOwnerLabel,
			ComponentLabelKey: constant.KonfluxComponentLabel,
			Component:         string(manifests.Registry),
			FieldManager:      FieldManager,
		})

		r := &KonfluxInternalRegistryReconciler{Client: cl, Scheme: scheme}
		Expect(r.ensureRegistryCredentials(ctx, tc)).To(Succeed())

		gotHtpasswd := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: HtpasswdSecretName, Namespace: RegistryNamespace}, gotHtpasswd)).To(Succeed())
		Expect(gotHtpasswd.Data["htpasswd"]).To(Equal(existingHtpasswd))

		gotDocker := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: ClientCredentialsSecretName, Namespace: RegistryNamespace}, gotDocker)).To(Succeed())
		Expect(gotDocker.Data[corev1.DockerConfigJsonKey]).To(Equal(existingDocker))
	})

	It("rotates both credentials when password and htpasswd hash do not match", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())

		hash, err := bcrypt.GenerateFromPassword([]byte("password-a"), bcrypt.MinCost)
		Expect(err).NotTo(HaveOccurred())
		existingHtpasswd := []byte(fmt.Sprintf("%s:%s\n", RegistryAuthUsername, string(hash)))
		existingDockerStr, err := buildDockerConfigJSON(RegistryServiceHost, RegistryAuthUsername, "password-b")
		Expect(err).NotTo(HaveOccurred())
		existingDocker := []byte(existingDockerStr)

		owner := &konfluxv1alpha1.KonfluxInternalRegistry{
			ObjectMeta: metav1.ObjectMeta{
				Name: CRName,
				UID:  types.UID("test-owner-uid"),
			},
		}
		htpasswd := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      HtpasswdSecretName,
				Namespace: RegistryNamespace,
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				"htpasswd": append([]byte(nil), existingHtpasswd...),
			},
		}
		docker := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      ClientCredentialsSecretName,
				Namespace: RegistryNamespace,
			},
			Type: corev1.SecretTypeDockerConfigJson,
			Data: map[string][]byte{
				corev1.DockerConfigJsonKey: append([]byte(nil), existingDocker...),
			},
		}

		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner, htpasswd, docker).Build()
		tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
			Owner:             owner,
			OwnerLabelKey:     constant.KonfluxOwnerLabel,
			ComponentLabelKey: constant.KonfluxComponentLabel,
			Component:         string(manifests.Registry),
			FieldManager:      FieldManager,
		})

		r := &KonfluxInternalRegistryReconciler{Client: cl, Scheme: scheme}
		Expect(r.ensureRegistryCredentials(ctx, tc)).To(Succeed())

		gotHtpasswd := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: HtpasswdSecretName, Namespace: RegistryNamespace}, gotHtpasswd)).To(Succeed())
		Expect(gotHtpasswd.Data["htpasswd"]).NotTo(Equal(existingHtpasswd))

		gotDocker := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: ClientCredentialsSecretName, Namespace: RegistryNamespace}, gotDocker)).To(Succeed())
		Expect(gotDocker.Data[corev1.DockerConfigJsonKey]).NotTo(Equal(existingDocker))

		dockerPassword, err := dockerConfigPassword(gotDocker)
		Expect(err).NotTo(HaveOccurred())
		Expect(htpasswdMatchesPassword(gotHtpasswd, dockerPassword)).To(BeTrue())
	})

	DescribeTable("rotates both credentials when existing secret data is malformed or invalid",
		func(tamper func(htpasswd, docker *corev1.Secret)) {
			ctx := context.Background()
			scheme := runtime.NewScheme()
			Expect(corev1.AddToScheme(scheme)).To(Succeed())
			Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())

			const basePassword = "preset"
			hash, err := bcrypt.GenerateFromPassword([]byte(basePassword), bcrypt.MinCost)
			Expect(err).NotTo(HaveOccurred())
			dockerStr, err := buildDockerConfigJSON(RegistryServiceHost, RegistryAuthUsername, basePassword)
			Expect(err).NotTo(HaveOccurred())

			owner := &konfluxv1alpha1.KonfluxInternalRegistry{
				ObjectMeta: metav1.ObjectMeta{
					Name: CRName,
					UID:  types.UID("test-owner-uid"),
				},
			}
			htpasswd := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      HtpasswdSecretName,
					Namespace: RegistryNamespace,
				},
				Type: corev1.SecretTypeOpaque,
				Data: map[string][]byte{
					"htpasswd": []byte(fmt.Sprintf("%s:%s\n", RegistryAuthUsername, string(hash))),
				},
			}
			docker := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      ClientCredentialsSecretName,
					Namespace: RegistryNamespace,
				},
				Type: corev1.SecretTypeDockerConfigJson,
				Data: map[string][]byte{
					corev1.DockerConfigJsonKey: []byte(dockerStr),
				},
			}

			tamper(htpasswd, docker)
			seededHtpasswd := append([]byte(nil), htpasswd.Data["htpasswd"]...)
			seededDocker := append([]byte(nil), docker.Data[corev1.DockerConfigJsonKey]...)

			cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner, htpasswd, docker).Build()
			tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
				Owner:             owner,
				OwnerLabelKey:     constant.KonfluxOwnerLabel,
				ComponentLabelKey: constant.KonfluxComponentLabel,
				Component:         string(manifests.Registry),
				FieldManager:      FieldManager,
			})

			r := &KonfluxInternalRegistryReconciler{Client: cl, Scheme: scheme}
			Expect(r.ensureRegistryCredentials(ctx, tc)).To(Succeed())

			gotHtpasswd := &corev1.Secret{}
			Expect(cl.Get(ctx, types.NamespacedName{Name: HtpasswdSecretName, Namespace: RegistryNamespace}, gotHtpasswd)).To(Succeed())
			Expect(gotHtpasswd.Data["htpasswd"]).NotTo(Equal(seededHtpasswd))

			gotDocker := &corev1.Secret{}
			Expect(cl.Get(ctx, types.NamespacedName{Name: ClientCredentialsSecretName, Namespace: RegistryNamespace}, gotDocker)).To(Succeed())
			Expect(gotDocker.Data[corev1.DockerConfigJsonKey]).NotTo(Equal(seededDocker))

			dockerPassword, err := dockerConfigPassword(gotDocker)
			Expect(err).NotTo(HaveOccurred())
			Expect(htpasswdMatchesPassword(gotHtpasswd, dockerPassword)).To(BeTrue())
		},
		Entry("malformed .dockerconfigjson", func(_, docker *corev1.Secret) {
			docker.Data[corev1.DockerConfigJsonKey] = []byte("{not-json")
		}),
		Entry("wrong registry host in .dockerconfigjson", func(_, docker *corev1.Secret) {
			cfg, err := buildDockerConfigJSON("other-registry.example.com", RegistryAuthUsername, "preset")
			Expect(err).NotTo(HaveOccurred())
			docker.Data[corev1.DockerConfigJsonKey] = []byte(cfg)
		}),
		Entry("invalid base64 auth in .dockerconfigjson", func(_, docker *corev1.Secret) {
			docker.Data[corev1.DockerConfigJsonKey] = []byte(
				fmt.Sprintf(`{"auths":{%q:{"auth":"!!!not-base64!!!"}}}`, RegistryServiceHost),
			)
		}),
		Entry("missing colon in decoded docker auth", func(_, docker *corev1.Secret) {
			auth := base64.StdEncoding.EncodeToString([]byte(RegistryAuthUsername))
			docker.Data[corev1.DockerConfigJsonKey] = []byte(
				fmt.Sprintf(`{"auths":{%q:{"auth":%q}}}`, RegistryServiceHost, auth),
			)
		}),
		Entry("wrong username in .dockerconfigjson", func(_, docker *corev1.Secret) {
			cfg, err := buildDockerConfigJSON(RegistryServiceHost, "wrong-user", "preset")
			Expect(err).NotTo(HaveOccurred())
			docker.Data[corev1.DockerConfigJsonKey] = []byte(cfg)
		}),
		Entry("empty password in .dockerconfigjson", func(htpasswd, docker *corev1.Secret) {
			emptyHash, err := bcrypt.GenerateFromPassword([]byte(""), bcrypt.MinCost)
			Expect(err).NotTo(HaveOccurred())
			htpasswd.Data["htpasswd"] = []byte(fmt.Sprintf("%s:%s\n", RegistryAuthUsername, string(emptyHash)))

			cfg, err := buildDockerConfigJSON(RegistryServiceHost, RegistryAuthUsername, "")
			Expect(err).NotTo(HaveOccurred())
			docker.Data[corev1.DockerConfigJsonKey] = []byte(cfg)
		}),
		Entry("malformed htpasswd without colon", func(htpasswd, _ *corev1.Secret) {
			htpasswd.Data["htpasswd"] = []byte("not-an-htpasswd-entry\n")
		}),
		Entry("invalid bcrypt hash in htpasswd", func(htpasswd, _ *corev1.Secret) {
			htpasswd.Data["htpasswd"] = []byte(fmt.Sprintf("%s:$2y$05$already.present.hash\n", RegistryAuthUsername))
		}),
		Entry("wrong username in htpasswd", func(htpasswd, _ *corev1.Secret) {
			_, hash, ok := strings.Cut(string(htpasswd.Data["htpasswd"]), ":")
			Expect(ok).To(BeTrue())
			htpasswd.Data["htpasswd"] = []byte("wrong-user:" + hash)
		}),
		Entry("leading whitespace before username in htpasswd", func(htpasswd, _ *corev1.Secret) {
			htpasswd.Data["htpasswd"] = append([]byte(" "), htpasswd.Data["htpasswd"]...)
		}),
		Entry("extra line appended to htpasswd", func(htpasswd, _ *corev1.Secret) {
			htpasswd.Data["htpasswd"] = append(htpasswd.Data["htpasswd"], []byte("extra:$2a$04$extra\n")...)
		}),
	)

	It("self-heals after a partial write failure updates only zot-htpasswd", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())

		oldDockerStr, err := buildDockerConfigJSON(RegistryServiceHost, RegistryAuthUsername, "old-password")
		Expect(err).NotTo(HaveOccurred())
		oldDocker := []byte(oldDockerStr)

		owner := &konfluxv1alpha1.KonfluxInternalRegistry{
			ObjectMeta: metav1.ObjectMeta{
				Name: CRName,
				UID:  types.UID("test-owner-uid"),
			},
		}
		docker := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      ClientCredentialsSecretName,
				Namespace: RegistryNamespace,
			},
			Type: corev1.SecretTypeDockerConfigJson,
			Data: map[string][]byte{
				corev1.DockerConfigJsonKey: append([]byte(nil), oldDocker...),
			},
		}

		failClientAuthUpdate := true
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner, docker).WithInterceptorFuncs(interceptor.Funcs{
			Update: func(cctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if failClientAuthUpdate && obj.GetNamespace() == RegistryNamespace && obj.GetName() == ClientCredentialsSecretName {
					failClientAuthUpdate = false
					return apierrors.NewInternalError(fmt.Errorf("simulated update failure"))
				}
				return c.Update(cctx, obj, opts...)
			},
		}).Build()

		newTrackingClient := func() *tracking.Client {
			return tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
				Owner:             owner,
				OwnerLabelKey:     constant.KonfluxOwnerLabel,
				ComponentLabelKey: constant.KonfluxComponentLabel,
				Component:         string(manifests.Registry),
				FieldManager:      FieldManager,
			})
		}

		r := &KonfluxInternalRegistryReconciler{Client: cl, Scheme: scheme}

		// First reconcile creates zot-htpasswd with a new hash, then fails updating internal-registry-client-auth.
		err = r.ensureRegistryCredentials(ctx, newTrackingClient())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(ClientCredentialsSecretName))

		partialHtpasswd := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: HtpasswdSecretName, Namespace: RegistryNamespace}, partialHtpasswd)).To(Succeed())
		Expect(partialHtpasswd.Data["htpasswd"]).NotTo(BeEmpty())

		partialDocker := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: ClientCredentialsSecretName, Namespace: RegistryNamespace}, partialDocker)).To(Succeed())
		Expect(partialDocker.Data[corev1.DockerConfigJsonKey]).To(Equal(oldDocker))
		Expect(registryCredentialsMatch(partialHtpasswd, partialDocker)).To(BeFalse())

		// Second reconcile sees both secrets populated but mismatched, and rotates both so they match.
		Expect(r.ensureRegistryCredentials(ctx, newTrackingClient())).To(Succeed())

		healedHtpasswd := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: HtpasswdSecretName, Namespace: RegistryNamespace}, healedHtpasswd)).To(Succeed())
		Expect(healedHtpasswd.Data["htpasswd"]).NotTo(Equal(partialHtpasswd.Data["htpasswd"]))

		healedDocker := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: ClientCredentialsSecretName, Namespace: RegistryNamespace}, healedDocker)).To(Succeed())
		Expect(healedDocker.Data[corev1.DockerConfigJsonKey]).NotTo(Equal(oldDocker))

		dockerPassword, err := dockerConfigPassword(healedDocker)
		Expect(err).NotTo(HaveOccurred())
		Expect(htpasswdMatchesPassword(healedHtpasswd, dockerPassword)).To(BeTrue())
	})

	It("rotates both credentials when one secret is missing", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())

		existingHtpasswd := []byte("konflux:$2y$05$already.present.hash\n")

		owner := &konfluxv1alpha1.KonfluxInternalRegistry{
			ObjectMeta: metav1.ObjectMeta{
				Name: CRName,
				UID:  types.UID("test-owner-uid"),
			},
		}
		htpasswd := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      HtpasswdSecretName,
				Namespace: RegistryNamespace,
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				"htpasswd": append([]byte(nil), existingHtpasswd...),
			},
		}

		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner, htpasswd).Build()
		tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
			Owner:             owner,
			OwnerLabelKey:     constant.KonfluxOwnerLabel,
			ComponentLabelKey: constant.KonfluxComponentLabel,
			Component:         string(manifests.Registry),
			FieldManager:      FieldManager,
		})

		r := &KonfluxInternalRegistryReconciler{Client: cl, Scheme: scheme}
		Expect(r.ensureRegistryCredentials(ctx, tc)).To(Succeed())

		gotHtpasswd := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: HtpasswdSecretName, Namespace: RegistryNamespace}, gotHtpasswd)).To(Succeed())
		Expect(gotHtpasswd.Data["htpasswd"]).NotTo(Equal(existingHtpasswd))

		gotDocker := &corev1.Secret{}
		Expect(cl.Get(ctx, types.NamespacedName{Name: ClientCredentialsSecretName, Namespace: RegistryNamespace}, gotDocker)).To(Succeed())
		Expect(gotDocker.Type).To(Equal(corev1.SecretTypeDockerConfigJson))
		dockerPassword, err := dockerConfigPassword(gotDocker)
		Expect(err).NotTo(HaveOccurred())
		Expect(htpasswdMatchesPassword(gotHtpasswd, dockerPassword)).To(BeTrue())
	})

	It("returns an error when reading the htpasswd secret fails with a non-NotFound error", func() {
		ctx := context.Background()
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		Expect(konfluxv1alpha1.AddToScheme(scheme)).To(Succeed())

		owner := &konfluxv1alpha1.KonfluxInternalRegistry{
			ObjectMeta: metav1.ObjectMeta{
				Name: CRName,
				UID:  types.UID("test-owner-uid"),
			},
		}
		cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(cctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if key.Namespace == RegistryNamespace && key.Name == HtpasswdSecretName {
					return apierrors.NewTimeoutError("apiserver", 0)
				}
				return c.Get(cctx, key, obj, opts...)
			},
		}).Build()
		tc := tracking.NewClientWithOwnership(cl, tracking.OwnershipConfig{
			Owner:             owner,
			OwnerLabelKey:     constant.KonfluxOwnerLabel,
			ComponentLabelKey: constant.KonfluxComponentLabel,
			Component:         string(manifests.Registry),
			FieldManager:      FieldManager,
		})
		r := &KonfluxInternalRegistryReconciler{Client: cl, Scheme: scheme}

		err := r.ensureRegistryCredentials(ctx, tc)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(HtpasswdSecretName))
	})

	It("extracts secret data from Data or StringData", func() {
		data, ok := secretData(nil, "key")
		Expect(ok).To(BeFalse())
		Expect(data).To(BeNil())

		empty := &corev1.Secret{}
		data, ok = secretData(empty, "key")
		Expect(ok).To(BeFalse())
		Expect(data).To(BeNil())

		withData := &corev1.Secret{Data: map[string][]byte{"key": []byte("value")}}
		data, ok = secretData(withData, "key")
		Expect(ok).To(BeTrue())
		Expect(data).To(Equal([]byte("value")))

		withStringData := &corev1.Secret{StringData: map[string]string{"key": "value"}}
		data, ok = secretData(withStringData, "key")
		Expect(ok).To(BeTrue())
		Expect(data).To(Equal([]byte("value")))

		withEmptyDataAndStringData := &corev1.Secret{
			Data:       map[string][]byte{"key": {}},
			StringData: map[string]string{"key": "fallback"},
		}
		data, ok = secretData(withEmptyDataAndStringData, "key")
		Expect(ok).To(BeTrue())
		Expect(data).To(Equal([]byte("fallback")))
	})

	It("matches valid credentials stored in StringData and tolerates standard line endings", func() {
		const pass = "string-data-pass"
		hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.MinCost)
		Expect(err).NotTo(HaveOccurred())
		dockerCfg, err := buildDockerConfigJSON(RegistryServiceHost, RegistryAuthUsername, pass)
		Expect(err).NotTo(HaveOccurred())

		dockerSecret := &corev1.Secret{
			StringData: map[string]string{
				corev1.DockerConfigJsonKey: dockerCfg,
			},
		}

		for _, suffix := range []string{"", "\n", "\r\n"} {
			htpasswdSecret := &corev1.Secret{
				StringData: map[string]string{
					"htpasswd": fmt.Sprintf("%s:%s%s", RegistryAuthUsername, string(hash), suffix),
				},
			}
			Expect(registryCredentialsMatch(htpasswdSecret, dockerSecret)).To(BeTrue())
		}

		Expect(registryCredentialsMatch(nil, dockerSecret)).To(BeFalse())
		Expect(registryCredentialsMatch(&corev1.Secret{}, nil)).To(BeFalse())
	})
})

func dockerConfigPassword(secret *corev1.Secret) (string, error) {
	raw := secret.Data[corev1.DockerConfigJsonKey]
	if len(raw) == 0 {
		return "", fmt.Errorf("missing %s data", corev1.DockerConfigJsonKey)
	}
	var parsed dockerAuthConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	entry, ok := parsed.Auths[RegistryServiceHost]
	if !ok {
		return "", fmt.Errorf("missing auth entry for %s", RegistryServiceHost)
	}
	decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
	if err != nil {
		return "", err
	}
	parts := strings.SplitN(string(decoded), ":", 2)
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid docker auth entry")
	}
	if parts[0] != RegistryAuthUsername {
		return "", fmt.Errorf("unexpected username %q", parts[0])
	}
	return parts[1], nil
}

func htpasswdMatchesPassword(secret *corev1.Secret, password string) bool {
	raw := string(secret.Data["htpasswd"])
	line := strings.TrimRight(raw, "\r\n")
	if strings.ContainsAny(line, "\r\n") {
		return false
	}
	parts := strings.SplitN(line, ":", 2)
	if len(parts) != 2 || parts[0] != RegistryAuthUsername {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(parts[1]), []byte(password)) == nil
}
