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
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	"golang.org/x/crypto/bcrypt"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/predicate"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// CRName is the singleton name for the KonfluxInternalRegistry CR.
	CRName = "konflux-internal-registry"
	// RegistryNamespace is the namespace where internal registry resources are deployed.
	RegistryNamespace = "kind-registry"
	// HtpasswdSecretName stores the htpasswd file used by Zot.
	HtpasswdSecretName = "zot-htpasswd" //nolint:gosec // secret name, not a credential
	// ClientCredentialsSecretName stores docker auth config for clients that push to the registry.
	ClientCredentialsSecretName = "internal-registry-client-auth"
	// RegistryServiceHost is the in-cluster host name for the internal registry service.
	RegistryServiceHost = "registry-service.kind-registry"
	// RegistryAuthUsername is the generated username for internal registry basic auth.
	RegistryAuthUsername = "konflux"
	// FieldManager is the field manager identifier for server-side apply.
	FieldManager = "konflux-internal-registry-controller"
	// crKind is used in error messages to identify this CR type.
	crKind = "KonfluxInternalRegistry"
)

// InternalRegistryCleanupGVKs defines which resource types should be cleaned up when they are
// no longer part of the desired state.
var InternalRegistryCleanupGVKs = []schema.GroupVersionKind{
	{Group: "", Version: "v1", Kind: "Secret"},
}

// InternalRegistryClusterScopedAllowList restricts which cluster-scoped resources can be deleted
// during orphan cleanup. This is a security measure to prevent attackers from
// triggering deletion of arbitrary cluster resources by adding the owner label.
// This controller currently has no cluster-scoped resources that require orphan cleanup,
// so no allow list is needed.
var InternalRegistryClusterScopedAllowList tracking.ClusterScopedAllowList = nil

// KonfluxInternalRegistryReconciler reconciles a KonfluxInternalRegistry object
type KonfluxInternalRegistryReconciler struct {
	client.Client
	Scheme      *runtime.Scheme
	ObjectStore *manifests.ObjectStore
}

// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxinternalregistries,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxinternalregistries/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxinternalregistries/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;patch;delete

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *KonfluxInternalRegistryReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// Fetch the KonfluxInternalRegistry instance
	registry := &konfluxv1alpha1.KonfluxInternalRegistry{}
	if err := r.Get(ctx, req.NamespacedName, registry); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("Reconciling KonfluxInternalRegistry", "name", registry.Name)

	// Create error handler for consistent error reporting
	errHandler := condition.NewReconcileErrorHandler(log, r.Status(), registry, crKind)

	// Create a tracking client with ownership config for this reconcile.
	// Resources applied through this client are automatically tracked and owned.
	// At the end of a successful reconcile, orphaned resources are cleaned up.
	tc := tracking.NewClientWithOwnership(r.Client, tracking.OwnershipConfig{
		Owner:             registry,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.Registry),
		FieldManager:      FieldManager,
	})

	// Apply manifests (if CR exists, it's enabled)
	if err := r.applyManifests(ctx, tc); err != nil {
		return errHandler.HandleApplyError(ctx, err)
	}

	if err := r.ensureRegistryCredentials(ctx, tc); err != nil {
		return errHandler.HandleApplyError(ctx, err)
	}

	// Cleanup orphaned resources - delete any resources with our owner label
	// that weren't applied during this reconcile. This handles the case where
	// enabled changes from true to false (resources are automatically deleted).
	if err := tc.CleanupOrphans(ctx, constant.KonfluxOwnerLabel, registry.Name, InternalRegistryCleanupGVKs,
		tracking.WithClusterScopedAllowList(InternalRegistryClusterScopedAllowList)); err != nil {
		return errHandler.HandleCleanupError(ctx, err)
	}

	// Check the status of owned deployments and update KonfluxInternalRegistry status
	if err := condition.UpdateComponentStatuses(ctx, r.Client, registry); err != nil {
		return errHandler.HandleStatusUpdateError(ctx, err)
	}

	// Update status
	if err := r.Status().Update(ctx, registry); err != nil {
		log.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	log.Info("Successfully reconciled KonfluxInternalRegistry")
	return ctrl.Result{}, nil
}

