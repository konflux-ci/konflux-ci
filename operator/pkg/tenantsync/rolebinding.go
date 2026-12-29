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

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ensureSpokeMultiKueueRoleBinding creates or reconciles the fixed
// multikueue-sa-workload RoleBinding in a managed spoke tenant namespace so
// MultiKueue (and syncer-service via the same worker kubeconfig) can write
// Workloads/PipelineRuns/Secrets there (#10720). Secret verbs on that
// ClusterRole are namespace-scoped by the RoleBinding, not name-scoped.
//
// Ownership uses the same managed-by / source-hub markers as Namespaces, plus
// AnnotationSourceNamespaceUID so a hub Namespace recreate (UID change) is
// detected. Pre-existing unmanaged RoleBindings with the same name are left
// alone (conflict log only).
func (s *Syncer) ensureSpokeMultiKueueRoleBinding(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID string,
	hubNS *corev1.Namespace,
) error {
	desired := desiredSpokeMultiKueueRoleBinding(hubID, hubNS.Name, hubNS.UID)

	var existing rbacv1.RoleBinding
	err := spoke.Client.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: hubNS.Name,
	}, &existing)
	if apierrors.IsNotFound(err) {
		if err := s.requireSpokeMultiKueueWorkloadDeps(ctx, spoke); err != nil {
			return err
		}
		log.Info("creating spoke MultiKueue RoleBinding",
			"spoke", spoke.Name, "namespace", hubNS.Name,
			"roleBinding", MultiKueueWorkloadRoleBindingName)
		if err := spoke.Client.Create(ctx, desired); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("create RoleBinding %s/%s on spoke %s: %w",
					hubNS.Name, MultiKueueWorkloadRoleBindingName, spoke.Name, err)
			}
			if err := spoke.Client.Get(ctx, types.NamespacedName{
				Name: MultiKueueWorkloadRoleBindingName, Namespace: hubNS.Name,
			}, &existing); err != nil {
				return fmt.Errorf("get RoleBinding %s/%s on spoke %s after AlreadyExists: %w",
					hubNS.Name, MultiKueueWorkloadRoleBindingName, spoke.Name, err)
			}
		} else {
			return nil
		}
	} else if err != nil {
		return fmt.Errorf("get RoleBinding %s/%s on spoke %s: %w",
			hubNS.Name, MultiKueueWorkloadRoleBindingName, spoke.Name, err)
	}

	if !roleBindingOwnedForUpdate(existing.Annotations, hubID, hubNS.UID) {
		if existing.Annotations[AnnotationSourceHub] == "" ||
			existing.Annotations[AnnotationManagedBy] == "" {
			log.Info("conflict: pre-existing unmanaged RoleBinding; leaving alone",
				"spoke", spoke.Name, "namespace", hubNS.Name,
				"roleBinding", existing.Name)
			return nil
		}
		// Same name, this hub's markers, different source Namespace UID: hub
		// Namespace was recreated. GC skips expected names — replace in place.
		if ownedByThisHub(existing.Annotations, hubID) &&
			existing.Annotations[AnnotationSourceNamespaceUID] != "" &&
			existing.Annotations[AnnotationSourceNamespaceUID] != string(hubNS.UID) {
			return s.replaceSpokeMultiKueueRoleBinding(ctx, log, spoke, &existing, desired)
		}
		log.Info("keeping RoleBinding; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "namespace", hubNS.Name, "roleBinding", existing.Name,
			"ownerHub", existing.Annotations[AnnotationSourceHub],
			"managedBy", existing.Annotations[AnnotationManagedBy],
			"sourceUID", existing.Annotations[AnnotationSourceNamespaceUID],
			"wantUID", hubNS.UID)
		return nil
	}

	if multiKueueRoleBindingSpecEqual(&existing, desired) {
		return nil
	}

	// RoleBinding.roleRef is immutable on a real API server — delete+recreate.
	if existing.RoleRef != desired.RoleRef {
		return s.replaceSpokeMultiKueueRoleBinding(ctx, log, spoke, &existing, desired)
	}

	// ownedForUpdate requires managed-by / source-hub / source-namespace-uid, so
	// Annotations is non-nil on this path. Patch subjects/annotations only.
	original := existing.DeepCopy()
	patch := existing.DeepCopy()
	patch.Annotations[AnnotationManagedBy] = ManagedByValue
	patch.Annotations[AnnotationSourceHub] = hubID
	patch.Annotations[AnnotationSourceNamespaceUID] = string(hubNS.UID)
	patch.Subjects = append([]rbacv1.Subject(nil), desired.Subjects...)

	log.Info("reconciling spoke MultiKueue RoleBinding",
		"spoke", spoke.Name, "namespace", hubNS.Name,
		"roleBinding", MultiKueueWorkloadRoleBindingName)
	if err := spoke.Client.Patch(ctx, patch,
		client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("patch RoleBinding %s/%s on spoke %s: %w",
			hubNS.Name, MultiKueueWorkloadRoleBindingName, spoke.Name, err)
	}
	return nil
}

