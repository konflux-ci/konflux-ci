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

package segmentbridge

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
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
	"github.com/konflux-ci/konflux-ci/operator/pkg/clusterinfo"
	"github.com/konflux-ci/konflux-ci/operator/pkg/customization"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/segment"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// CRName is the singleton name for the KonfluxSegmentBridge CR.
	CRName = "konflux-segment-bridge"
	// FieldManager is the field manager identifier for server-side apply.
	FieldManager = "konflux-segmentbridge-controller"
	// crKind is used in error messages to identify this CR type.
	crKind = "KonfluxSegmentBridge"

	// segmentBridgeNamespace is a local alias for constant.SegmentBridgeNamespace,
	// used throughout this package (including tests) for brevity.
	segmentBridgeNamespace  = constant.SegmentBridgeNamespace
	segmentBridgeSecretName = "segment-bridge-config"

	// cronJobName is the name of the segment-bridge CronJob resource.
	cronJobName = "segment-bridge"
	// cronJobContainerName is the name of the segment-bridge container within the CronJob.
	cronJobContainerName = "segment-bridge"
	// sumoResourceName is shared by the upstream Sumo CronJob and its RBAC.
	sumoResourceName = "segment-bridge-sumo"

	// tektonResultsAPIAddrK8s is the in-cluster gRPC address of the Tekton Results
	// API on vanilla Kubernetes (targetNamespace=tekton-pipelines).
	tektonResultsAPIAddrK8s = "tekton-results-api-service.tekton-pipelines.svc.cluster.local:8080"
	// tektonResultsAPIAddrOpenShift is the in-cluster gRPC address of the Tekton
	// Results API on OpenShift (targetNamespace=openshift-pipelines).
	tektonResultsAPIAddrOpenShift = "tekton-results-api-service.openshift-pipelines.svc.cluster.local:8080"
)

// SegmentBridgeCleanupGVKs defines which resource types should be cleaned up when they are
// no longer part of the desired state. Only optional/conditional resources are listed here.
// The optional Sumo CronJob and its dedicated access are removed when disabled.
var SegmentBridgeCleanupGVKs = []schema.GroupVersionKind{
	batchv1.SchemeGroupVersion.WithKind("CronJob"),
	corev1.SchemeGroupVersion.WithKind("ServiceAccount"),
	rbacv1.SchemeGroupVersion.WithKind("ClusterRole"),
	rbacv1.SchemeGroupVersion.WithKind("ClusterRoleBinding"),
}

// SegmentBridgeClusterScopedAllowList restricts which cluster-scoped resources can be deleted
// during orphan cleanup to the optional Sumo role and binding.
var SegmentBridgeClusterScopedAllowList = tracking.ClusterScopedAllowList{
	rbacv1.SchemeGroupVersion.WithKind("ClusterRole"):        sets.New(sumoResourceName),
	rbacv1.SchemeGroupVersion.WithKind("ClusterRoleBinding"): sets.New(sumoResourceName),
}

// manifestSource is the narrow slice of *manifests.ObjectStore's API that this
// reconciler needs. Depending on this interface (rather than the concrete type)
// lets tests inject manifest-loading and object-shape failures directly, so the
// error-handling branches in applyManifests are exercised for real instead of
// being structurally unreachable through the always-succeeding embedded manifests.
type manifestSource interface {
	GetForComponent(component manifests.Component) ([]client.Object, error)
}

// KonfluxSegmentBridgeReconciler reconciles a KonfluxSegmentBridge object
type KonfluxSegmentBridgeReconciler struct {
	client.Client
	Scheme      *runtime.Scheme
	ObjectStore manifestSource
	ClusterInfo *clusterinfo.Info
}

// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxsegmentbridges,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxsegmentbridges/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxsegmentbridges/finalizers,verbs=update
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=namespaces,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=serviceaccounts,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles;clusterrolebindings,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,resourceNames=segment-bridge;segment-bridge-sumo,verbs=bind;escalate
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,resourceNames=segment-bridge;segment-bridge-sumo,verbs=bind

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *KonfluxSegmentBridgeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	segmentBridge := &konfluxv1alpha1.KonfluxSegmentBridge{}
	if err := r.Get(ctx, req.NamespacedName, segmentBridge); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("Reconciling KonfluxSegmentBridge", "name", segmentBridge.Name)

	errHandler := condition.NewReconcileErrorHandler(log, r.Status(), segmentBridge, crKind)

	tc := tracking.NewClientWithOwnership(r.Client, tracking.OwnershipConfig{
		Owner:             segmentBridge,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.SegmentBridge),
		FieldManager:      FieldManager,
	})

	if err := r.applyManifests(ctx, tc, segmentBridge.Spec); err != nil {
		return errHandler.HandleApplyError(ctx, err)
	}

	// Missing hourly credentials must still allow disabled optional jobs to be cleaned up.
	secretErr := r.reconcileSegmentBridgeSecret(ctx, tc, &segmentBridge.Spec)
	if err := tc.CleanupOrphans(ctx, constant.KonfluxOwnerLabel, segmentBridge.Name, SegmentBridgeCleanupGVKs,
		tracking.WithClusterScopedAllowList(SegmentBridgeClusterScopedAllowList)); err != nil {
		return errHandler.HandleCleanupError(ctx, err)
	}
	if secretErr != nil {
		return errHandler.HandleWithReason(ctx, secretErr, condition.ReasonSecretCreationFailed, "reconcile segment-bridge secret")
	}

	if err := condition.UpdateComponentStatuses(ctx, r.Client, segmentBridge); err != nil {
		return errHandler.HandleStatusUpdateError(ctx, err)
	}

	if err := r.Status().Update(ctx, segmentBridge); err != nil {
		log.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	log.Info("Successfully reconciled KonfluxSegmentBridge")
	return ctrl.Result{}, nil
}

// applyManifests loads and applies all embedded manifests to the cluster using the tracking client.
func (r *KonfluxSegmentBridgeReconciler) applyManifests(ctx context.Context, tc *tracking.Client, spec konfluxv1alpha1.KonfluxSegmentBridgeSpec) error {
	objects, err := r.ObjectStore.GetForComponent(manifests.SegmentBridge)
	if err != nil {
		return fmt.Errorf("failed to get parsed manifests for SegmentBridge: %w", err)
	}

	for _, obj := range objects {
		if obj.GetName() == sumoResourceName && (spec.Sumo == nil || !spec.Sumo.Enabled) {
			continue
		}
		if cronJob, ok := obj.(*batchv1.CronJob); ok {
			switch cronJob.Name {
			case sumoResourceName:
				cronJob.Spec.Suspend = ptr.To(spec.Sumo.Suspend)
			case cronJobName:
				if err := applySegmentBridgeCronJobCustomizations(cronJob, spec); err != nil {
					return fmt.Errorf("failed to apply customizations to CronJob %s: %w", cronJob.Name, err)
				}
			}
		}

		if err := tc.ApplyOwned(ctx, obj); err != nil {
			return fmt.Errorf("failed to apply object %s/%s (%s) from %s: %w",
				obj.GetNamespace(), obj.GetName(), tracking.GetKind(obj), manifests.SegmentBridge, err)
		}
	}
	return nil
}

// applySegmentBridgeCronJobCustomizations applies user-defined resource and env overrides
// to the segment-bridge CronJob container. Env overrides are appended on top of the
// container's existing env and do not affect the envFrom Secret reference that supplies
// SEGMENT_WRITE_KEY, SEGMENT_BATCH_API, TEKTON_RESULTS_API_ADDR, and TEKTON_LIMIT. An env
// override that happens to reuse one of those names takes precedence over the Secret-sourced value, per
// standard Kubernetes container env-vs-envFrom precedence rules.
func applySegmentBridgeCronJobCustomizations(cj *batchv1.CronJob, spec konfluxv1alpha1.KonfluxSegmentBridgeSpec) error {
	return customization.ApplyCronJobContainerSpec(cj, cronJobContainerName, spec.CronJob)
}

// tektonResultsAPIAddr returns the in-cluster gRPC address of the Tekton Results API.
// On OpenShift the Tekton namespace is openshift-pipelines; everywhere else it is
// tekton-pipelines. The same logic is used by the UI proxy (see proxy.yaml).
func (r *KonfluxSegmentBridgeReconciler) tektonResultsAPIAddr() string {
	if r.ClusterInfo != nil && r.ClusterInfo.IsOpenShift() {
		return tektonResultsAPIAddrOpenShift
	}
	return tektonResultsAPIAddrK8s
}

