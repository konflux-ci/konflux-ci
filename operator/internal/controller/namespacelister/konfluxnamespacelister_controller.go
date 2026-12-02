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

package namespacelister

import (
	"context"
	"fmt"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/common"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/predicate"
	"github.com/konflux-ci/konflux-ci/operator/pkg/customization"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// CRName is the singleton name for the KonfluxNamespaceLister CR.
	CRName = "konflux-namespace-lister"
	// FieldManager is the field manager identifier for server-side apply.
	FieldManager = "konflux-namespacelister-controller"
	// crKind is used in error messages to identify this CR type.
	crKind = "KonfluxNamespaceLister"

	namespaceListerNamespace          = "namespace-lister"
	namespaceListerTLSSecretName      = "namespace-lister-tls"
	namespaceListerServiceMonitorName = "namespace-lister"
	namespaceListerContainerName      = "namespace-lister"
	namespaceListerMetricsReaderRole  = "namespace-lister-metrics-reader"
	namespaceListerMetricsReaderCRB   = "prometheus-namespace-lister-metrics-reader"

	argEnableMetrics  = "-enable-metrics"
	argDisableMetrics = "-enable-metrics=false"
	argMetricsAddress = "-metrics-address=:9100"

	envCacheResyncPeriod = "CACHE_RESYNC_PERIOD"
	envLogLevel          = "LOG_LEVEL"
)

// logLevelToEnvValue maps the CRD enum to the integer value the upstream namespace-lister expects.
var logLevelToEnvValue = map[konfluxv1alpha1.LogLevel]string{
	konfluxv1alpha1.LogLevelDebug: "-4",
	konfluxv1alpha1.LogLevelInfo:  "0",
	konfluxv1alpha1.LogLevelWarn:  "4",
	konfluxv1alpha1.LogLevelError: "8",
}

// resolveLogLevelEnvValue converts a LogLevel to the env var value.
// Returns ("", nil) when level is empty (field omitted), the mapped value when
// known, or an error for unrecognised non-empty values.
func resolveLogLevelEnvValue(level konfluxv1alpha1.LogLevel) (string, error) {
	if level == "" {
		return "", nil
	}
	v, ok := logLevelToEnvValue[level]
	if !ok {
		return "", fmt.Errorf("unsupported logLevel %q", level)
	}
	return v, nil
}

// NamespaceListerCleanupGVKs defines which resource types should be cleaned up when they are
// no longer part of the desired state. Metrics scrape resources may be skipped during apply
// (componentMetrics disabled) or removed across releases while metrics stay enabled.
var NamespaceListerCleanupGVKs = append([]schema.GroupVersionKind(nil), kubernetes.ComponentMetricsOrphanCleanupGVKs...)

// NamespaceListerClusterScopedAllowList restricts which cluster-scoped resources can be deleted
// during orphan cleanup. Only metrics scrape ClusterRoles and ClusterRoleBindings are listed;
// other cluster-scoped RBAC managed by this controller is always applied and stays tracked.
var NamespaceListerClusterScopedAllowList = tracking.ClusterScopedAllowList{
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}: sets.New(
		namespaceListerMetricsReaderRole,
	),
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}: sets.New(
		namespaceListerMetricsReaderCRB,
	),
}

// KonfluxNamespaceListerReconciler reconciles a KonfluxNamespaceLister object
type KonfluxNamespaceListerReconciler struct {
	client.Client
	Scheme              *runtime.Scheme
	ObjectStore         *manifests.ObjectStore
	TokenCreator        kubernetes.TokenCreator
	Clock               clock.Clock
	TokenRotationEvents <-chan event.TypedGenericEvent[client.Object]
	// SecretReader loads metrics TLS Secrets; prefer mgr.GetAPIReader() to avoid stale cache.
	SecretReader client.Reader
}

// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxnamespacelisters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxnamespacelisters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxnamespacelisters/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=namespaces,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=services;serviceaccounts,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=serviceaccounts/token,verbs=create
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles;clusterrolebindings,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,resourceNames=namespace-lister-authorizer;namespace-lister-metrics-auth-role;namespace-lister-metrics-reader,verbs=bind;escalate
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,resourceNames=namespace-lister-authorizer;namespace-lister-metrics-auth-rolebinding;prometheus-namespace-lister-metrics-reader,verbs=bind
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=monitoring.coreos.com,resources=servicemonitors,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;patch;delete

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.19.0/pkg/reconcile
func (r *KonfluxNamespaceListerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// Fetch the KonfluxNamespaceLister instance
	konfluxNamespaceLister := &konfluxv1alpha1.KonfluxNamespaceLister{}
	if err := r.Get(ctx, req.NamespacedName, konfluxNamespaceLister); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("Reconciling KonfluxNamespaceLister", "name", konfluxNamespaceLister.Name)

	// Create error handler for consistent error reporting
	errHandler := condition.NewReconcileErrorHandler(log, r.Status(), konfluxNamespaceLister, crKind)

	effectiveNamespace, err := manifests.EffectiveNamespace(
		konfluxNamespaceLister.Spec.NamespacePrefix, namespaceListerNamespace)
	if err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonNamespaceCreationFailed, "resolve namespace-lister namespace")
	}

	// Create a tracking client with ownership config for this reconcile.
	tc := tracking.NewClientWithOwnership(r.Client, tracking.OwnershipConfig{
		Owner:             konfluxNamespaceLister,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.NamespaceLister),
		FieldManager:      FieldManager,
		NamespacePrefix:   konfluxNamespaceLister.Spec.NamespacePrefix,
	})

	// Apply all embedded manifests
	if err := r.applyManifests(ctx, tc, konfluxNamespaceLister, effectiveNamespace); err != nil {
		return errHandler.HandleApplyError(ctx, err)
	}

	scrapeResult := reconcile.Result{}
	if konfluxNamespaceLister.Spec.ComponentMetrics.IsEnabled() && r.TokenCreator != nil {
		scraper := kubernetes.OperandMetricsScraperSA(effectiveNamespace)
		var scrapeErr error
		scrapeResult, scrapeErr = common.ReconcilePrometheusScrapeToken(ctx, common.ScrapeTokenReconcilerConfig{
			Client:               r.Client,
			SecretReader:         r.SecretReader,
			Clock:                r.Clock,
			TokenCreator:         r.TokenCreator,
			Scraper:              scraper,
			OperandNamespace:     effectiveNamespace,
			ServiceMonitorName:   namespaceListerServiceMonitorName,
			MetricsTLSSecretName: namespaceListerTLSSecretName,
			Apply: func(applyCtx context.Context, secret *corev1.Secret) error {
				return tc.ApplyOwned(applyCtx, secret)
			},
			ApplyServiceMonitor: func(applyCtx context.Context) error {
				objects, storeErr := r.ObjectStore.GetForComponentWithNamespacePrefix(manifests.NamespaceLister, konfluxNamespaceLister.Spec.NamespacePrefix)
				if storeErr != nil {
					return fmt.Errorf("get manifests for ServiceMonitor apply: %w", storeErr)
				}
				sm, ok := common.OperandServiceMonitorFromObjects(objects, effectiveNamespace, namespaceListerServiceMonitorName)
				if !ok {
					return fmt.Errorf("operand ServiceMonitor %s/%s not found in embedded manifests",
						effectiveNamespace, namespaceListerServiceMonitorName)
				}
				if err := common.ApplyMetricsScraperBindingSubjects(effectiveNamespace, sm); err != nil {
					return fmt.Errorf("apply metrics scraper binding subjects for ServiceMonitor: %w", err)
				}
				return tc.ApplyOwned(applyCtx, sm)
			},
		})
		if scrapeErr != nil {
			return errHandler.HandleWithReason(ctx, scrapeErr, condition.ReasonApplyFailed, "reconcile prometheus scrape token")
		}
	}

	// Cleanup orphaned resources
	if err := tc.CleanupOrphans(ctx, constant.KonfluxOwnerLabel, konfluxNamespaceLister.Name, NamespaceListerCleanupGVKs,
		tracking.WithClusterScopedAllowList(NamespaceListerClusterScopedAllowList)); err != nil {
		return errHandler.HandleCleanupError(ctx, err)
	}

	// Check the status of owned deployments and update KonfluxNamespaceLister status
	if err := condition.UpdateComponentStatuses(ctx, r.Client, konfluxNamespaceLister); err != nil {
		return errHandler.HandleStatusUpdateError(ctx, err)
	}

	// Update status
	if err := r.Status().Update(ctx, konfluxNamespaceLister); err != nil {
		log.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	log.Info("Successfully reconciled KonfluxNamespaceLister")
	return scrapeResult, nil
}

