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

package multikueuetenantsync

import (
	"context"
	"fmt"
	"sync"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	crpredicate "sigs.k8s.io/controller-runtime/pkg/predicate"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/predicate"
	"github.com/konflux-ci/konflux-ci/operator/pkg/customization"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/operatorimage"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tenantsync"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// CRName is the singleton name for the KonfluxMultiKueueTenantSync CR.
	CRName = "konflux-multikueue-tenant-sync"
	// FieldManager is the field manager identifier for server-side apply.
	FieldManager = "konflux-multikueue-tenant-sync-controller"
	crKind       = "KonfluxMultiKueueTenantSync"

	cronJobName          = "tenant-sync"
	cronJobContainerName = "tenantsync"
	defaultSchedule      = "* * * * *"
	// defaultActiveDeadlineSeconds kills hung sync Jobs (Forbid + schedule).
	defaultActiveDeadlineSeconds int64 = 300 // 5 minutes
	tmpVolumeName                      = "tmp"
	tmpMountPath                       = "/tmp"
)

// CleanupGVKs lists types that can leave desired state and must be orphan-cleaned.
// Secret: orphan-clean legacy copy-* Secrets from before cross-namespace copy was removed.
// Role/RoleBinding: clean up former tenant-sync-secrets RBAC removed from manifests.
// Always-applied manifest objects are re-tracked every reconcile and do not need listing.
var CleanupGVKs = []schema.GroupVersionKind{
	{Group: "", Version: "v1", Kind: "Secret"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding"},
}

// ClusterScopedAllowList restricts which cluster-scoped orphans CleanupOrphans
// may delete. A nil value means allow-all for any cluster-scoped GVK that
// appears in CleanupGVKs (tracking.ClusterScopedAllowList.IsAllowed). This
// component only lists namespaced GVKs in CleanupGVKs, so nil is safe today;
// do not add a cluster-scoped GVK without setting an explicit allow list.
var ClusterScopedAllowList tracking.ClusterScopedAllowList

var tenantSyncNamespace = constant.MultiKueueTenantSyncNamespace

type manifestSource interface {
	GetForComponent(component manifests.Component) ([]client.Object, error)
}

// KonfluxMultiKueueTenantSyncReconciler reconciles a KonfluxMultiKueueTenantSync object.
type KonfluxMultiKueueTenantSyncReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// APIReader should be an uncached reader (mgr.GetAPIReader()) used to GET this
	// operator's Pod for image resolution. Falls back to Client when nil (tests).
	APIReader   client.Reader
	ObjectStore manifestSource

	imageMu       sync.Mutex
	operatorImage string
}

// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxmultikueuetenantsyncs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxmultikueuetenantsyncs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxmultikueuetenantsyncs/finalizers,verbs=update
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=namespaces,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=serviceaccounts,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles;clusterrolebindings,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,resourceNames=tenant-sync,verbs=bind;escalate
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,resourceNames=tenant-sync,verbs=bind

