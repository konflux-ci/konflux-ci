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

package imagecontroller

import (
	"context"
	"fmt"
	"path/filepath"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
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
	crdhandler "github.com/konflux-ci/konflux-ci/operator/internal/controller/handler"
	"github.com/konflux-ci/konflux-ci/operator/internal/predicate"
	"github.com/konflux-ci/konflux-ci/operator/pkg/clusterinfo"
	"github.com/konflux-ci/konflux-ci/operator/pkg/customization"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// CRName is the singleton name for the KonfluxImageController CR.
	CRName = "konflux-image-controller"
	// FieldManager is the field manager identifier for server-side apply.
	FieldManager = "konflux-imagecontroller-controller"
	// crKind is used in error messages to identify this CR type.
	crKind = "KonfluxImageController"

	controllerManagerDeploymentName = "image-controller-controller-manager"
	managerContainerName            = "manager"

	quayCABundleVolumeName     = "quay-ca-bundle"
	quayCABundleMountPath      = "/etc/ssl/certs/quay-ca"
	quayAdditionalCAEnvVar     = "QUAY_ADDITIONAL_CA"
	defaultQuayCAConfigMapName = "quay-ca-bundle"

	imagePrunerCronJobName            = "image-controller-image-pruner-cronjob"
	imagePrunerContainerName          = "image-pruner"
	notificationResetterCronJobName   = "image-controller-notification-resetter-cronjob"
	notificationResetterContainerName = "notification-resetter"

	imageControllerNamespace = "image-controller"
)

// ImageControllerCleanupGVKs defines which resource types should be cleaned up when they are
// no longer part of the desired state. Metrics scrape resources may be skipped during apply
// (componentMetrics disabled) or removed across releases while metrics stay enabled.
var ImageControllerCleanupGVKs = append([]schema.GroupVersionKind(nil), kubernetes.ComponentMetricsOrphanCleanupGVKs...)

// ImageControllerClusterScopedAllowList restricts which cluster-scoped resources can be deleted
// during orphan cleanup. Only metrics scrape ClusterRoles and ClusterRoleBindings are listed;
// other cluster-scoped RBAC managed by this controller is always applied and stays tracked.
var ImageControllerClusterScopedAllowList = tracking.ClusterScopedAllowList{
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}: sets.New(
		"image-controller-metrics-reader",
	),
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}: sets.New(
		"prometheus-image-controller-metrics-reader",
	),
}

// KonfluxImageControllerReconciler reconciles a KonfluxImageController object
type KonfluxImageControllerReconciler struct {
	client.Client
	Scheme              *runtime.Scheme
	ObjectStore         *manifests.ObjectStore
	ClusterInfo         *clusterinfo.Info
	TokenCreator        kubernetes.TokenCreator
	Clock               clock.Clock
	TokenRotationEvents <-chan event.TypedGenericEvent[client.Object]
	// SecretReader loads metrics TLS Secrets; prefer mgr.GetAPIReader() to avoid stale cache.
	SecretReader client.Reader
}

// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluximagecontrollers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluximagecontrollers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluximagecontrollers/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=namespaces,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=services;serviceaccounts,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=serviceaccounts/token,verbs=create
// +kubebuilder:rbac:groups=core,resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings;clusterroles;clusterrolebindings,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles,resourceNames=image-controller-leader-election-role,verbs=bind;escalate
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=rolebindings,resourceNames=image-controller-leader-election-rolebinding,verbs=bind
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,resourceNames=image-controller-imagerepository-editor-role;image-controller-imagerepository-viewer-role;image-controller-manager-role;image-controller-metrics-auth-role;image-controller-metrics-reader,verbs=bind;escalate
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,resourceNames=image-controller-manager-rolebinding;image-controller-metrics-auth-rolebinding;prometheus-image-controller-metrics-reader,verbs=bind
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=monitoring.coreos.com,resources=servicemonitors,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates;issuers,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=apiextensions.k8s.io,resources=customresourcedefinitions,verbs=get;list;watch;create;patch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.21.0/pkg/reconcile
func (r *KonfluxImageControllerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// Fetch the KonfluxImageController instance
	imageController := &konfluxv1alpha1.KonfluxImageController{}
	if err := r.Get(ctx, req.NamespacedName, imageController); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("Reconciling KonfluxImageController", "name", imageController.Name)

	// Create error handler for consistent error reporting
	errHandler := condition.NewReconcileErrorHandler(log, r.Status(), imageController, crKind)

	// Create a tracking client with ownership config for this reconcile.
	tc := tracking.NewClientWithOwnership(r.Client, tracking.OwnershipConfig{
		Owner:             imageController,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.ImageController),
		FieldManager:      FieldManager,
	})

	// Apply all embedded manifests
	if err := r.applyManifests(ctx, tc, imageController); err != nil {
		return errHandler.HandleApplyError(ctx, err)
	}

	scrapeResult := reconcile.Result{}
	if imageController.Spec.ComponentMetrics.IsEnabled() && r.TokenCreator != nil {
		// Deferred ServiceMonitor apply: mint scrape token, wait for metrics TLS, apply SM.
		scraper := kubernetes.OperandMetricsScraperSA(imageControllerNamespace)
		var scrapeErr error
		scrapeResult, scrapeErr = common.ReconcilePrometheusScrapeToken(ctx, common.ScrapeTokenReconcilerConfig{
			Client:             r.Client,
			SecretReader:       r.SecretReader,
			Clock:              r.Clock,
			TokenCreator:       r.TokenCreator,
			Scraper:            scraper,
			OperandNamespace:   imageControllerNamespace,
			ServiceMonitorName: "image-controller",
			Apply: func(applyCtx context.Context, secret *corev1.Secret) error {
				return tc.ApplyOwned(applyCtx, secret)
			},
			ApplyServiceMonitor: func(applyCtx context.Context) error {
				objects, storeErr := r.ObjectStore.GetForComponent(manifests.ImageController)
				if storeErr != nil {
					return fmt.Errorf("get manifests for ServiceMonitor apply: %w", storeErr)
				}
				sm, ok := common.OperandServiceMonitorFromObjects(objects, imageControllerNamespace, "image-controller")
				if !ok {
					return fmt.Errorf("operand ServiceMonitor %s/%s not found in embedded manifests",
						imageControllerNamespace, "image-controller")
				}
				if err := common.ApplyMetricsScraperBindingSubjects(imageControllerNamespace, sm); err != nil {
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
	if err := tc.CleanupOrphans(ctx, constant.KonfluxOwnerLabel, imageController.Name, ImageControllerCleanupGVKs,
		tracking.WithClusterScopedAllowList(ImageControllerClusterScopedAllowList)); err != nil {
		return errHandler.HandleCleanupError(ctx, err)
	}

	// Check the status of owned deployments and update KonfluxImageController status
	if err := condition.UpdateComponentStatuses(ctx, r.Client, imageController); err != nil {
		return errHandler.HandleStatusUpdateError(ctx, err)
	}

	// Update status
	if err := r.Status().Update(ctx, imageController); err != nil {
		log.Error(err, "Failed to update status")
		return ctrl.Result{}, err
	}

	log.Info("Successfully reconciled KonfluxImageController")
	return scrapeResult, nil
}

// applyManifests loads and applies all embedded manifests to the cluster using the tracking client.
// Manifests are parsed once and cached; deep copies are used during reconciliation.
func (r *KonfluxImageControllerReconciler) applyManifests(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.KonfluxImageController) error {
	log := logf.FromContext(ctx)

	metricsEnabled := owner.Spec.ComponentMetrics.IsEnabled()
	deferServiceMonitor := metricsEnabled && r.TokenCreator != nil

	objects, err := r.ObjectStore.GetForComponent(manifests.ImageController)
	if err != nil {
		return fmt.Errorf("failed to get parsed manifests for ImageController: %w", err)
	}

	quayCAHash, err := r.lookupQuayCAHash(ctx, owner.Spec.QuayCABundle)
	if err != nil {
		return fmt.Errorf("lookup quay CA hash: %w", err)
	}

	for _, obj := range objects {
		// Deferred ServiceMonitor apply: skip operand SM until ReconcilePrometheusScrapeToken
		// applies it after prometheus-scrape-token is readable.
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

		if deployment, ok := obj.(*appsv1.Deployment); ok {
			if err := applyImageControllerDeploymentCustomizationsWithHash(deployment, owner.Spec.KonfluxImageControllerConfigSpec, quayCAHash); err != nil {
				return fmt.Errorf("failed to apply customizations to deployment %s: %w", deployment.Name, err)
			}
		}

		if cronJob, ok := obj.(*batchv1.CronJob); ok {
			var cronErr error
			switch cronJob.Name {
			case imagePrunerCronJobName:
				cronErr = applyImagePrunerCustomizations(cronJob, owner.Spec.KonfluxImageControllerConfigSpec)
			case notificationResetterCronJobName:
				cronErr = applyNotificationResetterCustomizations(cronJob, owner.Spec.KonfluxImageControllerConfigSpec)
			default:
			}
			if cronErr != nil {
				return fmt.Errorf("failed to apply customizations to CronJob %s: %w", cronJob.Name, cronErr)
			}
		}

		if err := common.ApplyMetricsScraperBindingSubjects(imageControllerNamespace, obj); err != nil {
			return fmt.Errorf("apply metrics scraper binding subjects for %s: %w", obj.GetName(), err)
		}

		// Apply with ownership using the tracking client
		if err := tc.ApplyOwned(ctx, obj); err != nil {
			return fmt.Errorf("failed to apply object %s/%s (%s) from %s: %w",
				obj.GetNamespace(), obj.GetName(), tracking.GetKind(obj), manifests.ImageController, err)
		}
	}
	return nil
}

// applyImageControllerDeploymentCustomizations applies user-defined customizations to ImageController deployments.
func applyImageControllerDeploymentCustomizations(deployment *appsv1.Deployment, spec konfluxv1alpha1.KonfluxImageControllerConfigSpec) error {
	return applyImageControllerDeploymentCustomizationsWithHash(deployment, spec, "")
}

// applyImageControllerDeploymentCustomizationsWithHash applies user-defined customizations and
// stamps quayCAHash on the controller-manager pod template so CA ConfigMap rotations roll pods.
func applyImageControllerDeploymentCustomizationsWithHash(deployment *appsv1.Deployment, spec konfluxv1alpha1.KonfluxImageControllerConfigSpec, quayCAHash string) error {
	switch deployment.Name {
	case controllerManagerDeploymentName:
		if spec.ImageControllerManager != nil {
			deployment.Spec.Replicas = &spec.ImageControllerManager.Replicas
		}
		overlay, err := buildImageControllerManagerOverlay(spec)
		if err != nil {
			return err
		}
		if err := overlay.ApplyToDeployment(deployment); err != nil {
			return err
		}
		if quayCAHash == "" {
			delete(deployment.Spec.Template.Annotations, common.TrustedCAHashAnnotation)
		} else {
			if deployment.Spec.Template.Annotations == nil {
				deployment.Spec.Template.Annotations = map[string]string{}
			}
			deployment.Spec.Template.Annotations[common.TrustedCAHashAnnotation] = quayCAHash
		}
	}
	return nil
}

var imageControllerQuayCATarget = common.TrustedCATarget{
	Namespace:      imageControllerNamespace,
	DeploymentName: controllerManagerDeploymentName,
	ContainerName:  managerContainerName,
	CRName:         CRName,
}

// lookupQuayCAHash returns the content hash for spec.QuayCABundle when configured,
// falling back to the live Deployment annotation if the ConfigMap or key is missing.
func (r *KonfluxImageControllerReconciler) lookupQuayCAHash(ctx context.Context, quayCA *konfluxv1alpha1.QuayCABundleSpec) (string, error) {
	if quayCA == nil {
		return "", nil
	}
	return common.TrustedCAHashForApply(ctx, r.Client, nil, &konfluxv1alpha1.TrustedCAConfigMap{
		Name: quayCA.ConfigMapName,
		Key:  quayCA.Key,
	}, imageControllerQuayCATarget)
}

// quayCASpecLookup returns the QuayCABundle spec mapped to TrustedCAConfigMap from the
// singleton KonfluxImageController CR.
func (r *KonfluxImageControllerReconciler) quayCASpecLookup(ctx context.Context, crName string) (*konfluxv1alpha1.TrustedCAConfigMap, error) {
	ic := &konfluxv1alpha1.KonfluxImageController{}
	if err := r.Get(ctx, types.NamespacedName{Name: crName}, ic); err != nil {
		return nil, err
	}
	if ic.Spec.QuayCABundle == nil {
		return nil, nil
	}
	return &konfluxv1alpha1.TrustedCAConfigMap{
		Name: ic.Spec.QuayCABundle.ConfigMapName,
		Key:  ic.Spec.QuayCABundle.Key,
	}, nil
}

// buildImageControllerManagerOverlay builds the pod overlay for the controller-manager deployment.
// QuayCABundle logic (volume update + QUAY_ADDITIONAL_CA env var) is applied first.
// User resources/env from ImageControllerManager.Manager are applied via FromContainerSpec,
// followed by automatic leader election based on the replica count.
func buildImageControllerManagerOverlay(spec konfluxv1alpha1.KonfluxImageControllerConfigSpec) (*customization.PodOverlay, error) {
	var containerOpts []customization.ContainerOption
	var podOpts []customization.PodOverlayOption

	if spec.QuayCABundle != nil {
		key := spec.QuayCABundle.Key
		if filepath.Base(key) != key || key == "." || key == ".." {
			return nil, fmt.Errorf("invalid CA bundle key %q: must be a plain filename without path separators or traversal sequences", key)
		}

		certPath := filepath.Join(quayCABundleMountPath, key)

		if spec.QuayCABundle.ConfigMapName != defaultQuayCAConfigMapName {
			podOpts = append(podOpts, customization.WithConfigMapVolumeUpdate(quayCABundleVolumeName, spec.QuayCABundle.ConfigMapName))
		}

		containerOpts = append(containerOpts, customization.WithEnv(corev1.EnvVar{
			Name:  quayAdditionalCAEnvVar,
			Value: certPath,
		}))
	}

	var deployCtx customization.DeploymentContext
	var managerSpec *konfluxv1alpha1.ContainerSpec
	if spec.ImageControllerManager != nil {
		managerSpec = spec.ImageControllerManager.Manager
		deployCtx = customization.DeploymentContext{Replicas: spec.ImageControllerManager.Replicas}
	}

	containerOpts = append(containerOpts,
		customization.FromContainerSpec(managerSpec),
	)

	if spec.LogEncoder != "" {
		podOpts = append(podOpts, customization.WithArgReplace(
			managerContainerName, konfluxv1alpha1.ZapEncoderArg+"="+string(spec.LogEncoder)))
	}

	podOpts = append(podOpts,
		customization.WithContainerOpts(managerContainerName, deployCtx, containerOpts...),
		customization.WithLeaderElection(managerContainerName, deployCtx.Replicas),
	)
	return customization.NewPodOverlay(podOpts...), nil
}

// applyImagePrunerCustomizations applies user-defined customizations to the image-pruner CronJob.
func applyImagePrunerCustomizations(cj *batchv1.CronJob, spec konfluxv1alpha1.KonfluxImageControllerConfigSpec) error {
	return customization.ApplyCronJobContainerSpec(cj, imagePrunerContainerName, spec.ImagePruner)
}

// applyNotificationResetterCustomizations applies user-defined customizations to the notification-resetter CronJob.
func applyNotificationResetterCustomizations(cj *batchv1.CronJob, spec konfluxv1alpha1.KonfluxImageControllerConfigSpec) error {
	return customization.ApplyCronJobContainerSpec(cj, notificationResetterContainerName, spec.NotificationResetter)
}

// SetupWithManager sets up the controller with the Manager.
func (r *KonfluxImageControllerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	crdMapFunc, err := crdhandler.MapCRDToRequest(r.ObjectStore, manifests.ImageController, CRName)
	if err != nil {
		return err
	}
	controllerBuilder := ctrl.NewControllerManagedBy(mgr).
		For(&konfluxv1alpha1.KonfluxImageController{}).
		Named("konfluximagecontroller").
		// Use predicates to filter out unnecessary updates and prevent reconcile loops
		// Deployments: watch spec changes AND readiness status changes
		Owns(&appsv1.Deployment{}, builder.WithPredicates(predicate.DeploymentReadinessPredicate)).
		Owns(&batchv1.CronJob{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		// User-owned quayCABundle ConfigMap is not CR-owned; watch it so content
		// changes stamp a new pod-template hash and roll the Deployment.
		Watches(
			&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(common.NewTrustedCAConfigMapMapper(imageControllerQuayCATarget, r.quayCASpecLookup)),
		).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Namespace{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Owns(&rbacv1.ClusterRole{}).
		Owns(&rbacv1.ClusterRoleBinding{}).
		Owns(&certmanagerv1.Certificate{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&certmanagerv1.Issuer{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		// Watch CRDs so that out-of-band deletion triggers reconcile and re-apply.
		Watches(&apiextensionsv1.CustomResourceDefinition{},
			handler.EnqueueRequestsFromMapFunc(crdMapFunc))

	if r.TokenCreator != nil {
		controllerBuilder = controllerBuilder.Owns(
			&corev1.Secret{},
			builder.WithPredicates(predicate.PrometheusScrapeTokenSecretPredicate),
		)
		if sm, ok := common.OperandServiceMonitorWatchObjectIfInstalled(mgr.GetRESTMapper()); ok {
			controllerBuilder = controllerBuilder.Owns(sm)
		}
		// metrics-server-cert is created by cert-manager (not CR ownerRefs).
		controllerBuilder = controllerBuilder.Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
				if obj.GetNamespace() != imageControllerNamespace {
					return nil
				}
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: CRName}}}
			}),
			builder.WithPredicates(predicate.MetricsTLSSecretPredicate),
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
