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
	"errors"
	"fmt"
	"sort"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// resolveHubRegistrySecrets returns hub Secrets required by dispatched
// MultiKueue builds (#10842): names from ImageRepository
// status.credentials.push-secret, plus components-namespace-pull when any
// ImageRepository is present. Each Secret must be dockerconfigjson with an
// Image Controller internal label. Unreferenced Secrets (including labeled
// pull-only credentials and pac-gitauth) are skipped.
//
// A missing or ineligible ImageRepository push-secret is reported so the sync
// path can defer LocalQueue/RoleBinding until a usable credential exists,
// while GC keep-sets can omit that name and delete the spoke copy.
// components-namespace-pull NotFound or ineligible stays a soft skip (always
// nominated when any IR exists; may lag). Unlabelled / non-dockerconfig
// Secrets are never copied.
func (s *Syncer) resolveHubRegistrySecrets(
	ctx context.Context,
	log logr.Logger,
	namespace string,
) ([]corev1.Secret, error) {
	out, missingPush, ineligiblePush, err := s.collectHubRegistrySecrets(ctx, log, namespace)
	if err != nil {
		return nil, err
	}
	if len(missingPush) > 0 {
		return nil, fmt.Errorf("referenced registry Secret %s/%s not found on hub yet",
			namespace, missingPush[0])
	}
	if len(ineligiblePush) > 0 {
		return nil, fmt.Errorf("referenced registry Secret %s/%s is not an Image Controller dockerconfig",
			namespace, ineligiblePush[0])
	}
	return out, nil
}

// resolveHubRegistrySecretsForGC lists hub registry Secrets for orphan keep-sets.
// Missing or ineligible push Secrets are omitted (not an error) so spoke copies
// can be GC'd. components-namespace-pull soft-skips match the sync path.
func (s *Syncer) resolveHubRegistrySecretsForGC(
	ctx context.Context,
	log logr.Logger,
	namespace string,
) ([]corev1.Secret, error) {
	out, _, _, err := s.collectHubRegistrySecrets(ctx, log, namespace)
	return out, err
}

func (s *Syncer) collectHubRegistrySecrets(
	ctx context.Context,
	log logr.Logger,
	namespace string,
) (out []corev1.Secret, missingPush, ineligiblePush []string, err error) {
	names, err := s.listReferencedRegistrySecretNames(ctx, namespace)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(names) == 0 {
		return nil, nil, nil, nil
	}

	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)

	for _, name := range sorted {
		var secret corev1.Secret
		getErr := s.Hub.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &secret)
		if apierrors.IsNotFound(getErr) {
			if name == ComponentsNamespacePullSecretName {
				log.Info("skipping components-namespace-pull; not found on hub yet",
					"namespace", namespace, "secret", name)
				continue
			}
			missingPush = append(missingPush, name)
			continue
		}
		if getErr != nil {
			return nil, nil, nil, fmt.Errorf("get Secret %s/%s: %w", namespace, name, getErr)
		}
		if !isEligibleRegistrySecret(&secret) {
			if name == ComponentsNamespacePullSecretName {
				log.Info("skipping components-namespace-pull; not an Image Controller dockerconfig",
					"namespace", namespace, "secret", name, "type", secret.Type)
				continue
			}
			log.Info("referenced push Secret is not an Image Controller dockerconfig",
				"namespace", namespace, "secret", name, "type", secret.Type)
			ineligiblePush = append(ineligiblePush, name)
			continue
		}
		out = append(out, secret)
	}
	return out, missingPush, ineligiblePush, nil
}

// listReferencedRegistrySecretNames collects push-secret names from hub
// ImageRepositories in namespace (current typed API and legacy unstructured).
// When at least one ImageRepository exists, also include components-namespace-pull.
func (s *Syncer) listReferencedRegistrySecretNames(
	ctx context.Context,
	namespace string,
) (map[string]struct{}, error) {
	names := map[string]struct{}{}
	irsFound := false

	typed, err := s.listHubImageRepositoriesTyped(ctx, namespace)
	if err != nil {
		return nil, err
	}
	for i := range typed {
		irsFound = true
		if push := typed[i].Status.Credentials.PushSecretName; push != "" {
			names[push] = struct{}{}
		}
	}

	legacyNames, legacyFound, err := s.listHubImageRepositoryPushSecretsUnstructured(
		ctx, namespace, ImageRepositoryLegacyGroupVersion)
	if err != nil {
		return nil, err
	}
	irsFound = irsFound || legacyFound
	for push := range legacyNames {
		names[push] = struct{}{}
	}

	if irsFound {
		names[ComponentsNamespacePullSecretName] = struct{}{}
	}
	return names, nil
}