// requireSpokeMultiKueueWorkloadDeps fails closed when the ClusterRole or worker
// ServiceAccount is missing so we do not create a RoleBinding that grants nothing.
func (s *Syncer) requireSpokeMultiKueueWorkloadDeps(ctx context.Context, spoke Spoke) error {
	var clusterRole rbacv1.ClusterRole
	err := spoke.Client.Get(ctx, types.NamespacedName{Name: MultiKueueWorkloadClusterRoleName}, &clusterRole)
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("ClusterRole %s missing on spoke %s; apply multikueue spoke RBAC before tenant-sync",
			MultiKueueWorkloadClusterRoleName, spoke.Name)
	}
	if err != nil {
		return fmt.Errorf("get ClusterRole %s on spoke %s: %w",
			MultiKueueWorkloadClusterRoleName, spoke.Name, err)
	}

	var sa corev1.ServiceAccount
	err = spoke.Client.Get(ctx, types.NamespacedName{
		Name: MultiKueueServiceAccountName, Namespace: MultiKueueServiceAccountNamespace,
	}, &sa)
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("ServiceAccount %s/%s missing on spoke %s; apply multikueue spoke RBAC before tenant-sync",
			MultiKueueServiceAccountNamespace, MultiKueueServiceAccountName, spoke.Name)
	}
	if err != nil {
		return fmt.Errorf("get ServiceAccount %s/%s on spoke %s: %w",
			MultiKueueServiceAccountNamespace, MultiKueueServiceAccountName, spoke.Name, err)
	}
	return nil
}

func desiredSpokeMultiKueueRoleBinding(hubID, namespace string, hubNSUID types.UID) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      MultiKueueWorkloadRoleBindingName,
			Namespace: namespace,
			Annotations: map[string]string{
				AnnotationManagedBy:          ManagedByValue,
				AnnotationSourceHub:          hubID,
				AnnotationSourceNamespaceUID: string(hubNSUID),
			},
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     clusterRoleKind,
			Name:     MultiKueueWorkloadClusterRoleName,
		},
		Subjects: []rbacv1.Subject{{
			Kind:      rbacv1.ServiceAccountKind,
			Name:      MultiKueueServiceAccountName,
			Namespace: MultiKueueServiceAccountNamespace,
		}},
	}
}

func multiKueueRoleBindingSpecEqual(have, want *rbacv1.RoleBinding) bool {
	if have.RoleRef != want.RoleRef {
		return false
	}
	if len(have.Subjects) != len(want.Subjects) {
		return false
	}
	for i := range want.Subjects {
		if have.Subjects[i] != want.Subjects[i] {
			return false
		}
	}
	return have.Annotations[AnnotationManagedBy] == ManagedByValue &&
		have.Annotations[AnnotationSourceHub] == want.Annotations[AnnotationSourceHub] &&
		have.Annotations[AnnotationSourceNamespaceUID] == want.Annotations[AnnotationSourceNamespaceUID]
}

func roleBindingOwnedForUpdate(ann map[string]string, hubID string, hubNSUID types.UID) bool {
	return ownedByThisHub(ann, hubID) && ann[AnnotationSourceNamespaceUID] == string(hubNSUID)
}

func roleBindingOwnedForGC(ann map[string]string, hubID string) bool {
	return ownedByThisHub(ann, hubID) && ann[AnnotationSourceNamespaceUID] != ""
}