// applyManifests loads and applies all embedded manifests to the cluster using the tracking client.
// Manifests are parsed once and cached; deep copies are used during reconciliation.
func (r *KonfluxNamespaceListerReconciler) applyManifests(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.KonfluxNamespaceLister, namespace string) error {
	log := logf.FromContext(ctx)

	metricsEnabled := owner.Spec.ComponentMetrics.IsEnabled()
	deferServiceMonitor := metricsEnabled && r.TokenCreator != nil

	objects, err := r.ObjectStore.GetForComponentWithNamespacePrefix(manifests.NamespaceLister, owner.Spec.NamespacePrefix)
	if err != nil {
		return fmt.Errorf("failed to get parsed manifests for NamespaceLister: %w", err)
	}

	for _, obj := range objects {
		// Deferred ServiceMonitor apply: skip operand SM until ReconcilePrometheusScrapeToken
		// applies it after prometheus-scrape-token is readable and metrics TLS verifies.
		if deferServiceMonitor && kubernetes.IsComponentMetricsServiceMonitor(obj) {
			log.V(2).Info("Deferring operand ServiceMonitor apply until scrape token and metrics TLS are ready",
				"kind", tracking.GetKind(obj),
				"name", obj.GetName(),
				"namespace", obj.GetNamespace(),
			)
			continue
		}
		if !metricsEnabled && kubernetes.IsComponentMetricsScrapeResource(obj) {
			log.V(1).Info("Skipping component metrics scrape resource",
				"kind", tracking.GetKind(obj),
				"name", obj.GetName(),
				"namespace", obj.GetNamespace(),
			)
			continue
		}

		// Apply customizations for deployments
		if deployment, ok := obj.(*appsv1.Deployment); ok {
			if err := applyNamespaceListerCustomizations(deployment, owner.Spec); err != nil {
				return fmt.Errorf("failed to apply customizations to deployment %s: %w", deployment.Name, err)
			}
		}

		if err := common.ApplyMetricsScraperBindingSubjects(namespace, obj); err != nil {
			return fmt.Errorf("apply metrics scraper binding subjects for %s: %w", obj.GetName(), err)
		}

		// Apply with ownership using the tracking client
		if err := tc.ApplyOwned(ctx, obj); err != nil {
			return fmt.Errorf("failed to apply object %s/%s (%s) from %s: %w",
				obj.GetNamespace(), obj.GetName(), tracking.GetKind(obj), manifests.NamespaceLister, err)
		}
	}
	return nil
}

// applyNamespaceListerCustomizations applies user-defined customizations to the namespace-lister deployment.
func applyNamespaceListerCustomizations(deployment *appsv1.Deployment, spec konfluxv1alpha1.KonfluxNamespaceListerSpec) error {
	var containerSpec *konfluxv1alpha1.ContainerSpec
	if spec.NamespaceLister != nil {
		if spec.NamespaceLister.Replicas > 0 {
			deployment.Spec.Replicas = &spec.NamespaceLister.Replicas
		}
		containerSpec = spec.NamespaceLister.NamespaceLister
	}

	logLevelValue, err := resolveLogLevelEnvValue(spec.LogLevel)
	if err != nil {
		return fmt.Errorf("invalid namespace-lister spec: %w", err)
	}

	containerOpts := []customization.ContainerOption{
		customization.FromContainerSpec(containerSpec),
		customization.WithOptionalEnvOverride(envCacheResyncPeriod, spec.CacheResyncPeriod),
		customization.WithOptionalEnvOverride(envLogLevel, logLevelValue),
	}

	podOpts := []customization.PodOverlayOption{
		customization.WithContainerOpts(namespaceListerContainerName, customization.DeploymentContext{}, containerOpts...),
	}
	if spec.ComponentMetrics.IsEnabled() {
		podOpts = append(podOpts,
			customization.WithArgReplace(namespaceListerContainerName, argEnableMetrics, argMetricsAddress),
		)
	} else {
		podOpts = append(podOpts,
			customization.WithArgReplace(namespaceListerContainerName, argDisableMetrics),
		)
	}

	return customization.NewPodOverlay(podOpts...).ApplyToDeployment(deployment)
}

// SetupWithManager sets up the controller with the Manager.
func (r *KonfluxNamespaceListerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	controllerBuilder := ctrl.NewControllerManagedBy(mgr).
		For(&konfluxv1alpha1.KonfluxNamespaceLister{}).
		Named("konfluxnamespacelister").
		// Use predicates to filter out unnecessary updates and prevent reconcile loops
		// Deployments: watch spec changes AND readiness status changes
		Owns(&appsv1.Deployment{}, builder.WithPredicates(predicate.DeploymentReadinessPredicate)).
		Owns(&corev1.Service{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Namespace{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&rbacv1.ClusterRole{}).
		Owns(&rbacv1.ClusterRoleBinding{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Owns(&certmanagerv1.Certificate{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate))

	if r.TokenCreator != nil {
		controllerBuilder = controllerBuilder.Owns(
			&corev1.Secret{},
			builder.WithPredicates(predicate.PrometheusScrapeTokenSecretPredicate),
		)
		if sm, ok := common.OperandServiceMonitorWatchObjectIfInstalled(mgr.GetRESTMapper()); ok {
			controllerBuilder = controllerBuilder.Owns(sm)
		}
		// namespace-lister-tls is created by cert-manager (not CR ownerRefs).
		controllerBuilder = controllerBuilder.Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: CRName}}}
			}),
			builder.WithPredicates(predicate.MetricsTLSSecretNamedPredicate(namespaceListerTLSSecretName)),
		)
	}
	if r.TokenRotationEvents != nil && r.TokenCreator != nil {
		controllerBuilder = controllerBuilder.WatchesRawSource(source.Channel(
			r.TokenRotationEvents,
			handler.EnqueueRequestsFromMapFunc(func(_ context.Context, _ client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: CRName}}}
			}),
		))
	}

	return controllerBuilder.Complete(r)
}