// reconcileSegmentBridgeSecret creates the Secret in the segment-bridge namespace that the
// CronJob reads via envFrom. Always contains TEKTON_RESULTS_API_ADDR (in-cluster gRPC
// endpoint), SEGMENT_WRITE_KEY, and SEGMENT_BATCH_API.
//
// Key resolution precedence:
//  1. CR inline spec.segmentKey (explicit override, e.g. local/self-deployed Konflux)
//  2. spec.segmentKeySecretRef (Vault-backed secret, e.g. staging/production)
//  3. Empty -- Secret is still created so the CronJob can reach the Results API;
//     the segment-bridge scripts handle the missing key gracefully by skipping the
//     upload step.
func (r *KonfluxSegmentBridgeReconciler) reconcileSegmentBridgeSecret(ctx context.Context, tc *tracking.Client, spec *konfluxv1alpha1.KonfluxSegmentBridgeSpec) error {
	log := logf.FromContext(ctx)

	var secretKey string
	if spec.GetSegmentKey() == "" {
		var err error
		secretKey, err = segment.ResolveWriteKeySecretRef(ctx, r.Client, segmentBridgeNamespace, spec.GetSegmentKeySecretRef())
		if err != nil {
			return fmt.Errorf("failed to resolve segmentKeySecretRef: %w", err)
		}
	}

	segmentKey, source := segment.ResolveWriteKey(spec.GetSegmentKey(), secretKey)
	segment.LogWriteKeyResolution(log, segmentKey, source)

	batchURL, err := url.JoinPath(spec.GetSegmentAPIURL(), "batch")
	if err != nil {
		return fmt.Errorf("invalid segment API URL: %w", err)
	}

	data := map[string]string{
		"TEKTON_RESULTS_API_ADDR": r.tektonResultsAPIAddr(),
		"SEGMENT_WRITE_KEY":       segmentKey,
		"SEGMENT_BATCH_API":       batchURL,
		"TEKTON_LIMIT":            strconv.Itoa(spec.GetTektonLimit()),
	}

	secret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Secret",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      segmentBridgeSecretName,
			Namespace: segmentBridgeNamespace,
		},
		StringData: data,
	}

	log.V(1).Info("Applying segment-bridge Secret", "name", secret.Name, "namespace", secret.Namespace, "hasWriteKey", segmentKey != "")
	if err := tc.ApplyOwned(ctx, secret); err != nil {
		return fmt.Errorf("failed to apply Secret: %w", err)
	}
	return nil
}

// mapSegmentKeySecretToSegmentBridge maps external Segment write-key Secret
// changes to the singleton KonfluxSegmentBridge reconcile request.
func (r *KonfluxSegmentBridgeReconciler) mapSegmentKeySecretToSegmentBridge(
	ctx context.Context,
	obj client.Object,
) []ctrl.Request {
	secret, ok := obj.(*corev1.Secret)
	if !ok || secret.GetNamespace() != segmentBridgeNamespace {
		return nil
	}

	sb := &konfluxv1alpha1.KonfluxSegmentBridge{}
	if err := r.Get(ctx, client.ObjectKey{Name: CRName}, sb); err != nil {
		return nil
	}

	ref := sb.Spec.GetSegmentKeySecretRef()
	if ref == nil || ref.Name != secret.GetName() {
		return nil
	}

	return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
}

// SetupWithManager sets up the controller with the Manager.
func (r *KonfluxSegmentBridgeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&konfluxv1alpha1.KonfluxSegmentBridge{}).
		Named("konfluxsegmentbridge").
		Owns(&corev1.Namespace{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Secret{}).
		Owns(&batchv1.CronJob{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&rbacv1.ClusterRole{}).
		Owns(&rbacv1.ClusterRoleBinding{}).
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapSegmentKeySecretToSegmentBridge),
			builder.WithPredicates(
				crpredicate.NewPredicateFuncs(func(o client.Object) bool {
					return o.GetNamespace() == segmentBridgeNamespace
				}),
			)).
		Complete(r)
}
