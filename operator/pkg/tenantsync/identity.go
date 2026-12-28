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
	"strings"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type identityAction int

const (
	identityLeave identityAction = iota
	identityUpdate
	identityReplace
)

// listHubIdentities reads ServiceAccounts, Roles, and RoleBindings in one hub
// tenant namespace. A list error aborts the sync run so GC cannot run on a
// partial set.
func (s *Syncer) listHubIdentities(
	ctx context.Context, namespace string,
) ([]corev1.ServiceAccount, []rbacv1.Role, []rbacv1.RoleBinding, error) {
	var sas corev1.ServiceAccountList
	if err := s.Hub.List(ctx, &sas, client.InNamespace(namespace)); err != nil {
		return nil, nil, nil, fmt.Errorf("list ServiceAccounts in hub namespace %s: %w", namespace, err)
	}
	var roles rbacv1.RoleList
	if err := s.Hub.List(ctx, &roles, client.InNamespace(namespace)); err != nil {
		return nil, nil, nil, fmt.Errorf("list Roles in hub namespace %s: %w", namespace, err)
	}
	var rbs rbacv1.RoleBindingList
	if err := s.Hub.List(ctx, &rbs, client.InNamespace(namespace)); err != nil {
		return nil, nil, nil, fmt.Errorf("list RoleBindings in hub namespace %s: %w", namespace, err)
	}
	return sas.Items, roles.Items, rbs.Items, nil
}

// selectPipelineIdentities returns the hub objects the spoke copy should match.
// User and maintainer RoleBindings are not selected. The default ServiceAccount
// is never selected. A ServiceAccount is selected when it is the integration
// runner, its name starts with build-pipeline-, or it is a ServiceAccount
// subject of a selected RoleBinding (per-task overrides).
func selectPipelineIdentities(
	sas []corev1.ServiceAccount,
	roles []rbacv1.Role,
	rbs []rbacv1.RoleBinding,
) (selectedSA []corev1.ServiceAccount, selectedRoles []rbacv1.Role, selectedRB []rbacv1.RoleBinding) {
	subjects := map[string]struct{}{}
	referencedRoles := map[string]struct{}{}
	for i := range rbs {
		if !roleBindingSelected(&rbs[i]) {
			continue
		}
		selectedRB = append(selectedRB, rbs[i])
		if rbs[i].RoleRef.Kind == "Role" {
			referencedRoles[rbs[i].RoleRef.Name] = struct{}{}
		}
		for _, sub := range rbs[i].Subjects {
			if sub.Kind != "ServiceAccount" || sub.Name == "" || sub.Name == DefaultServiceAccountName {
				continue
			}
			subjects[sub.Name] = struct{}{}
		}
	}
	for i := range sas {
		if !serviceAccountSelected(sas[i].Name, subjects) {
			continue
		}
		selectedSA = append(selectedSA, sas[i])
	}
	for i := range roles {
		if _, ok := referencedRoles[roles[i].Name]; !ok {
			continue
		}
		selectedRoles = append(selectedRoles, roles[i])
	}
	return selectedSA, selectedRoles, selectedRB
}

func roleBindingSelected(rb *rbacv1.RoleBinding) bool {
	switch rb.RoleRef.Kind {
	case "ClusterRole":
		return rb.RoleRef.Name == BuildRunnerClusterRoleName ||
			rb.RoleRef.Name == IntegrationRunnerClusterRoleName
	case "Role":
		return rb.RoleRef.Name == IntegrationRunnerJobsRoleName
	default:
		return false
	}
}

func serviceAccountSelected(name string, subjects map[string]struct{}) bool {
	if name == "" || name == DefaultServiceAccountName {
		return false
	}
	if name == IntegrationRunnerServiceAccountName ||
		strings.HasPrefix(name, BuildPipelineServiceAccountPrefix) {
		return true
	}
	_, ok := subjects[name]
	return ok
}

