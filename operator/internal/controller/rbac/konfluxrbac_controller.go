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

package rbac

import (
	"context"
	"fmt"

	securityv1 "github.com/openshift/api/security/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/pkg/clusterinfo"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// CRName is the singleton name for the KonfluxRBAC CR.
	CRName = "konflux-rbac"
	// FieldManager is the field manager identifier for server-side apply.
	FieldManager = "konflux-rbac-controller"
	// crKind is used in error messages to identify this CR type.
	crKind = "KonfluxRBAC"

	// integrationRunnerJobsClusterRoleName is spoke-only; orphan-cleaned when
	// installationType is not spoke.
	integrationRunnerJobsClusterRoleName = "konflux-integration-runner-jobs"
)

// RBACCleanupGVKs lists resource types that may be skipped during apply (spoke-only
// ClusterRoles) and must be removed when they leave the desired state.
// SecurityContextConstraints are intentionally omitted: appstudio-pipelines-scc is
// applied for both standard and spoke on OpenShift (not installation-type gated), so
// there is nothing to orphan-clean by install type. Revisit only if the SCC becomes
// conditional; until then prefer SSA self-heal over allowlisted cluster-scoped deletes.
var RBACCleanupGVKs = []schema.GroupVersionKind{
	rbacv1.SchemeGroupVersion.WithKind("ClusterRole"),
}

// RBACClusterScopedAllowList restricts which cluster-scoped resources can be deleted
// during orphan cleanup. Only conditionally applied ClusterRoles are listed; always-
// applied user-action / runner ClusterRoles stay tracked and are never orphan-deleted.
var RBACClusterScopedAllowList = tracking.ClusterScopedAllowList{
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}: sets.New(
		integrationRunnerJobsClusterRoleName,
	),
}

// KonfluxRBACReconciler reconciles a KonfluxRBAC object
type KonfluxRBACReconciler struct {
	client.Client
	Scheme      *runtime.Scheme
	ObjectStore *manifests.ObjectStore
	ClusterInfo *clusterinfo.Info
}

// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxrbacs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxrbacs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxrbacs/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=list
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,resourceNames=appstudio-pipelines-runner;konflux-admin-user-actions-batch;konflux-admin-user-actions-core;konflux-admin-user-actions-extra;konflux-builder-bot-actions;konflux-contributor-user-actions-core;konflux-contributor-user-actions-extra;konflux-integration-runner;konflux-integration-runner-jobs;konflux-kueue-visibility;konflux-maintainer-user-actions-core;konflux-maintainer-user-actions-extra;konflux-releaser-bot-actions;konflux-self-access-reviewer;konflux-viewer-user-actions-core;konflux-viewer-user-actions-extra,verbs=escalate
// SCC privileges match the prior Build Service KONFLUX-15487 split: create/list/watch
// must be unscoped (object may not exist yet; informer watches the type). Mutating
// verbs are limited to appstudio-pipelines-scc. Named delete is required to set or
// clear ownerReferences (API server rule) for upgrade adoption and ApplyOwned;
// RBAC still does not orphan-clean SCCs via CleanupOrphans.
// +kubebuilder:rbac:groups=security.openshift.io,resources=securitycontextconstraints,verbs=create;list;watch
// +kubebuilder:rbac:groups=security.openshift.io,resources=securitycontextconstraints,resourceNames=appstudio-pipelines-scc,verbs=get;patch;delete

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *KonfluxRBACReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	konfluxRBAC := &konfluxv1alpha1.KonfluxRBAC{}
	if err := r.Get(ctx, req.NamespacedName, konfluxRBAC); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("Reconciling KonfluxRBAC", "name", konfluxRBAC.Name)

	errHandler := condition.NewReconcileErrorHandler(log, r.Status(), konfluxRBAC, crKind)

	tc := tracking.NewClientWithOwnership(r.Client, tracking.OwnershipConfig{
		Owner:             konfluxRBAC,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.RBAC),
		FieldManager:      FieldManager,
	})

	installType := konfluxRBAC.Spec.GetInstallationType()
	if err := r.applyManifests(ctx, tc, konfluxRBAC, installType); err != nil {
		return errHandler.HandleApplyError(ctx, err)
	}

	if err := tc.CleanupOrphans(ctx, constant.KonfluxOwnerLabel, konfluxRBAC.Name, RBACCleanupGVKs,
		tracking.WithClusterScopedAllowList(RBACClusterScopedAllowList)); err != nil {
		return errHandler.HandleCleanupError(ctx, err)
	}

	if err := condition.UpdateComponentStatuses(ctx, r.Client, konfluxRBAC); err != nil {
		return errHandler.HandleStatusUpdateError(ctx, err)
	}

	if err := r.Status().Update(ctx, konfluxRBAC); err != nil {
		log.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	log.Info("Successfully reconciled KonfluxRBAC", "installationType", installType)
	return ctrl.Result{}, nil
}

// applyManifests loads and applies embedded RBAC manifests, skipping objects
// that do not match the current installation type and OpenShift-only SCCs on
// plain Kubernetes.
func (r *KonfluxRBACReconciler) applyManifests(
	ctx context.Context,
	tc *tracking.Client,
	owner *konfluxv1alpha1.KonfluxRBAC,
	installType konfluxv1alpha1.InstallationType,
) error {
	log := logf.FromContext(ctx)
	objects, err := r.ObjectStore.GetForComponent(manifests.RBAC)
	if err != nil {
		return fmt.Errorf("failed to get manifests for RBAC: %w", err)
	}

	for _, obj := range objects {
		if !kubernetes.ObjectAllowedForInstallationType(obj, installType) {
			log.V(1).Info("Skipping object not allowed for installation type",
				"kind", tracking.GetKind(obj),
				"name", obj.GetName(),
				"installationType", installType,
			)
			continue
		}

		if _, isSCC := obj.(*securityv1.SecurityContextConstraints); isSCC {
			if r.ClusterInfo == nil || !r.ClusterInfo.IsOpenShift() {
				log.V(1).Info("Skipping OpenShift-specific resource: not running on OpenShift",
					"kind", "SecurityContextConstraints",
					"name", obj.GetName(),
				)
				continue
			}
		}

		// Upgrade adoption: strip allowlisted Build/Integration controller
		// ownerRefs (and stale same-name KonfluxRBAC UIDs) before ApplyOwned
		// (SSA would otherwise create two controller:true refs and the API
		// rejects the patch).
		if err := releaseLegacyControllerOwner(ctx, r.Client, owner, obj); err != nil {
			return err
		}

		if err := tc.ApplyOwned(ctx, obj); err != nil {
			return fmt.Errorf("failed to apply object %s/%s (%s) from %s: %w",
				obj.GetNamespace(), obj.GetName(), tracking.GetKind(obj), manifests.RBAC, err)
		}
	}
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *KonfluxRBACReconciler) SetupWithManager(mgr ctrl.Manager) error {
	controllerBuilder := ctrl.NewControllerManagedBy(mgr).
		For(&konfluxv1alpha1.KonfluxRBAC{}).
		Named("konfluxrbac").
		Owns(&rbacv1.ClusterRole{})

	if r.ClusterInfo != nil && r.ClusterInfo.IsOpenShift() {
		controllerBuilder = controllerBuilder.Owns(&securityv1.SecurityContextConstraints{})
	}

	return controllerBuilder.Complete(r)
}
