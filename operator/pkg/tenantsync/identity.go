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
)

// listHubIdentities reads ServiceAccounts, Roles, and RoleBindings in one hub
// tenant namespace. Roles are read only to validate integration-runner-jobs;
// they are not copied. A list error aborts the sync run so GC cannot run on a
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

// IntegrationRunnerJobRules is the only ruleset tenant-sync will bind on a
// spoke for Role integration-runner-jobs. The spoke ClusterRole of the same
// rules is installed by bootstrap.
//
//nolint:goconst // RBAC verb lists are clearer as literals than named constants.
func IntegrationRunnerJobRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get", "list", "watch", "delete"}},
		{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get", "list"}},
		{
			APIGroups: []string{"batch"},
			Resources: []string{"jobs"},
			Verbs:     []string{"create", "delete", "get", "list", "watch"},
		},
	}
}

// selectPipelineIdentities returns the spoke ServiceAccounts and RoleBindings
// to copy. A binding is copied only when its RoleRef is allowlisted and every
// subject is a non-default ServiceAccount in the same namespace, and those
// ServiceAccounts are present in this list snapshot. A missing dependency
// skips the binding until the next run. A jobs Role whose rules differ from
// IntegrationRunnerJobRules is reported in problems and is not copied.
// User, group, and mixed bindings are not copied. Roles are not copied.
func selectPipelineIdentities(
	namespace string,
	sas []corev1.ServiceAccount,
	roles []rbacv1.Role,
	rbs []rbacv1.RoleBinding,
) (selectedSA []corev1.ServiceAccount, selectedRB []rbacv1.RoleBinding, problems []error) {
	saNames := map[string]struct{}{}
	for i := range sas {
		saNames[sas[i].Name] = struct{}{}
	}
	roleByName := map[string]rbacv1.Role{}
	for i := range roles {
		roleByName[roles[i].Name] = roles[i]
	}

	subjects := map[string]struct{}{}
	for i := range rbs {
		rb := &rbs[i]
		if !roleRefAllowlisted(rb) ||
			!subjectsAcceptable(namespace, rb.Subjects) ||
			!subjectsPresent(saNames, rb.Subjects) {
			continue
		}
		if rb.RoleRef.Kind == "Role" {
			role, ok := roleByName[rb.RoleRef.Name]
			if !ok {
				continue
			}
			if !equality.Semantic.DeepEqual(role.Rules, IntegrationRunnerJobRules()) {
				problems = append(problems, fmt.Errorf(
					"role %s/%s rules do not match ClusterRole %s; not copying RoleBinding %s",
					namespace, role.Name, IntegrationRunnerJobsClusterRoleName, rb.Name))
				continue
			}
			planned := rb.DeepCopy()
			planned.RoleRef = rbacv1.RoleRef{
				APIGroup: "rbac.authorization.k8s.io",
				Kind:     clusterRoleKind,
				Name:     IntegrationRunnerJobsClusterRoleName,
			}
			selectedRB = append(selectedRB, *planned)
		} else {
			selectedRB = append(selectedRB, *rb)
		}
		for _, sub := range rb.Subjects {
			subjects[sub.Name] = struct{}{}
		}
	}
	for i := range sas {
		if !serviceAccountSelected(sas[i].Name, subjects) {
			continue
		}
		selectedSA = append(selectedSA, sas[i])
	}
	return selectedSA, selectedRB, problems
}

func roleRefAllowlisted(rb *rbacv1.RoleBinding) bool {
	switch rb.RoleRef.Kind {
	case clusterRoleKind:
		return rb.RoleRef.Name == BuildRunnerClusterRoleName ||
			rb.RoleRef.Name == IntegrationRunnerClusterRoleName
	case "Role":
		return rb.RoleRef.Name == IntegrationRunnerJobsRoleName
	default:
		return false
	}
}

func subjectsAcceptable(namespace string, subjects []rbacv1.Subject) bool {
	if len(subjects) == 0 {
		return false
	}
	for _, sub := range subjects {
		if sub.Kind != "ServiceAccount" || sub.APIGroup != "" {
			return false
		}
		if sub.Name == "" || sub.Name == DefaultServiceAccountName {
			return false
		}
		ns := sub.Namespace
		if ns == "" {
			ns = namespace
		}
		if ns != namespace {
			return false
		}
	}
	return true
}