// applyManifests loads and applies all embedded manifests to the cluster using the tracking client.
// Manifests are parsed once and cached; deep copies are used during reconciliation.
func (r *KonfluxInternalRegistryReconciler) applyManifests(ctx context.Context, tc *tracking.Client) error {
	objects, err := r.ObjectStore.GetForComponent(manifests.Registry)
	if err != nil {
		return fmt.Errorf("failed to get parsed manifests for Registry: %w", err)
	}

	for _, obj := range objects {
		if err := tc.ApplyOwned(ctx, obj); err != nil {
			return fmt.Errorf("failed to apply object %s/%s (%s) from %s: %w",
				obj.GetNamespace(), obj.GetName(), tracking.GetKind(obj), manifests.Registry, err)
		}
	}
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *KonfluxInternalRegistryReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&konfluxv1alpha1.KonfluxInternalRegistry{}).
		Named("konfluxinternalregistry").
		Owns(&appsv1.Deployment{}, builder.WithPredicates(predicate.DeploymentReadinessPredicate)).
		Owns(&corev1.Service{}).
		Owns(&corev1.Namespace{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.Secret{}).
		Owns(&certmanagerv1.Certificate{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Complete(r)
}

// ensureRegistryCredentials keeps Zot htpasswd credentials and the client dockerconfig
// secret in sync. If either side is missing, invalid, or out of sync, both are rotated together.
func (r *KonfluxInternalRegistryReconciler) ensureRegistryCredentials(ctx context.Context, tc *tracking.Client) error {
	htpasswd := &corev1.Secret{}
	htpasswd.SetName(HtpasswdSecretName)
	htpasswd.SetNamespace(RegistryNamespace)
	if err := tc.Get(ctx, client.ObjectKeyFromObject(htpasswd), htpasswd); err != nil && client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("get %s: %w", HtpasswdSecretName, err)
	}

	registryAuthSecret := &corev1.Secret{}
	registryAuthSecret.SetName(ClientCredentialsSecretName)
	registryAuthSecret.SetNamespace(RegistryNamespace)
	if err := tc.Get(ctx, client.ObjectKeyFromObject(registryAuthSecret), registryAuthSecret); err != nil && client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("get %s: %w", ClientCredentialsSecretName, err)
	}

	// Keep credentials unchanged only when both secrets exist and their credentials match.
	// If either side is missing, malformed, or out of sync, rotate both together.
	rotateCredentials := !registryCredentialsMatch(htpasswd, registryAuthSecret)

	password := ""
	if rotateCredentials {
		var err error
		password, err = generateRandomSecret(24)
		if err != nil {
			return err
		}
	}

	_, err := tc.CreateOrUpdate(ctx, htpasswd, func() error {
		if err := tc.SetOwnership(htpasswd); err != nil {
			return err
		}
		if htpasswd.Type == "" {
			htpasswd.Type = corev1.SecretTypeOpaque
		}
		if htpasswd.StringData == nil {
			htpasswd.StringData = map[string]string{}
		}
		if htpasswd.Data == nil {
			htpasswd.Data = map[string][]byte{}
		}

		if rotateCredentials {
			hash, hashErr := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
			if hashErr != nil {
				return fmt.Errorf("generate htpasswd hash: %w", hashErr)
			}
			htpasswd.Data["htpasswd"] = []byte(fmt.Sprintf("%s:%s\n", RegistryAuthUsername, string(hash)))
			delete(htpasswd.StringData, "htpasswd")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("ensure %s: %w", HtpasswdSecretName, err)
	}

	_, err = tc.CreateOrUpdate(ctx, registryAuthSecret, func() error {
		if err := tc.SetOwnership(registryAuthSecret); err != nil {
			return err
		}
		if registryAuthSecret.Type == "" {
			registryAuthSecret.Type = corev1.SecretTypeDockerConfigJson
		}
		if registryAuthSecret.StringData == nil {
			registryAuthSecret.StringData = map[string]string{}
		}
		if registryAuthSecret.Data == nil {
			registryAuthSecret.Data = map[string][]byte{}
		}

		if rotateCredentials {
			dockerConfigJSON, buildErr := buildDockerConfigJSON(RegistryServiceHost, RegistryAuthUsername, password)
			if buildErr != nil {
				return buildErr
			}
			registryAuthSecret.Data[corev1.DockerConfigJsonKey] = []byte(dockerConfigJSON)
			delete(registryAuthSecret.StringData, corev1.DockerConfigJsonKey)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("ensure %s: %w", ClientCredentialsSecretName, err)
	}

	return nil
}

type dockerAuthEntry struct {
	Auth string `json:"auth"`
}

type dockerAuthConfig struct {
	Auths map[string]dockerAuthEntry `json:"auths"`
}

// secretData returns the non-empty value for key from secret.Data or secret.StringData.
func secretData(secret *corev1.Secret, key string) ([]byte, bool) {
	if secret == nil {
		return nil, false
	}
	if data := secret.Data[key]; len(data) > 0 {
		return data, true
	}
	if strData := secret.StringData[key]; strData != "" {
		return []byte(strData), true
	}
	return nil, false
}

// registryCredentialsMatch reports whether htpasswd and registryAuthSecret both contain
// valid credentials for RegistryServiceHost and RegistryAuthUsername whose password
// matches the bcrypt hash stored in htpasswd.
func registryCredentialsMatch(htpasswd, registryAuthSecret *corev1.Secret) bool {
	htpasswdRaw, ok := secretData(htpasswd, "htpasswd")
	if !ok {
		return false
	}
	dockerConfigRaw, ok := secretData(registryAuthSecret, corev1.DockerConfigJsonKey)
	if !ok {
		return false
	}

	var cfg dockerAuthConfig
	if err := json.Unmarshal(dockerConfigRaw, &cfg); err != nil {
		return false
	}
	entry, ok := cfg.Auths[RegistryServiceHost]
	if !ok || entry.Auth == "" {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
	if err != nil {
		return false
	}
	dockerUser, password, ok := strings.Cut(string(decoded), ":")
	if !ok || dockerUser != RegistryAuthUsername || password == "" {
		return false
	}

	line := strings.TrimRight(string(htpasswdRaw), "\r\n")
	// Reject multi-line htpasswd payloads; bcrypt.CompareHashAndPassword ignores
	// trailing bytes beyond the 60-byte hash and would otherwise accept extra entries.
	if strings.ContainsAny(line, "\r\n") {
		return false
	}
	htpasswdUser, hash, ok := strings.Cut(line, ":")
	if !ok || htpasswdUser != RegistryAuthUsername || hash == "" {
		return false
	}

	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// generateRandomSecret returns a URL-safe random string derived from the requested
// number of random bytes.
func generateRandomSecret(length int) (string, error) {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// buildDockerConfigJSON builds a docker config payload with a single auth entry
// for the provided registry host.
func buildDockerConfigJSON(registry, username, password string) (string, error) {
	auth := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%s:%s", username, password)))
	cfg := dockerAuthConfig{
		Auths: map[string]dockerAuthEntry{
			registry: {Auth: auth},
		},
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("marshal docker auth config: %w", err)
	}
	return string(data), nil
}