func (s *Syncer) syncIdentitiesToSpoke(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	sas []corev1.ServiceAccount,
	roles []rbacv1.Role,
	rbs []rbacv1.RoleBinding,
) error {
	for i := range sas {
		if err := s.ensureSpokeServiceAccount(ctx, log, spoke, hubID, namespace, &sas[i]); err != nil {
			return err
		}
	}
	for i := range roles {
		if err := s.ensureSpokeRole(ctx, log, spoke, hubID, namespace, &roles[i]); err != nil {
			return err
		}
	}
	for i := range rbs {
		if err := s.ensureSpokeRoleBinding(ctx, log, spoke, hubID, namespace, &rbs[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) ensureSpokeServiceAccount(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	hubSA *corev1.ServiceAccount,
) error {
	desired := desiredSpokeServiceAccount(hubID, namespace, hubSA)
	key := types.NamespacedName{Name: hubSA.Name, Namespace: namespace}
	var existing corev1.ServiceAccount
	err := spoke.Client.Get(ctx, key, &existing)
	if apierrors.IsNotFound(err) {
		log.Info("creating spoke ServiceAccount", "spoke", spoke.Name, "namespace", namespace, "serviceAccount", hubSA.Name)
		if err := spoke.Client.Create(ctx, desired); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("create ServiceAccount %s/%s on spoke %s: %w", namespace, hubSA.Name, spoke.Name, err)
			}
			if err := spoke.Client.Get(ctx, key, &existing); err != nil {
				return fmt.Errorf("get ServiceAccount %s/%s on spoke %s after AlreadyExists: %w",
					namespace, hubSA.Name, spoke.Name, err)
			}
		} else {
			return nil
		}
	} else if err != nil {
		return fmt.Errorf("get ServiceAccount %s/%s on spoke %s: %w", namespace, hubSA.Name, spoke.Name, err)
	}
	return s.reconcileSpokeIdentity(ctx, log, spoke, &existing, desired, "ServiceAccount",
		AnnotationSourceServiceAccountUID, serviceAccountDrifted(&existing, desired), false, func(obj client.Object) {
			sa := obj.(*corev1.ServiceAccount)
			sa.Secrets = existing.Secrets
		})
}

func (s *Syncer) ensureSpokeRole(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	hubRole *rbacv1.Role,
) error {
	desired := desiredSpokeRole(hubID, namespace, hubRole)
	key := types.NamespacedName{Name: hubRole.Name, Namespace: namespace}
	var existing rbacv1.Role
	err := spoke.Client.Get(ctx, key, &existing)
	if apierrors.IsNotFound(err) {
		log.Info("creating spoke Role", "spoke", spoke.Name, "namespace", namespace, "role", hubRole.Name)
		if err := spoke.Client.Create(ctx, desired); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("create Role %s/%s on spoke %s: %w", namespace, hubRole.Name, spoke.Name, err)
			}
			if err := spoke.Client.Get(ctx, key, &existing); err != nil {
				return fmt.Errorf("get Role %s/%s on spoke %s after AlreadyExists: %w",
					namespace, hubRole.Name, spoke.Name, err)
			}
		} else {
			return nil
		}
	} else if err != nil {
		return fmt.Errorf("get Role %s/%s on spoke %s: %w", namespace, hubRole.Name, spoke.Name, err)
	}
	return s.reconcileSpokeIdentity(ctx, log, spoke, &existing, desired, "Role",
		AnnotationSourceRoleUID, !equality.Semantic.DeepEqual(existing.Rules, desired.Rules), false, nil)
}

func (s *Syncer) ensureSpokeRoleBinding(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	hubRB *rbacv1.RoleBinding,
) error {
	desired := desiredSpokeRoleBinding(hubID, namespace, hubRB)
	key := types.NamespacedName{Name: hubRB.Name, Namespace: namespace}
	var existing rbacv1.RoleBinding
	err := spoke.Client.Get(ctx, key, &existing)
	if apierrors.IsNotFound(err) {
		log.Info("creating spoke RoleBinding", "spoke", spoke.Name, "namespace", namespace, "roleBinding", hubRB.Name)
		if err := spoke.Client.Create(ctx, desired); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("create RoleBinding %s/%s on spoke %s: %w", namespace, hubRB.Name, spoke.Name, err)
			}
			if err := spoke.Client.Get(ctx, key, &existing); err != nil {
				return fmt.Errorf("get RoleBinding %s/%s on spoke %s after AlreadyExists: %w",
					namespace, hubRB.Name, spoke.Name, err)
			}
		} else {
			return nil
		}
	} else if err != nil {
		return fmt.Errorf("get RoleBinding %s/%s on spoke %s: %w", namespace, hubRB.Name, spoke.Name, err)
	}
	roleRefChanged := existing.RoleRef != desired.RoleRef
	subjectsChanged := !equality.Semantic.DeepEqual(existing.Subjects, desired.Subjects)
	return s.reconcileSpokeIdentity(ctx, log, spoke, &existing, desired, "RoleBinding",
		AnnotationSourceRoleBindingUID, subjectsChanged, roleRefChanged, nil)
}