func (s *Syncer) listHubImageRepositoriesTyped(
	ctx context.Context,
	namespace string,
) ([]ImageRepository, error) {
	list := &ImageRepositoryList{}
	list.SetGroupVersionKind(ImageRepositoryGroupVersion.WithKind("ImageRepositoryList"))
	err := s.Hub.List(ctx, list, client.InNamespace(namespace))
	if err != nil {
		if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list ImageRepositories (%s) in hub namespace %s: %w",
			ImageRepositoryGroupVersion.String(), namespace, err)
	}
	return list.Items, nil
}

func (s *Syncer) listHubImageRepositoryPushSecretsUnstructured(
	ctx context.Context,
	namespace string,
	gv schema.GroupVersion,
) (map[string]struct{}, bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(gv.WithKind("ImageRepositoryList"))
	err := s.Hub.List(ctx, list, client.InNamespace(namespace))
	if err != nil {
		if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("list ImageRepositories (%s) in hub namespace %s: %w",
			gv.String(), namespace, err)
	}
	names := map[string]struct{}{}
	for i := range list.Items {
		push, _, _ := unstructured.NestedString(
			list.Items[i].Object, "status", "credentials", "push-secret")
		if push != "" {
			names[push] = struct{}{}
		}
	}
	return names, len(list.Items) > 0, nil
}

// isEligibleRegistrySecret reports whether secret is an Image Controller
// registry credential (dockerconfigjson + internal label).
func isEligibleRegistrySecret(secret *corev1.Secret) bool {
	if secret == nil || secret.Type != corev1.SecretTypeDockerConfigJson {
		return false
	}
	if secret.Labels == nil {
		return false
	}
	return secret.Labels[ImageControllerInternalSecretLabel] == "true" ||
		secret.Labels[ImageControllerInternalSecretLabelLegacy] == "true"
}

// syncRegistrySecretsToSpoke copies selected hub registry Secrets into a
// claimed spoke tenant namespace.
func (s *Syncer) syncRegistrySecretsToSpoke(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	hubSecrets []corev1.Secret,
) error {
	var secretErrs []error
	for i := range hubSecrets {
		if err := ctx.Err(); err != nil {
			secretErrs = append(secretErrs, err)
			break
		}
		if err := s.ensureSpokeSecret(ctx, log, spoke, hubID, namespace, &hubSecrets[i]); err != nil {
			secretErrs = append(secretErrs, err)
		}
	}
	return errors.Join(secretErrs...)
}