// Reconcile applies embedded manifests and passes the spoke kubeconfig label
// selector to the CronJob. The CronJob discovers spoke Secrets at runtime.
func (r *KonfluxMultiKueueTenantSyncReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	cr := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{}
	if err := r.Get(ctx, req.NamespacedName, cr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("Reconciling KonfluxMultiKueueTenantSync", "name", cr.Name)
	errHandler := condition.NewReconcileErrorHandler(log, r.Status(), cr, crKind)

	tc := tracking.NewClientWithOwnership(r.Client, tracking.OwnershipConfig{
		Owner:             cr,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.MultiKueueTenantSync),
		FieldManager:      FieldManager,
	})

	// Apply embedded manifests (Namespace, SA, RBAC, CronJob). The CronJob is
	// customized with the operator image and the spoke kubeconfig selector;
	// spoke Secret discovery happens inside the CronJob at runtime.
	if err := r.applyManifests(ctx, tc, &cr.Spec); err != nil {
		return errHandler.HandleApplyError(ctx, err)
	}

	if err := tc.CleanupOrphans(ctx, constant.KonfluxOwnerLabel, cr.Name, CleanupGVKs,
		tracking.WithClusterScopedAllowList(ClusterScopedAllowList)); err != nil {
		return errHandler.HandleCleanupError(ctx, err)
	}

	// TODO(https://github.com/konflux-ci/konflux-ci/issues/10772): Ready is
	// Deployment-centric; this CR owns a CronJob, so status can be vacuously
	// Ready. Share a CronJob readiness signal with segment-bridge and peers.
	if err := condition.UpdateComponentStatuses(ctx, r.Client, cr); err != nil {
		return errHandler.HandleStatusUpdateError(ctx, err)
	}

	if err := r.Status().Update(ctx, cr); err != nil {
		log.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	log.Info("Successfully reconciled KonfluxMultiKueueTenantSync")
	return ctrl.Result{}, nil
}

func (r *KonfluxMultiKueueTenantSyncReconciler) applyManifests(ctx context.Context, tc *tracking.Client, spec *konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec) error {
	objects, err := r.ObjectStore.GetForComponent(manifests.MultiKueueTenantSync)
	if err != nil {
		return fmt.Errorf("failed to get manifests for MultiKueueTenantSync: %w", err)
	}

	for _, obj := range objects {
		if cronJob, ok := obj.(*batchv1.CronJob); ok && cronJob.Name == cronJobName {
			img, err := r.cachedOperatorImage(ctx)
			if err != nil {
				return fmt.Errorf("failed to resolve operator image for CronJob: %w", err)
			}
			if err := customizeCronJob(cronJob, spec, img); err != nil {
				return fmt.Errorf("failed to customize CronJob %s: %w", cronJob.Name, err)
			}
		}
		if err := tc.ApplyOwned(ctx, obj); err != nil {
			return fmt.Errorf("failed to apply object %s/%s (%s): %w",
				obj.GetNamespace(), obj.GetName(), tracking.GetKind(obj), err)
		}
	}
	return nil
}

// cachedOperatorImage resolves this process's container image once and reuses it.
// Retries on each reconcile until success so transient GET failures do not stick.
func (r *KonfluxMultiKueueTenantSyncReconciler) cachedOperatorImage(ctx context.Context) (string, error) {
	r.imageMu.Lock()
	defer r.imageMu.Unlock()
	if r.operatorImage != "" {
		return r.operatorImage, nil
	}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	img, err := operatorimage.ResolveOwnWithRetry(ctx, reader, operatorimage.DefaultRetry)
	if err != nil {
		return "", err
	}
	r.operatorImage = img
	return img, nil
}

// customizeCronJob stamps the operator image, sets the spoke kubeconfig selector
// and optional CR fields (tenantSelector, spokeClusterQueue, activeDeadlineSeconds)
// on the CronJob. The CronJob discovers spoke kubeconfig Secrets at runtime via
// the selector — no volume mounts are injected by the operator.
func customizeCronJob(cj *batchv1.CronJob, spec *konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec, operatorImage string) error {
	if spec == nil {
		spec = &konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec{}
	}
	if operatorImage == "" {
		return fmt.Errorf("operator image is required to configure the tenant-sync CronJob")
	}

	// Ensure the CronJob is not suspended (clears prior manual or legacy suspend).
	resume := false
	cj.Spec.Suspend = &resume

	if spec.Schedule != "" {
		cj.Spec.Schedule = spec.Schedule
	} else if cj.Spec.Schedule == "" {
		cj.Spec.Schedule = defaultSchedule
	}

	podSpec := &cj.Spec.JobTemplate.Spec.Template.Spec
	idx := containerIndex(podSpec.Containers)
	if idx < 0 {
		return fmt.Errorf("container %q not found in CronJob", cronJobContainerName)
	}
	container := &podSpec.Containers[idx]
	container.Image = operatorImage

	// Rebuild args every reconcile so SSA does not keep stale selector/queue flags.
	// Omit optional flags when empty so the binary defaults apply.
	if err := setTenantSyncArgs(container, spec); err != nil {
		return err
	}

	deadline := defaultActiveDeadlineSeconds
	if spec.CronJob != nil && spec.CronJob.ActiveDeadlineSeconds != nil {
		deadline = *spec.CronJob.ActiveDeadlineSeconds
	}
	cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds = &deadline

	var containerSpec *konfluxv1alpha1.ContainerSpec
	if spec.CronJob != nil {
		containerSpec = spec.CronJob.ToContainerSpec()
	}
	return customization.ApplyCronJobContainerSpec(cj, cronJobContainerName, containerSpec)
}

func containerIndex(containers []corev1.Container) int {
	for i := range containers {
		if containers[i].Name == cronJobContainerName {
			return i
		}
	}
	return -1
}

// setTenantSyncArgs rebuilds the tenantsync container args from the CR.
// The CronJob discovers spoke kubeconfig Secrets at runtime via the
// --spoke-kubeconfig-selector flag. Optional CR fields append
// --tenant-selector / --spoke-cluster-queue when set.
func setTenantSyncArgs(container *corev1.Container, spec *konfluxv1alpha1.KonfluxMultiKueueTenantSyncSpec) error {
	selectorStr := spec.SpokeKubeconfigSelector
	if selectorStr == "" {
		selectorStr = tenantsync.DefaultSpokeKubeconfigSelector
	}
	args := []string{
		"--in-cluster",
		"--spoke-kubeconfig-selector=" + selectorStr,
	}
	if spec.TenantSelector != "" {
		if _, err := labels.Parse(spec.TenantSelector); err != nil {
			return fmt.Errorf("invalid tenantSelector %q: %w", spec.TenantSelector, err)
		}
		args = append(args, "--tenant-selector="+spec.TenantSelector)
	}
	if spec.SpokeClusterQueue != "" {
		args = append(args, "--spoke-cluster-queue="+spec.SpokeClusterQueue)
	}
	container.Args = args
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *KonfluxMultiKueueTenantSyncReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&konfluxv1alpha1.KonfluxMultiKueueTenantSync{}).
		Named("konfluxmultikueuetenantsync").
		Owns(&corev1.Namespace{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Secret{}).
		Owns(&batchv1.CronJob{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Owns(&rbacv1.ClusterRole{}).
		Owns(&rbacv1.ClusterRoleBinding{}).
		// Reconcile when spoke kubeconfig Secrets in tenant-sync change so the
		// CronJob picks up changes on the next scheduled run. The predicate
		// only filters handlers; the shared manager Secret informer is
		// already cluster-wide for peer controllers.
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapSpokeSecret),
			builder.WithPredicates(crpredicate.NewPredicateFuncs(func(o client.Object) bool {
				return o.GetNamespace() == tenantSyncNamespace
			}))).
		Complete(r)
}

func (r *KonfluxMultiKueueTenantSyncReconciler) mapSpokeSecret(_ context.Context, obj client.Object) []ctrl.Request {
	secret, ok := obj.(*corev1.Secret)
	if !ok || secret.Namespace != tenantSyncNamespace {
		return nil
	}
	// Any Secret change in tenant-sync could affect selector results.
	// CEL enforces the singleton name; enqueue it directly like other components.
	return []ctrl.Request{{NamespacedName: types.NamespacedName{Name: CRName}}}
}