// preserve is called on the object about to be updated so spoke-owned fields
// (ServiceAccount token secret names) are not cleared.
func (s *Syncer) reconcileSpokeIdentity(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	existing, desired client.Object,
	noun, uidKey string,
	drifted, roleRefChanged bool,
	preserve func(client.Object),
) error {
	hubID := desired.GetAnnotations()[AnnotationSourceHub]
	hubUID := types.UID(desired.GetAnnotations()[uidKey])
	key := client.ObjectKeyFromObject(desired)
	switch decideIdentityOwnership(existing.GetAnnotations(), hubID, uidKey, hubUID) {
	case identityLeave:
		if existing.GetAnnotations()[AnnotationSourceHub] == "" ||
			existing.GetAnnotations()[AnnotationManagedBy] == "" {
			log.Info("conflict: pre-existing unmanaged object; leaving alone",
				"spoke", spoke.Name, "kind", noun, "namespace", key.Namespace, "name", key.Name)
			return nil
		}
		log.Info("keeping object; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "kind", noun, "namespace", key.Namespace, "name", key.Name,
			"ownerHub", existing.GetAnnotations()[AnnotationSourceHub],
			"managedBy", existing.GetAnnotations()[AnnotationManagedBy],
			"sourceUID", existing.GetAnnotations()[uidKey],
			"wantUID", hubUID)
		return nil
	case identityReplace:
		return s.replaceSpokeIdentity(ctx, log, spoke, existing, desired, noun, uidKey)
	case identityUpdate:
		if roleRefChanged {
			log.Info("replacing spoke object; roleRef is immutable and differs",
				"spoke", spoke.Name, "kind", noun, "namespace", key.Namespace, "name", key.Name)
			return s.replaceSpokeIdentity(ctx, log, spoke, existing, desired, noun, uidKey)
		}
		if !drifted && ownershipAnnotationsMatch(existing.GetAnnotations(), desired.GetAnnotations(), uidKey) {
			return nil
		}
		desired.SetUID(existing.GetUID())
		desired.SetResourceVersion(existing.GetResourceVersion())
		if preserve != nil {
			preserve(desired)
		}
		log.Info("reconciling spoke object",
			"spoke", spoke.Name, "kind", noun, "namespace", key.Namespace, "name", key.Name)
		if err := spoke.Client.Update(ctx, desired); err != nil {
			return fmt.Errorf("update %s %s/%s on spoke %s: %w", noun, key.Namespace, key.Name, spoke.Name, err)
		}
		return nil
	default:
		return nil
	}
}

func (s *Syncer) replaceSpokeIdentity(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	existing, desired client.Object,
	noun, uidKey string,
) error {
	key := client.ObjectKeyFromObject(existing)
	log.Info("replacing spoke object after hub source UID change",
		"spoke", spoke.Name, "kind", noun, "namespace", key.Namespace, "name", key.Name,
		"oldSourceUID", existing.GetAnnotations()[uidKey],
		"newSourceUID", desired.GetAnnotations()[uidKey])
	uid := existing.GetUID()
	if err := spoke.Client.Delete(ctx, existing, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete %s %s/%s on spoke %s for replace: %w",
			noun, key.Namespace, key.Name, spoke.Name, err)
	}
	if err := waitSpokeGone(ctx, func(ctx context.Context) error {
		return spoke.Client.Get(ctx, key, existing.DeepCopyObject().(client.Object))
	}); err != nil {
		return fmt.Errorf("wait for %s %s/%s deletion on spoke %s after replace: %w",
			noun, key.Namespace, key.Name, spoke.Name, err)
	}
	if err := spoke.Client.Create(ctx, desired); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create %s %s/%s on spoke %s after replace: %w",
				noun, key.Namespace, key.Name, spoke.Name, err)
		}
		current := desired.DeepCopyObject().(client.Object)
		if err := spoke.Client.Get(ctx, key, current); err != nil {
			return fmt.Errorf("get %s %s/%s on spoke %s after replace AlreadyExists: %w",
				noun, key.Namespace, key.Name, spoke.Name, err)
		}
		if current.GetDeletionTimestamp() != nil {
			return fmt.Errorf("%s %s/%s on spoke %s still terminating after replace",
				noun, key.Namespace, key.Name, spoke.Name)
		}
		ann := desired.GetAnnotations()
		if !objectOwnedForUpdate(current.GetAnnotations(), ann[AnnotationSourceHub], uidKey, types.UID(ann[uidKey])) {
			return fmt.Errorf("%s %s/%s on spoke %s exists after replace but ownership mismatch",
				noun, key.Namespace, key.Name, spoke.Name)
		}
	}
	return nil
}