func (s *Syncer) replaceSpokeMultiKueueRoleBinding(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	existing *rbacv1.RoleBinding,
	desired *rbacv1.RoleBinding,
) error {
	if err := s.requireSpokeMultiKueueWorkloadDeps(ctx, spoke); err != nil {
		return err
	}
	log.Info("replacing spoke MultiKueue RoleBinding",
		"spoke", spoke.Name, "namespace", existing.Namespace, "roleBinding", existing.Name,
		"oldSourceUID", existing.Annotations[AnnotationSourceNamespaceUID],
		"newSourceUID", desired.Annotations[AnnotationSourceNamespaceUID],
		"oldRoleRef", existing.RoleRef.Name, "newRoleRef", desired.RoleRef.Name)
	uid := existing.UID
	if err := spoke.Client.Delete(ctx, existing, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete RoleBinding %s/%s on spoke %s for replace: %w",
			existing.Namespace, existing.Name, spoke.Name, err)
	}
	if err := spoke.Client.Create(ctx, desired); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create RoleBinding %s/%s on spoke %s after replace: %w",
				desired.Namespace, desired.Name, spoke.Name, err)
		}
		var current rbacv1.RoleBinding
		if err := spoke.Client.Get(ctx, types.NamespacedName{
			Name: desired.Name, Namespace: desired.Namespace,
		}, &current); err != nil {
			return fmt.Errorf("get RoleBinding %s/%s on spoke %s after replace AlreadyExists: %w",
				desired.Namespace, desired.Name, spoke.Name, err)
		}
		if !roleBindingOwnedForUpdate(current.Annotations, desired.Annotations[AnnotationSourceHub],
			types.UID(desired.Annotations[AnnotationSourceNamespaceUID])) {
			return fmt.Errorf("RoleBinding %s/%s on spoke %s exists after replace but ownership mismatch",
				desired.Namespace, desired.Name, spoke.Name)
		}
		if !multiKueueRoleBindingSpecEqual(&current, desired) {
			return fmt.Errorf("RoleBinding %s/%s on spoke %s exists after replace but spec mismatch",
				desired.Namespace, desired.Name, spoke.Name)
		}
	}
	return nil
}

// gcMultiKueueRoleBindingsInNamespace deletes the managed MultiKueue RoleBinding
// when the hub Namespace is gone (direct Get, no tenant selector). The binding
// is kept while the hub Namespace still exists — including unlabeled — so
// dispatch RBAC survives label churn the same way spoke Namespaces do.
//
// Callers only invoke this for spoke Namespaces that still carry this hub's
// ownership markers (same discovery gate as LocalQueue GC). Stripping those
// markers to preserve a Namespace also leaves a still-owned RoleBinding alone;
// Namespace orphan delete removes in-NS objects when the NS itself is deleted.
func (s *Syncer) gcMultiKueueRoleBindingsInNamespace(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
) error {
	var roleBinding rbacv1.RoleBinding
	err := spoke.Client.Get(ctx, types.NamespacedName{
		Name: MultiKueueWorkloadRoleBindingName, Namespace: namespace,
	}, &roleBinding)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get RoleBinding %s/%s on spoke %s: %w",
			namespace, MultiKueueWorkloadRoleBindingName, spoke.Name, err)
	}
	if !ownedByThisHub(roleBinding.Annotations, hubID) {
		return nil
	}
	return s.deleteSpokeMultiKueueRoleBindingIfOrphan(ctx, log, spoke, hubID, namespace, &roleBinding)
}

func (s *Syncer) deleteSpokeMultiKueueRoleBindingIfOrphan(
	ctx context.Context,
	log logr.Logger,
	spoke Spoke,
	hubID, namespace string,
	spokeRB *rbacv1.RoleBinding,
) error {
	var hubNS corev1.Namespace
	err := s.Hub.Get(ctx, types.NamespacedName{Name: namespace}, &hubNS)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		log.Info("skipping spoke RoleBinding delete; hub lookup failed",
			"spoke", spoke.Name, "namespace", namespace,
			"roleBinding", spokeRB.Name, "error", err.Error())
		return nil
	}

	if !roleBindingOwnedForGC(spokeRB.Annotations, hubID) {
		log.Info("skipping spoke RoleBinding delete; ownership markers incomplete or mismatched",
			"spoke", spoke.Name, "namespace", namespace, "roleBinding", spokeRB.Name,
			"ownerHub", spokeRB.Annotations[AnnotationSourceHub],
			"managedBy", spokeRB.Annotations[AnnotationManagedBy],
			"sourceUID", spokeRB.Annotations[AnnotationSourceNamespaceUID])
		return nil
	}

	log.Info("deleting orphan spoke MultiKueue RoleBinding",
		"spoke", spoke.Name, "namespace", namespace, "roleBinding", spokeRB.Name)
	uid := spokeRB.UID
	if err := spoke.Client.Delete(ctx, spokeRB, &client.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete RoleBinding %s/%s on spoke %s: %w",
			namespace, spokeRB.Name, spoke.Name, err)
	}
	return nil
}