func subjectsPresent(saNames map[string]struct{}, subjects []rbacv1.Subject) bool {
	for _, sub := range subjects {
		if _, ok := saNames[sub.Name]; !ok {
			return false
		}
	}
	return true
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
	rbs []rbacv1.RoleBinding,
	registrySecretNames map[string]struct{},
) error {
	var errs []error
	failedSA := map[string]struct{}{}
	for i := range sas {
		if err := s.ensureSpokeServiceAccount(
			ctx, log, spoke, hubID, namespace, &sas[i], registrySecretNames); err != nil {
			failedSA[sas[i].Name] = struct{}{}
			errs = append(errs, err)
		}
	}
	for i := range rbs {
		if bindingDependsOnFailedSA(&rbs[i], failedSA) {
			errs = append(errs, fmt.Errorf(
				"skip RoleBinding %s/%s on spoke %s: a subject ServiceAccount failed to reconcile",
				namespace, rbs[i].Name, spoke.Name))
			continue
		}
		if err := s.ensureSpokeRoleBinding(ctx, log, spoke, hubID, namespace, &rbs[i]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func bindingDependsOnFailedSA(rb *rbacv1.RoleBinding, failed map[string]struct{}) bool {
	for _, sub := range rb.Subjects {
		if _, ok := failed[sub.Name]; ok {
			return true
		}
	}
	return false
}

func (s *Syncer) preflightRunnerClusterRoles(ctx context.Context, spoke Spoke) error {
	for _, name := range []string{
		BuildRunnerClusterRoleName,
		IntegrationRunnerClusterRoleName,
		IntegrationRunnerJobsClusterRoleName,
	} {
		if err := spoke.Client.Get(ctx, types.NamespacedName{Name: name}, &rbacv1.ClusterRole{}); err != nil {
			return fmt.Errorf("runner ClusterRole %s on spoke %s: %w", name, spoke.Name, err)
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
	registrySecretNames map[string]struct{},
) error {
	desired := desiredSpokeServiceAccount(hubID, namespace, hubSA, registrySecretNames)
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
		AnnotationSourceServiceAccountUID,
		serviceAccountDrifted(&existing, desired, registrySecretNames), false,
		func(obj client.Object) {
			sa := obj.(*corev1.ServiceAccount)
			// Keep spoke-local token Secret names while reconciling Image Controller
			// registry Secret refs copied from the hub (#10842).
			sa.Secrets = mergePreservedServiceAccountSecrets(
				existing.Secrets, desired.Secrets, registrySecretNames)
		})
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
	key := client.ObjectKeyFromObject(desired)
	switch decideIdentityOwnership(existing.GetAnnotations(), hubID, uidKey) {
	case identityLeave:
		return fmt.Errorf("spoke %s %s %s/%s is unmanaged or ownership does not match hub %s",
			spoke.Name, noun, key.Namespace, key.Name, hubID)
	case identityUpdate:
		if roleRefChanged {
			log.Info("replacing spoke object; roleRef is immutable and differs",
				"spoke", spoke.Name, "kind", noun, "namespace", key.Namespace, "name", key.Name)
			return s.replaceSpokeIdentity(ctx, log, spoke, existing, desired, noun, uidKey)
		}
		if !drifted && ownershipAnnotationsMatch(existing.GetAnnotations(), desired.GetAnnotations(), uidKey) {
			return nil
		}
		if preserve != nil {
			preserve(desired)
		}
		log.Info("reconciling spoke object",
			"spoke", spoke.Name, "kind", noun, "namespace", key.Namespace, "name", key.Name)
		base := existing.DeepCopyObject().(client.Object)
		if err := spoke.Client.Patch(ctx, desired, client.MergeFromWithOptions(
			base, client.MergeFromWithOptimisticLock{})); err != nil {
			return fmt.Errorf("patch %s %s/%s on spoke %s: %w", noun, key.Namespace, key.Name, spoke.Name, err)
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

func decideIdentityOwnership(ann map[string]string, hubID, uidKey string) identityAction {
	// Same-hub copies update in place, including a recreated hub UID.
	// RoleBinding roleRef changes are replaced by the caller because roleRef is immutable.
	if ownedByThisHub(ann, hubID) && ann[uidKey] != "" {
		return identityUpdate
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

func desiredSpokeServiceAccount(
	hubID, namespace string,
	hub *corev1.ServiceAccount,
	registrySecretNames map[string]struct{},
) *corev1.ServiceAccount {
	src := hub.DeepCopy()
	return &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:        src.Name,
			Namespace:   namespace,
			Labels:      src.Labels,
			Annotations: ownershipAnnotations(hubID, AnnotationSourceServiceAccountUID, string(src.UID)),
		},
		AutomountServiceAccountToken: src.AutomountServiceAccountToken,
		// Only Image Controller registry Secret names that tenant-sync copies
		// onto the spoke. Hub SA token Secret names stay hub-local.
		Secrets:          filterRegistrySecretRefs(src.Secrets, registrySecretNames),
		ImagePullSecrets: src.ImagePullSecrets,
	}
}

// filterRegistrySecretRefs keeps ObjectReferences whose Name is a synced
// registry Secret. Only the name is preserved; hub namespace/UID fields are
// meaningless on the spoke.
func filterRegistrySecretRefs(
	refs []corev1.ObjectReference,
	registryNames map[string]struct{},
) []corev1.ObjectReference {
	if len(refs) == 0 || len(registryNames) == 0 {
		return nil
	}
	var out []corev1.ObjectReference
	for _, ref := range refs {
		if ref.Name == "" {
			continue
		}
		if _, ok := registryNames[ref.Name]; ok {
			out = append(out, corev1.ObjectReference{Name: ref.Name})
		}
	}
	return out
}

// mergePreservedServiceAccountSecrets applies desired registry Secret refs and
// keeps any existing spoke Secret names that are not registry credentials
// (typically API-server token Secrets).
func mergePreservedServiceAccountSecrets(
	existing, desiredRegistry []corev1.ObjectReference,
	registryNames map[string]struct{},
) []corev1.ObjectReference {
	out := append([]corev1.ObjectReference(nil), desiredRegistry...)
	seen := make(map[string]struct{}, len(out))
	for _, ref := range out {
		seen[ref.Name] = struct{}{}
	}
	for _, ref := range existing {
		if ref.Name == "" {
			continue
		}
		if _, isRegistry := registryNames[ref.Name]; isRegistry {
			continue
		}
		if _, ok := seen[ref.Name]; ok {
			continue
		}
		out = append(out, corev1.ObjectReference{Name: ref.Name})
		seen[ref.Name] = struct{}{}
	}
	return out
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

func serviceAccountDrifted(
	existing, desired *corev1.ServiceAccount,
	registrySecretNames map[string]struct{},
) bool {
	if !equality.Semantic.DeepEqual(existing.Labels, desired.Labels) {
		return true
	}
	if !equality.Semantic.DeepEqual(existing.ImagePullSecrets, desired.ImagePullSecrets) {
		return true
	}
	if !equality.Semantic.DeepEqual(
		filterRegistrySecretRefs(existing.Secrets, registrySecretNames),
		desired.Secrets,
	) {
		return true
	}
	return !equality.Semantic.DeepEqual(existing.AutomountServiceAccountToken, desired.AutomountServiceAccountToken)
}

func (s *Syncer) gcIdentitiesInNamespace(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	expectedSA, expectedRB map[string]types.UID,
	selected bool,
) error {
	if err := s.gcIdentityKind(ctx, log, spoke, hubID, namespace, "ServiceAccount",
		AnnotationSourceServiceAccountUID, expectedSA, selected, func() ([]client.Object, error) {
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
	return s.gcIdentityKind(ctx, log, spoke, hubID, namespace, "RoleBinding",
		AnnotationSourceRoleBindingUID, expectedRB, selected, func() ([]client.Object, error) {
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
	selected bool,
	list func() ([]client.Object, error),
	hubGet func(context.Context, string) error,
) error {
	items, err := list()
	if err != nil {
		return fmt.Errorf("list %ss in %s on spoke %s: %w", noun, namespace, spoke.Name, err)
	}
	for _, obj := range items {
		if err := s.deleteSpokeIdentityIfOrphan(
			ctx, log, spoke, hubID, namespace, obj, noun, uidKey, expected, selected, hubGet); err != nil {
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
	selected bool,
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
	if !objectOwnedForGC(ann, hubID, uidKey) {
		log.Info("skipping spoke object delete; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "kind", noun, "namespace", namespace, "name", name,
			"ownerHub", ann[AnnotationSourceHub],
			"managedBy", ann[AnnotationManagedBy],
			"sourceUID", ann[uidKey])
		return nil
	}
	// Selected tenants follow the current allowlist. Deselected tenants keep a
	// managed copy while the same-named hub object still exists.
	if !selected {
		err := hubGet(ctx, name)
		if err == nil {
			return nil
		}
		if !apierrors.IsNotFound(err) {
			log.Info("skipping spoke object delete; hub lookup failed",
				"spoke", spoke.Name, "kind", noun, "namespace", namespace, "name", name, "error", err.Error())
			return nil
		}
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