func waitSpokeGone(ctx context.Context, get func(context.Context) error) error {
	return wait.PollUntilContextTimeout(ctx, namespaceDeletePollInterval, namespaceDeleteWaitTimeout, true,
		func(ctx context.Context) (bool, error) {
			err := get(ctx)
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			if err != nil {
				return false, err
			}
			return false, nil
		})
}

func decideIdentityOwnership(ann map[string]string, hubID, uidKey string, hubUID types.UID) identityAction {
	if objectOwnedForUpdate(ann, hubID, uidKey, hubUID) {
		return identityUpdate
	}
	if ownedByThisHub(ann, hubID) && ann[uidKey] != "" && ann[uidKey] != string(hubUID) {
		return identityReplace
	}
	return identityLeave
}

func objectOwnedForUpdate(ann map[string]string, hubID, uidKey string, hubUID types.UID) bool {
	return ownedByThisHub(ann, hubID) && ann[uidKey] == string(hubUID)
}

func objectOwnedForGC(ann map[string]string, hubID, uidKey string) bool {
	return ownedByThisHub(ann, hubID) && ann[uidKey] != ""
}

func ownershipAnnotations(hubID, uidKey, uid string) map[string]string {
	return map[string]string{
		AnnotationManagedBy: ManagedByValue,
		AnnotationSourceHub: hubID,
		uidKey:              uid,
	}
}

func ownershipAnnotationsMatch(existing, desired map[string]string, uidKey string) bool {
	return existing[AnnotationManagedBy] == desired[AnnotationManagedBy] &&
		existing[AnnotationSourceHub] == desired[AnnotationSourceHub] &&
		existing[uidKey] == desired[uidKey]
}

func desiredSpokeServiceAccount(hubID, namespace string, hub *corev1.ServiceAccount) *corev1.ServiceAccount {
	src := hub.DeepCopy()
	return &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:        src.Name,
			Namespace:   namespace,
			Labels:      src.Labels,
			Annotations: ownershipAnnotations(hubID, AnnotationSourceServiceAccountUID, string(src.UID)),
		},
		AutomountServiceAccountToken: src.AutomountServiceAccountToken,
		ImagePullSecrets:             src.ImagePullSecrets,
	}
}

func desiredSpokeRole(hubID, namespace string, hub *rbacv1.Role) *rbacv1.Role {
	src := hub.DeepCopy()
	return &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:        src.Name,
			Namespace:   namespace,
			Annotations: ownershipAnnotations(hubID, AnnotationSourceRoleUID, string(src.UID)),
		},
		Rules: src.Rules,
	}
}

func desiredSpokeRoleBinding(hubID, namespace string, hub *rbacv1.RoleBinding) *rbacv1.RoleBinding {
	src := hub.DeepCopy()
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:        src.Name,
			Namespace:   namespace,
			Annotations: ownershipAnnotations(hubID, AnnotationSourceRoleBindingUID, string(src.UID)),
		},
		Subjects: src.Subjects,
		RoleRef:  src.RoleRef,
	}
}