func (s *Syncer) ensureSpokeSecret(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	hubSecret *corev1.Secret,
) error {
	desired := desiredSpokeSecret(hubID, namespace, hubSecret)

	var existing corev1.Secret
	err := spoke.Client.Get(ctx, types.NamespacedName{Name: hubSecret.Name, Namespace: namespace}, &existing)
	if apierrors.IsNotFound(err) {
		log.Info("creating spoke registry Secret",
			"spoke", spoke.Name, "namespace", namespace, "secret", hubSecret.Name)
		if err := spoke.Client.Create(ctx, desired); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("create Secret %s/%s on spoke %s: %w",
					namespace, hubSecret.Name, spoke.Name, err)
			}
			if err := spoke.Client.Get(ctx, types.NamespacedName{
				Name: hubSecret.Name, Namespace: namespace,
			}, &existing); err != nil {
				return fmt.Errorf("get Secret %s/%s on spoke %s after AlreadyExists: %w",
					namespace, hubSecret.Name, spoke.Name, err)
			}
		} else {
			return nil
		}
	} else if err != nil {
		return fmt.Errorf("get Secret %s/%s on spoke %s: %w", namespace, hubSecret.Name, spoke.Name, err)
	}

	if !secretOwnedForUpdate(existing.Annotations, hubID, hubSecret.UID) {
		if existing.Annotations[AnnotationSourceHub] == "" ||
			existing.Annotations[AnnotationManagedBy] == "" {
			log.Info("conflict: pre-existing unmanaged Secret; leaving alone",
				"spoke", spoke.Name, "namespace", namespace, "secret", existing.Name)
			return nil
		}
		sameHubSourceUIDDrift := ownedByThisHub(existing.Annotations, hubID) &&
			existing.Annotations[AnnotationSourceSecretUID] != "" &&
			existing.Annotations[AnnotationSourceSecretUID] != string(hubSecret.UID)
		if !sameHubSourceUIDDrift {
			log.Info("keeping Secret; ownership markers incomplete or mismatched",
				"spoke", spoke.Name, "namespace", namespace, "secret", existing.Name,
				"ownerHub", existing.Annotations[AnnotationSourceHub],
				"managedBy", existing.Annotations[AnnotationManagedBy],
				"sourceUID", existing.Annotations[AnnotationSourceSecretUID],
				"wantUID", hubSecret.UID)
			return nil
		}
	}

	// Secret type is immutable even when the source UID has not changed.
	dataMatches := equality.Semantic.DeepEqual(existing.Data, desired.Data)
	if existing.Type != desired.Type || (existing.Immutable != nil && *existing.Immutable && !dataMatches) {
		return s.replaceSpokeSecret(ctx, log, spoke, namespace, &existing, desired)
	}

	if dataMatches &&
		equality.Semantic.DeepEqual(existing.Labels, desired.Labels) &&
		existing.Annotations[AnnotationManagedBy] == ManagedByValue &&
		existing.Annotations[AnnotationSourceHub] == hubID &&
		existing.Annotations[AnnotationSourceSecretUID] == string(hubSecret.UID) {
		return nil
	}

	original := existing.DeepCopy()
	patch := existing.DeepCopy()
	if patch.Annotations == nil {
		patch.Annotations = map[string]string{}
	}
	patch.Annotations[AnnotationManagedBy] = ManagedByValue
	patch.Annotations[AnnotationSourceHub] = hubID
	patch.Annotations[AnnotationSourceSecretUID] = string(hubSecret.UID)
	patch.Data = desired.Data
	patch.StringData = nil
	patch.Labels = desired.Labels

	log.Info("reconciling spoke registry Secret",
		"spoke", spoke.Name, "namespace", namespace, "secret", hubSecret.Name)
	if err := spoke.Client.Patch(ctx, patch,
		client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("patch Secret %s/%s on spoke %s: %w", namespace, hubSecret.Name, spoke.Name, err)
	}
	return nil
}

// registrySecretNames returns the set of Secret names selected for spoke copy.
// Pipeline ServiceAccounts link push credentials via .secrets; identity sync
// uses this set to copy only those ObjectReferences (#10842).
func registrySecretNames(secrets []corev1.Secret) map[string]struct{} {
	out := make(map[string]struct{}, len(secrets))
	for i := range secrets {
		out[secrets[i].Name] = struct{}{}
	}
	return out
}

// desiredSpokeSecret is the spoke copy of a hub Image Controller registry Secret.
// OwnerReferences stay on the hub (ImageRepository UIDs are meaningless on spokes).
func desiredSpokeSecret(hubID, namespace string, hub *corev1.Secret) *corev1.Secret {
	src := hub.DeepCopy()
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      src.Name,
			Namespace: namespace,
			Labels:    src.Labels,
			Annotations: map[string]string{
				AnnotationManagedBy:       ManagedByValue,
				AnnotationSourceHub:       hubID,
				AnnotationSourceSecretUID: string(src.UID),
			},
		},
		Type: src.Type,
		Data: src.Data,
	}
}

func (s *Syncer) replaceSpokeSecret(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	namespace string,
	existing *corev1.Secret,
	desired *corev1.Secret,
) error {
	log.Info("replacing spoke registry Secret after hub source UID change",
		"spoke", spoke.Name, "namespace", namespace, "secret", existing.Name,
		"oldSourceUID", existing.Annotations[AnnotationSourceSecretUID],
		"newSourceUID", desired.Annotations[AnnotationSourceSecretUID])
	oldUID := existing.UID
	if err := spoke.Client.Delete(ctx, existing, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &oldUID},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete Secret %s/%s on spoke %s for hub UID replace: %w",
			namespace, existing.Name, spoke.Name, err)
	}
	// Wait until the deleted object is gone. A concurrent sync may recreate
	// the desired same-name Secret first — treat a different UID as success
	// so we do not time out on the name still being present.
	if err := waitSpokeSecretOldUIDGone(ctx, spoke, namespace, existing.Name, oldUID); err != nil {
		return fmt.Errorf("wait for Secret %s/%s old UID gone on spoke %s after hub UID replace: %w",
			namespace, existing.Name, spoke.Name, err)
	}
	if err := spoke.Client.Create(ctx, desired); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create Secret %s/%s on spoke %s after hub UID replace: %w",
				namespace, desired.Name, spoke.Name, err)
		}
		var current corev1.Secret
		if err := spoke.Client.Get(ctx, types.NamespacedName{
			Name: desired.Name, Namespace: namespace,
		}, &current); err != nil {
			return fmt.Errorf("get Secret %s/%s on spoke %s after replace AlreadyExists: %w",
				namespace, desired.Name, spoke.Name, err)
		}
		hubID := desired.Annotations[AnnotationSourceHub]
		wantUID := types.UID(desired.Annotations[AnnotationSourceSecretUID])
		if !secretOwnedForUpdate(current.Annotations, hubID, wantUID) {
			return fmt.Errorf("secret %s/%s on spoke %s exists after replace but ownership mismatch",
				namespace, desired.Name, spoke.Name)
		}
		if current.Type == desired.Type &&
			equality.Semantic.DeepEqual(current.Data, desired.Data) &&
			equality.Semantic.DeepEqual(current.Labels, desired.Labels) {
			return nil
		}
		original := current.DeepCopy()
		patch := current.DeepCopy()
		patch.Data = desired.Data
		patch.StringData = nil
		patch.Labels = desired.Labels
		if err := spoke.Client.Patch(ctx, patch,
			client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})); err != nil {
			return fmt.Errorf("patch Secret %s/%s on spoke %s after replace AlreadyExists: %w",
				namespace, desired.Name, spoke.Name, err)
		}
	}
	return nil
}

// waitSpokeSecretOldUIDGone polls until the spoke Secret name is absent or
// the object at that name no longer has oldUID (concurrent recreate).
func waitSpokeSecretOldUIDGone(
	ctx context.Context,
	spoke Spoke,
	namespace, name string,
	oldUID types.UID,
) error {
	return wait.PollUntilContextTimeout(ctx, namespaceDeletePollInterval, namespaceDeleteWaitTimeout, true,
		func(ctx context.Context) (bool, error) {
			var secret corev1.Secret
			err := spoke.Client.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &secret)
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return secret.UID != oldUID, nil
		})
}

// secretOwnedForUpdate requires full markers plus an exact hub Secret UID.
func secretOwnedForUpdate(ann map[string]string, hubID string, hubUID types.UID) bool {
	return ownedByThisHub(ann, hubID) && ann[AnnotationSourceSecretUID] == string(hubUID)
}

// secretOwnedForGC requires full markers before orphan delete.
func secretOwnedForGC(ann map[string]string, hubID string) bool {
	return ownedByThisHub(ann, hubID) && ann[AnnotationSourceSecretUID] != ""
}

// gcRegistrySecretsInNamespace deletes managed spoke registry Secrets whose
// hub source is gone or no longer selected.
func (s *Syncer) gcRegistrySecretsInNamespace(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	expectedSecrets map[string]types.UID,
) error {
	var list corev1.SecretList
	if err := spoke.Client.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("list Secrets in %s on spoke %s: %w", namespace, spoke.Name, err)
	}
	for i := range list.Items {
		secret := &list.Items[i]
		if !ownedByThisHub(secret.Annotations, hubID) {
			continue
		}
		key := namespace + "/" + secret.Name
		if _, ok := expectedSecrets[key]; ok {
			continue
		}
		if err := s.deleteSpokeSecretIfOrphan(ctx, log, spoke, hubID, namespace, secret); err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) deleteSpokeSecretIfOrphan(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	spokeSecret *corev1.Secret,
) error {
	// Caller already excluded names in the keep set (selected-tenant
	// expectedSecret, or a fresh resolveHubRegistrySecrets for a deselected
	// namespace). Remaining managed Secrets are GC'd even when a hub object
	// still exists but is no longer referenced / eligible.
	if !secretOwnedForGC(spokeSecret.Annotations, hubID) {
		log.Info("skipping spoke Secret delete; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "namespace", namespace, "secret", spokeSecret.Name,
			"ownerHub", spokeSecret.Annotations[AnnotationSourceHub],
			"managedBy", spokeSecret.Annotations[AnnotationManagedBy],
			"sourceUID", spokeSecret.Annotations[AnnotationSourceSecretUID])
		return nil
	}

	log.Info("deleting orphan spoke registry Secret",
		"spoke", spoke.Name, "namespace", namespace, "secret", spokeSecret.Name)
	uid := spokeSecret.UID
	if err := spoke.Client.Delete(ctx, spokeSecret, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete Secret %s/%s on spoke %s: %w", namespace, spokeSecret.Name, spoke.Name, err)
	}
	return nil
}