func serviceAccountDrifted(existing, desired *corev1.ServiceAccount) bool {
	if !equality.Semantic.DeepEqual(existing.Labels, desired.Labels) {
		return true
	}
	if !equality.Semantic.DeepEqual(existing.ImagePullSecrets, desired.ImagePullSecrets) {
		return true
	}
	return !equality.Semantic.DeepEqual(existing.AutomountServiceAccountToken, desired.AutomountServiceAccountToken)
}

func (s *Syncer) gcIdentitiesInNamespace(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	expectedSA, expectedRole, expectedRB map[string]types.UID,
) error {
	if err := s.gcIdentityKind(ctx, log, spoke, hubID, namespace, "ServiceAccount",
		AnnotationSourceServiceAccountUID, expectedSA, func() ([]client.Object, error) {
			var list corev1.ServiceAccountList
			if err := spoke.Client.List(ctx, &list, client.InNamespace(namespace)); err != nil {
				return nil, err
			}
			out := make([]client.Object, len(list.Items))
			for i := range list.Items {
				out[i] = &list.Items[i]
			}
			return out, nil
		}, func(ctx context.Context, name string) error {
			return s.Hub.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &corev1.ServiceAccount{})
		}); err != nil {
		return err
	}
	if err := s.gcIdentityKind(ctx, log, spoke, hubID, namespace, "Role",
		AnnotationSourceRoleUID, expectedRole, func() ([]client.Object, error) {
			var list rbacv1.RoleList
			if err := spoke.Client.List(ctx, &list, client.InNamespace(namespace)); err != nil {
				return nil, err
			}
			out := make([]client.Object, len(list.Items))
			for i := range list.Items {
				out[i] = &list.Items[i]
			}
			return out, nil
		}, func(ctx context.Context, name string) error {
			return s.Hub.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &rbacv1.Role{})
		}); err != nil {
		return err
	}
	return s.gcIdentityKind(ctx, log, spoke, hubID, namespace, "RoleBinding",
		AnnotationSourceRoleBindingUID, expectedRB, func() ([]client.Object, error) {
			var list rbacv1.RoleBindingList
			if err := spoke.Client.List(ctx, &list, client.InNamespace(namespace)); err != nil {
				return nil, err
			}
			out := make([]client.Object, len(list.Items))
			for i := range list.Items {
				out[i] = &list.Items[i]
			}
			return out, nil
		}, func(ctx context.Context, name string) error {
			return s.Hub.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &rbacv1.RoleBinding{})
		})
}

func (s *Syncer) gcIdentityKind(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace, noun, uidKey string,
	expected map[string]types.UID,
	list func() ([]client.Object, error),
	hubGet func(context.Context, string) error,
) error {
	items, err := list()
	if err != nil {
		return fmt.Errorf("list %ss in %s on spoke %s: %w", noun, namespace, spoke.Name, err)
	}
	for _, obj := range items {
		if err := s.deleteSpokeIdentityIfOrphan(
			ctx, log, spoke, hubID, namespace, obj, noun, uidKey, expected, hubGet); err != nil {
			return err
		}
	}
	return nil
}

func (s *Syncer) deleteSpokeIdentityIfOrphan(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	obj client.Object,
	noun, uidKey string,
	expected map[string]types.UID,
	hubGet func(context.Context, string) error,
) error {
	name := obj.GetName()
	if _, ok := expected[namespace+"/"+name]; ok {
		return nil
	}
	ann := obj.GetAnnotations()
	if !ownedByThisHub(ann, hubID) {
		return nil
	}
	err := hubGet(ctx, name)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		log.Info("skipping spoke object delete; hub lookup failed",
			"spoke", spoke.Name, "kind", noun, "namespace", namespace, "name", name, "error", err.Error())
		return nil
	}
	if !objectOwnedForGC(ann, hubID, uidKey) {
		log.Info("skipping spoke object delete; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "kind", noun, "namespace", namespace, "name", name,
			"ownerHub", ann[AnnotationSourceHub],
			"managedBy", ann[AnnotationManagedBy],
			"sourceUID", ann[uidKey])
		return nil
	}
	log.Info("deleting orphan spoke object",
		"spoke", spoke.Name, "kind", noun, "namespace", namespace, "name", name)
	uid := obj.GetUID()
	if err := spoke.Client.Delete(ctx, obj, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete %s %s/%s on spoke %s: %w", noun, namespace, name, spoke.Name, err)
	}
	return nil
}
