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

package konflux

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/common"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/applicationapi"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/buildservice"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/certmanager"
	clictrl "github.com/konflux-ci/konflux-ci/operator/internal/controller/cli"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/defaulttenant"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/enterprisecontract"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/imagecontroller"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/info"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/integrationservice"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/internalregistry"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/multikueuetenantsync"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/namespacelister"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/rbac"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/releaseservice"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/segmentbridge"
	uictrl "github.com/konflux-ci/konflux-ci/operator/internal/controller/ui"
	"github.com/konflux-ci/konflux-ci/operator/internal/operatormetrics"
	"github.com/konflux-ci/konflux-ci/operator/pkg/clusterinfo"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// CRName is the singleton name for the Konflux CR.
	CRName = "konflux"
	// FieldManager is the field manager identifier for server-side apply.
	FieldManager = "konflux-controller"
	// crKind is used in error messages to identify this CR type.
	crKind = "Konflux"
)

var (
	// Sub-CR GVKs shared by cleanup and cluster-scoped allow-list tables.
	// All component sub-CRs are conditional: each is created only when its
	// corresponding enabled field is true (or defaults to true).
	applicationAPIGVK       = konfluxv1alpha1.GroupVersion.WithKind("KonfluxApplicationAPI")
	buildServiceGVK         = konfluxv1alpha1.GroupVersion.WithKind("KonfluxBuildService")
	integrationServiceGVK   = konfluxv1alpha1.GroupVersion.WithKind("KonfluxIntegrationService")
	releaseServiceGVK       = konfluxv1alpha1.GroupVersion.WithKind("KonfluxReleaseService")
	uiGVK                   = konfluxv1alpha1.GroupVersion.WithKind("KonfluxUI")
	rbacGVK                 = konfluxv1alpha1.GroupVersion.WithKind("KonfluxRBAC")
	infoGVK                 = konfluxv1alpha1.GroupVersion.WithKind("KonfluxInfo")
	namespaceListerGVK      = konfluxv1alpha1.GroupVersion.WithKind("KonfluxNamespaceLister")
	enterpriseContractGVK   = konfluxv1alpha1.GroupVersion.WithKind("KonfluxEnterpriseContract")
	certManagerGVK          = konfluxv1alpha1.GroupVersion.WithKind("KonfluxCertManager")
	cliGVK                  = konfluxv1alpha1.GroupVersion.WithKind("KonfluxCLI")
	imageControllerGVK      = konfluxv1alpha1.GroupVersion.WithKind("KonfluxImageController")
	internalRegistryGVK     = konfluxv1alpha1.GroupVersion.WithKind("KonfluxInternalRegistry")
	defaultTenantGVK        = konfluxv1alpha1.GroupVersion.WithKind("KonfluxDefaultTenant")
	segmentBridgeGVK        = konfluxv1alpha1.GroupVersion.WithKind("KonfluxSegmentBridge")
	multiKueueTenantSyncGVK = konfluxv1alpha1.GroupVersion.WithKind("KonfluxMultiKueueTenantSync")
)

// konfluxCleanupGVKs defines which sub-CR types should be cleaned up when they are
// no longer part of the desired state. All component sub-CRs are conditional and
// may become orphans when their enabled field changes from true to false.
var konfluxCleanupGVKs = []schema.GroupVersionKind{
	applicationAPIGVK,
	buildServiceGVK,
	integrationServiceGVK,
	releaseServiceGVK,
	uiGVK,
	rbacGVK,
	infoGVK,
	namespaceListerGVK,
	enterpriseContractGVK,
	certManagerGVK,
	cliGVK,
	imageControllerGVK,
	internalRegistryGVK,
	defaultTenantGVK,
	segmentBridgeGVK,
	multiKueueTenantSyncGVK,
}

// konfluxClusterScopedAllowList restricts which cluster-scoped sub-CRs can be deleted
// during orphan cleanup. All component sub-CRs are conditional and listed here.
var konfluxClusterScopedAllowList = tracking.ClusterScopedAllowList{
	applicationAPIGVK: sets.New(
		"konflux-application-api",
	),
	buildServiceGVK: sets.New(
		"konflux-build-service",
	),
	integrationServiceGVK: sets.New(
		"konflux-integration-service",
	),
	releaseServiceGVK: sets.New(
		"konflux-release-service",
	),
	uiGVK: sets.New(
		"konflux-ui",
	),
	rbacGVK: sets.New(
		"konflux-rbac",
	),
	infoGVK: sets.New(
		"konflux-info",
	),
	namespaceListerGVK: sets.New(
		"konflux-namespace-lister",
	),
	enterpriseContractGVK: sets.New(
		"konflux-enterprise-contract",
	),
	certManagerGVK: sets.New(
		"konflux-cert-manager",
	),
	cliGVK: sets.New(
		"konflux-cli",
	),
	imageControllerGVK: sets.New(
		"konflux-image-controller",
	),
	internalRegistryGVK: sets.New(
		"konflux-internal-registry",
	),
	defaultTenantGVK: sets.New(
		"konflux-default-tenant",
	),
	segmentBridgeGVK: sets.New(
		"konflux-segment-bridge",
	),
	multiKueueTenantSyncGVK: sets.New(
		"konflux-multikueue-tenant-sync",
	),
}

// KonfluxReconciler reconciles a Konflux object
type KonfluxReconciler struct {
	client.Client
	Scheme      *runtime.Scheme
	ClusterInfo *clusterinfo.Info
}

// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxes/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxes/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxbuildservices,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxbuildservices/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxbuildservices/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxintegrationservices,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxintegrationservices/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxintegrationservices/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxreleaseservices,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxreleaseservices/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxreleaseservices/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxuis,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxuis/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxuis/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxrbacs,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxrbacs/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxrbacs/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxnamespacelisters,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxnamespacelisters/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxnamespacelisters/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxenterprisecontracts,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxenterprisecontracts/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxenterprisecontracts/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxapplicationapis,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxapplicationapis/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxapplicationapis/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluximagecontrollers,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluximagecontrollers/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluximagecontrollers/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxcertmanagers,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxcertmanagers/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxcertmanagers/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxdefaulttenants,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxdefaulttenants/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxdefaulttenants/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxsegmentbridges,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxsegmentbridges/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxsegmentbridges/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxmultikueuetenantsyncs,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxmultikueuetenantsyncs/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxmultikueuetenantsyncs/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxclis,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxclis/status,verbs=get;patch;update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxclis/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.21.0/pkg/reconcile
//
//nolint:gocyclo // High complexity is acceptable here due to multiple sub-CR reconciliations
func (r *KonfluxReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// Fetch the Konflux instance
	konflux := &konfluxv1alpha1.Konflux{}
	if err := r.Get(ctx, req.NamespacedName, konflux); err != nil {
		if apierrors.IsNotFound(err) {
			operatormetrics.SetKonfluxUp(false)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Update health metric on every exit path based on the final Ready condition.
	defer func() { operatormetrics.SetKonfluxUp(konflux.IsReady()) }()

	log.Info("Reconciling Konflux", "name", konflux.Name)

	// Create error handler for consistent error reporting
	errHandler := condition.NewReconcileErrorHandler(log, r.Status(), konflux, crKind)

	// Initialize tracking client for declarative resource management
	tc := tracking.NewClientWithOwnership(r.Client, tracking.OwnershipConfig{
		Owner:             konflux,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         "konflux",
		FieldManager:      FieldManager,
	})

	// Apply the KonfluxApplicationAPI CR (enabled by default)
	if konflux.Spec.IsApplicationAPIEnabled() {
		if err := r.applyKonfluxApplicationAPI(ctx, tc); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxApplicationAPI")
		}
	}

	// Apply the KonfluxBuildService CR (enabled by default)
	if konflux.Spec.IsBuildServiceEnabled() {
		if err := r.applyKonfluxBuildService(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxBuildService")
		}
	}

	// Apply the KonfluxIntegrationService CR (enabled by default)
	if konflux.Spec.IsIntegrationServiceEnabled() {
		if err := r.applyKonfluxIntegrationService(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxIntegrationService")
		}
	}

	// Apply the KonfluxReleaseService CR (enabled by default)
	if konflux.Spec.IsReleaseServiceEnabled() {
		if err := r.applyKonfluxReleaseService(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxReleaseService")
		}
	}

	// Apply the KonfluxUI CR (enabled by default)
	if konflux.Spec.IsUIEnabled() {
		if err := r.applyKonfluxUI(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxUI")
		}
	}

	// Apply the KonfluxRBAC CR (enabled by default)
	if konflux.Spec.IsRBACEnabled() {
		if err := r.applyKonfluxRBAC(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxRBAC")
		}
	}

	// Apply the KonfluxInfo CR (enabled by default)
	if konflux.Spec.IsInfoEnabled() {
		if err := r.applyKonfluxInfo(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxInfo")
		}
	}

	// Apply the KonfluxNamespaceLister CR (enabled by default)
	if konflux.Spec.IsNamespaceListerEnabled() {
		if err := r.applyKonfluxNamespaceLister(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxNamespaceLister")
		}
	}

	// Apply the KonfluxEnterpriseContract CR (enabled by default)
	if konflux.Spec.IsEnterpriseContractEnabled() {
		if err := r.applyKonfluxEnterpriseContract(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxEnterpriseContract")
		}
	}

	// Apply the KonfluxImageController CR (only if enabled, defaults to false)
	if konflux.Spec.IsImageControllerEnabled() {
		if err := r.applyKonfluxImageController(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxImageController")
		}
	}

	// Apply the KonfluxCertManager CR (enabled by default)
	if konflux.Spec.IsCertManagerEnabled() {
		if err := r.applyKonfluxCertManager(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxCertManager")
		}
	}

	// Apply the KonfluxInternalRegistry CR (only if enabled, defaults to false)
	if konflux.Spec.IsInternalRegistryEnabled() {
		if err := r.applyKonfluxInternalRegistry(ctx, tc); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxInternalRegistry")
		}
	}

	// Apply the KonfluxDefaultTenant CR (enabled by default)
	if konflux.Spec.IsDefaultTenantEnabled() {
		if err := r.applyKonfluxDefaultTenant(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxDefaultTenant")
		}
	}

	// Apply the KonfluxSegmentBridge CR (only if enabled, defaults to false)
	if konflux.Spec.IsTelemetryEnabled() {
		if err := r.applyKonfluxSegmentBridge(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxSegmentBridge")
		}
	}

	// Apply the KonfluxMultiKueueTenantSync CR (only if enabled, defaults to false)
	if konflux.Spec.IsMultiKueueTenantSyncEnabled() {
		if err := r.applyKonfluxMultiKueueTenantSync(ctx, tc, konflux); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxMultiKueueTenantSync")
		}
	}

	// Apply the KonfluxCLI CR (enabled by default)
	if konflux.Spec.IsCLIEnabled() {
		if err := r.applyKonfluxCLI(ctx, tc); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonApplyFailed, "apply KonfluxCLI")
		}
	}

	// Cleanup orphaned sub-CRs - delete any sub-CRs with our owner label
	// that weren't applied during this reconcile (e.g., disabled optional components)
	if err := tc.CleanupOrphans(ctx, constant.KonfluxOwnerLabel, konflux.Name, konfluxCleanupGVKs,
		tracking.WithClusterScopedAllowList(konfluxClusterScopedAllowList)); err != nil {
		return errHandler.HandleCleanupError(ctx, err)
	}

	// Collect status from all enabled sub-CRs.
	// All component deployments are managed by their respective reconcilers,
	// so we aggregate readiness by checking each sub-CR's Ready condition.
	// Only enabled components are included in readiness aggregation.
	// Track active condition prefixes so we can clean up stale prefixed
	// conditions from components that were previously enabled but are now disabled.
	var subCRStatuses []condition.SubCRStatus
	activeConditionPrefixes := make(map[string]bool)

	// Get and copy status from the KonfluxBuildService CR (if enabled)
	if konflux.Spec.IsBuildServiceEnabled() {
		buildService := &konfluxv1alpha1.KonfluxBuildService{}
		if err := r.Get(ctx, client.ObjectKey{Name: buildservice.CRName}, buildService); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxBuildService status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, buildService, "build-service"))
		activeConditionPrefixes["build-service"] = true
	}

	// Get and copy status from the KonfluxIntegrationService CR (if enabled)
	if konflux.Spec.IsIntegrationServiceEnabled() {
		integrationService := &konfluxv1alpha1.KonfluxIntegrationService{}
		if err := r.Get(ctx, client.ObjectKey{Name: integrationservice.CRName}, integrationService); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxIntegrationService status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, integrationService, "integration-service"))
		activeConditionPrefixes["integration-service"] = true
	}

	// Get and copy status from the KonfluxReleaseService CR (if enabled)
	if konflux.Spec.IsReleaseServiceEnabled() {
		releaseService := &konfluxv1alpha1.KonfluxReleaseService{}
		if err := r.Get(ctx, client.ObjectKey{Name: releaseservice.CRName}, releaseService); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxReleaseService status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, releaseService, "release-service"))
		activeConditionPrefixes["release-service"] = true
	}

	// Get and copy status from the KonfluxUI CR (if enabled)
	if konflux.Spec.IsUIEnabled() {
		ui := &konfluxv1alpha1.KonfluxUI{}
		if err := r.Get(ctx, client.ObjectKey{Name: uictrl.CRName}, ui); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxUI status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, ui, "ui"))
		activeConditionPrefixes["ui"] = true

		// Propagate UI URL from KonfluxUI status to Konflux status
		if ui.Status.Ingress != nil {
			konflux.Status.UIURL = ui.Status.Ingress.URL
		}
	} else {
		// Clear UI URL when UI is disabled
		konflux.Status.UIURL = ""
	}

	// Get and copy status from the KonfluxRBAC CR (if enabled)
	if konflux.Spec.IsRBACEnabled() {
		konfluxRBAC := &konfluxv1alpha1.KonfluxRBAC{}
		if err := r.Get(ctx, client.ObjectKey{Name: rbac.CRName}, konfluxRBAC); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxRBAC status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, konfluxRBAC, "rbac"))
		activeConditionPrefixes["rbac"] = true
	}

	// Get and copy status from the KonfluxInfo CR (if enabled)
	if konflux.Spec.IsInfoEnabled() {
		konfluxInfo := &konfluxv1alpha1.KonfluxInfo{}
		if err := r.Get(ctx, client.ObjectKey{Name: info.CRName}, konfluxInfo); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxInfo status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, konfluxInfo, "info"))
		activeConditionPrefixes["info"] = true
	}

	// Get and copy status from the KonfluxNamespaceLister CR (if enabled)
	if konflux.Spec.IsNamespaceListerEnabled() {
		konfluxNamespaceLister := &konfluxv1alpha1.KonfluxNamespaceLister{}
		if err := r.Get(ctx, client.ObjectKey{Name: namespacelister.CRName}, konfluxNamespaceLister); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxNamespaceLister status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, konfluxNamespaceLister, "namespace-lister"))
		activeConditionPrefixes["namespace-lister"] = true
	}

	// Get and copy status from the KonfluxEnterpriseContract CR (if enabled)
	if konflux.Spec.IsEnterpriseContractEnabled() {
		konfluxEnterpriseContract := &konfluxv1alpha1.KonfluxEnterpriseContract{}
		if err := r.Get(ctx, client.ObjectKey{Name: enterprisecontract.CRName}, konfluxEnterpriseContract); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxEnterpriseContract status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, konfluxEnterpriseContract, "enterprise-contract"))
		activeConditionPrefixes["enterprise-contract"] = true
	}

	// Get and copy status from the KonfluxApplicationAPI CR (if enabled)
	if konflux.Spec.IsApplicationAPIEnabled() {
		applicationAPI := &konfluxv1alpha1.KonfluxApplicationAPI{}
		if err := r.Get(ctx, client.ObjectKey{Name: applicationapi.CRName}, applicationAPI); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxApplicationAPI status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, applicationAPI, "application-api"))
		activeConditionPrefixes["application-api"] = true
	}

	// Get and copy status from the KonfluxCLI CR (if enabled)
	if konflux.Spec.IsCLIEnabled() {
		cliCR := &konfluxv1alpha1.KonfluxCLI{}
		if err := r.Get(ctx, client.ObjectKey{Name: clictrl.CRName}, cliCR); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxCLI status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, cliCR, "cli"))
		activeConditionPrefixes["cli"] = true
	}

	// Get and copy status from the KonfluxImageController CR (if enabled)
	if konflux.Spec.IsImageControllerEnabled() {
		imageController := &konfluxv1alpha1.KonfluxImageController{}
		if err := r.Get(ctx, client.ObjectKey{Name: imagecontroller.CRName}, imageController); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxImageController status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, imageController, "image-controller"))
		activeConditionPrefixes["image-controller"] = true
	}

	// Get and copy status from the KonfluxCertManager CR (if enabled)
	if konflux.Spec.IsCertManagerEnabled() {
		certManager := &konfluxv1alpha1.KonfluxCertManager{}
		if err := r.Get(ctx, client.ObjectKey{Name: certmanager.CRName}, certManager); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxCertManager status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, certManager, "cert-manager"))
		activeConditionPrefixes["cert-manager"] = true
	}

	// Get and copy status from the KonfluxInternalRegistry CR (if enabled)
	if konflux.Spec.IsInternalRegistryEnabled() {
		registry := &konfluxv1alpha1.KonfluxInternalRegistry{}
		if err := r.Get(ctx, client.ObjectKey{Name: internalregistry.CRName}, registry); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxInternalRegistry status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, registry, "internal-registry"))
		activeConditionPrefixes["internal-registry"] = true
	}

	// Get and copy status from the KonfluxDefaultTenant CR (if enabled)
	if konflux.Spec.IsDefaultTenantEnabled() {
		defaultTenantCR := &konfluxv1alpha1.KonfluxDefaultTenant{}
		if err := r.Get(ctx, client.ObjectKey{Name: defaulttenant.CRName}, defaultTenantCR); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxDefaultTenant status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, defaultTenantCR, "default-tenant"))
		activeConditionPrefixes["default-tenant"] = true
	}

	// Get and copy status from the KonfluxSegmentBridge CR (if enabled)
	if konflux.Spec.IsTelemetryEnabled() {
		segmentBridgeCR := &konfluxv1alpha1.KonfluxSegmentBridge{}
		if err := r.Get(ctx, client.ObjectKey{Name: segmentbridge.CRName}, segmentBridgeCR); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxSegmentBridge status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, segmentBridgeCR, "segment-bridge"))
		activeConditionPrefixes["segment-bridge"] = true
	}

	// Get and copy status from the KonfluxMultiKueueTenantSync CR (if enabled)
	if konflux.Spec.IsMultiKueueTenantSyncEnabled() {
		tenantSyncCR := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{}
		if err := r.Get(ctx, client.ObjectKey{Name: multikueuetenantsync.CRName}, tenantSyncCR); err != nil {
			return errHandler.HandleWithReason(ctx, err, condition.ReasonSubCRStatusFailed, "get KonfluxMultiKueueTenantSync status")
		}
		subCRStatuses = append(subCRStatuses, condition.CopySubCRStatus(konflux, tenantSyncCR, "multikueue-tenant-sync"))
		activeConditionPrefixes["multikueue-tenant-sync"] = true
	}

	// Remove stale prefixed conditions from disabled components.
	// When a component transitions from enabled to disabled, its prefixed
	// conditions (e.g. "build-service.Ready") would persist indefinitely
	// because CopySubCRStatus is no longer called for it.
	condition.CleanupStaleConditions(konflux, func(cond metav1.Condition) bool {
		// Keep non-prefixed conditions (Ready, CertManagerAvailable, etc.)
		dotIdx := strings.Index(cond.Type, ".")
		if dotIdx < 0 {
			return true
		}
		prefix := cond.Type[:dotIdx]
		return activeConditionPrefixes[prefix]
	})

	// Set overall Ready condition based on all enabled sub-CRs.
	// Only enabled components are included in readiness aggregation.
	condition.SetAggregatedReadyCondition(konflux, subCRStatuses)

	// Check cert-manager availability only when the cert-manager component is enabled.
	// When cert-manager is disabled, skip the check and remove the CertManagerAvailable condition.
	var certManagerResult ctrl.Result
	if konflux.Spec.IsCertManagerEnabled() {
		certManagerResult = r.checkCertManagerAvailability(ctx, konflux)
	} else {
		apimeta.RemoveStatusCondition(&konflux.Status.Conditions, constant.ConditionTypeCertManagerAvailable)
	}

	// Update the status subresource with all collected conditions
	if err := r.Status().Update(ctx, konflux); err != nil {
		log.Error(err, "Failed to update Konflux status")
		return ctrl.Result{}, err
	}

	log.Info("Successfully reconciled Konflux")

	// Requeue when cert-manager check failed (transient error) or cert-manager is missing,
	// so we periodically re-run the check and status self-heals when cert-manager is installed.
	return certManagerResult, nil
}

// checkCertManagerAvailability checks if cert-manager CRDs are installed, sets the
// CertManagerAvailable condition on the Konflux CR, and overrides Ready to False
// when cert-manager is explicitly missing. Returns a ctrl.Result to requeue when
// the check should be retried (transient error) or when cert-manager is missing.
// Call this after SetAggregatedReadyCondition so the override applies to the aggregated Ready.
func (r *KonfluxReconciler) checkCertManagerAvailability(
	ctx context.Context, konflux *konfluxv1alpha1.Konflux,
) ctrl.Result {
	log := logf.FromContext(ctx)
	var result ctrl.Result
	certManagerInstalled, err := r.ClusterInfo.HasCertManager()
	if err != nil {
		log.Error(err, "Failed to check if cert-manager is installed")
		// Set condition to Unknown since we couldn't determine availability
		// This allows Ready to remain True if sub-CRs are ready, since we don't
		// know for certain that cert-manager is missing.
		condition.SetCondition(konflux, metav1.Condition{
			Type:    constant.ConditionTypeCertManagerAvailable,
			Status:  metav1.ConditionUnknown,
			Reason:  condition.ReasonCertManagerInstallationCheckFailed,
			Message: "Failed to check cert-manager availability: " + err.Error(),
		})
		result = ctrl.Result{RequeueAfter: 30 * time.Second}
	} else if !certManagerInstalled {
		log.Info("cert-manager CRDs not found - some components may fail to create Certificate resources")
		condition.SetCondition(konflux, metav1.Condition{
			Type:    constant.ConditionTypeCertManagerAvailable,
			Status:  metav1.ConditionFalse,
			Reason:  condition.ReasonCertManagerNotInstalled,
			Message: "cert-manager CRDs are not installed. Several Konflux components require cert-manager to create Certificate resources for TLS. Please install cert-manager before proceeding.",
		})
		result = ctrl.Result{RequeueAfter: 1 * time.Minute}
	} else {
		condition.SetCondition(konflux, metav1.Condition{
			Type:    constant.ConditionTypeCertManagerAvailable,
			Status:  metav1.ConditionTrue,
			Reason:  condition.ReasonCertManagerInstalled,
			Message: "cert-manager CRDs are installed",
		})
		result = ctrl.Result{}
	}
	// Override Ready to False when cert-manager is explicitly missing (Unknown is allowed).
	condition.OverrideReadyIfDependencyFalse(konflux, []condition.DependencyOverride{
		{
			ConditionType: constant.ConditionTypeCertManagerAvailable,
			Reason:        condition.ReasonCertManagerNotInstalled,
			Message:       "cert-manager CRDs are not installed. Some components require cert-manager to function properly.",
		},
	})
	return result
}

// applyKonfluxBuildService creates or updates the KonfluxBuildService CR.
func (r *KonfluxReconciler) applyKonfluxBuildService(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxBuildServiceSpec
	if owner.Spec.KonfluxBuildService != nil && owner.Spec.KonfluxBuildService.Spec != nil {
		spec.KonfluxBuildServiceConfigSpec = *owner.Spec.KonfluxBuildService.Spec
	}
	spec.ComponentMetrics = common.ForwardedComponentMetrics(owner)

	// Ensure PipelineConfig is always present in the SSA payload so the
	// controller claims ownership. Combined with the atomic marker on
	// PipelineConfigSpec, this causes SSA to prune any externally-set values.
	if spec.PipelineConfig == nil {
		spec.PipelineConfig = &konfluxv1alpha1.PipelineConfigSpec{}
	}

	buildService := &konfluxv1alpha1.KonfluxBuildService{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxBuildService",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: buildservice.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxBuildService CR", "name", buildService.Name)
	return tc.ApplyOwned(ctx, buildService)
}

// applyKonfluxIntegrationService creates or updates the KonfluxIntegrationService CR.
func (r *KonfluxReconciler) applyKonfluxIntegrationService(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxIntegrationServiceSpec
	if owner.Spec.KonfluxIntegrationService != nil && owner.Spec.KonfluxIntegrationService.Spec != nil {
		spec.KonfluxIntegrationServiceConfigSpec = *owner.Spec.KonfluxIntegrationService.Spec
	}
	spec.ComponentMetrics = common.ForwardedComponentMetrics(owner)

	integrationService := &konfluxv1alpha1.KonfluxIntegrationService{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxIntegrationService",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: integrationservice.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxIntegrationService CR", "name", integrationService.Name)
	return tc.ApplyOwned(ctx, integrationService)
}

// applyKonfluxReleaseService creates or updates the KonfluxReleaseService CR.
func (r *KonfluxReconciler) applyKonfluxReleaseService(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxReleaseServiceSpec
	if owner.Spec.KonfluxReleaseService != nil && owner.Spec.KonfluxReleaseService.Spec != nil {
		spec.KonfluxReleaseServiceConfigSpec = *owner.Spec.KonfluxReleaseService.Spec
	}
	spec.ComponentMetrics = common.ForwardedComponentMetrics(owner)

	releaseService := &konfluxv1alpha1.KonfluxReleaseService{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxReleaseService",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: releaseservice.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxReleaseService CR", "name", releaseService.Name)
	return tc.ApplyOwned(ctx, releaseService)
}

// applyKonfluxUI creates or updates the KonfluxUI CR.
func (r *KonfluxReconciler) applyKonfluxUI(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)
	var spec konfluxv1alpha1.KonfluxUISpec
	if owner.Spec.KonfluxUI != nil && owner.Spec.KonfluxUI.Spec != nil {
		spec.KonfluxUIConfigSpec = *owner.Spec.KonfluxUI.Spec
	}
	spec.ComponentMetrics = common.ForwardedComponentMetrics(owner)

	ui := &konfluxv1alpha1.KonfluxUI{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxUI",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: uictrl.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxUI CR", "name", ui.Name)
	return tc.ApplyOwned(ctx, ui)
}

// applyKonfluxRBAC creates or updates the KonfluxRBAC CR.
func (r *KonfluxReconciler) applyKonfluxRBAC(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	konfluxRBAC := &konfluxv1alpha1.KonfluxRBAC{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxRBAC",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: rbac.CRName,
		},
		Spec: konfluxv1alpha1.KonfluxRBACSpec{
			InstallationType: owner.Spec.GetInstallationType(),
		},
	}

	log.Info("Applying KonfluxRBAC CR", "name", konfluxRBAC.Name, "installationType", konfluxRBAC.Spec.InstallationType)
	return tc.ApplyOwned(ctx, konfluxRBAC)
}

// applyKonfluxInfo creates or updates the KonfluxInfo CR.
func (r *KonfluxReconciler) applyKonfluxInfo(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxInfoSpec
	if owner.Spec.KonfluxInfo != nil && owner.Spec.KonfluxInfo.Spec != nil {
		spec = *owner.Spec.KonfluxInfo.Spec
	}

	// Normalize Banner field to prevent empty banner array from being serialized
	if spec.Banner != nil && (spec.Banner.Items == nil || len(*spec.Banner.Items) == 0) {
		spec.Banner = nil
	}

	konfluxInfo := &konfluxv1alpha1.KonfluxInfo{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxInfo",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: info.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxInfo CR", "name", konfluxInfo.Name)
	return tc.ApplyOwned(ctx, konfluxInfo)
}

// applyKonfluxNamespaceLister creates or updates the KonfluxNamespaceLister CR.
func (r *KonfluxReconciler) applyKonfluxNamespaceLister(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxNamespaceListerSpec
	if owner.Spec.NamespaceLister != nil && owner.Spec.NamespaceLister.Spec != nil {
		spec.KonfluxNamespaceListerConfigSpec = *owner.Spec.NamespaceLister.Spec
	}
	spec.ComponentMetrics = common.ForwardedComponentMetrics(owner)

	konfluxNamespaceLister := &konfluxv1alpha1.KonfluxNamespaceLister{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxNamespaceLister",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: namespacelister.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxNamespaceLister CR", "name", konfluxNamespaceLister.Name)
	return tc.ApplyOwned(ctx, konfluxNamespaceLister)
}

// applyKonfluxEnterpriseContract creates or updates the KonfluxEnterpriseContract CR.
func (r *KonfluxReconciler) applyKonfluxEnterpriseContract(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxEnterpriseContractSpec
	if owner.Spec.EnterpriseContract != nil {
		spec.SkipPolicies = owner.Spec.EnterpriseContract.SkipPolicies
	}

	konfluxEnterpriseContract := &konfluxv1alpha1.KonfluxEnterpriseContract{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxEnterpriseContract",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: enterprisecontract.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxEnterpriseContract CR", "name", konfluxEnterpriseContract.Name)
	return tc.ApplyOwned(ctx, konfluxEnterpriseContract)
}

// applyKonfluxApplicationAPI creates or updates the KonfluxApplicationAPI CR.
func (r *KonfluxReconciler) applyKonfluxApplicationAPI(ctx context.Context, tc *tracking.Client) error {
	log := logf.FromContext(ctx)

	applicationAPI := &konfluxv1alpha1.KonfluxApplicationAPI{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxApplicationAPI",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: applicationapi.CRName,
		},
	}

	log.Info("Applying KonfluxApplicationAPI CR", "name", applicationAPI.Name)
	return tc.ApplyOwned(ctx, applicationAPI)
}

// applyKonfluxImageController creates or updates the KonfluxImageController CR.
// The caller is responsible for checking if image-controller is enabled.
func (r *KonfluxReconciler) applyKonfluxImageController(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxImageControllerSpec
	if owner.Spec.ImageController != nil && owner.Spec.ImageController.Spec != nil {
		spec.KonfluxImageControllerConfigSpec = *owner.Spec.ImageController.Spec
	}
	spec.ComponentMetrics = common.ForwardedComponentMetrics(owner)

	imageController := &konfluxv1alpha1.KonfluxImageController{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxImageController",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: imagecontroller.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxImageController CR", "name", imageController.Name)
	return tc.ApplyOwned(ctx, imageController)
}

// applyKonfluxCertManager creates or updates the KonfluxCertManager CR.
func (r *KonfluxReconciler) applyKonfluxCertManager(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxCertManagerSpec
	if owner.Spec.CertManager != nil {
		spec.CreateClusterIssuer = owner.Spec.CertManager.CreateClusterIssuer
		spec.DistributeClusterCABundle = owner.Spec.CertManager.DistributeClusterCABundle
	}

	certManager := &konfluxv1alpha1.KonfluxCertManager{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxCertManager",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: certmanager.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxCertManager CR", "name", certManager.Name)
	return tc.ApplyOwned(ctx, certManager)
}

// applyKonfluxInternalRegistry creates or updates the KonfluxInternalRegistry CR.
// The caller is responsible for checking if internal registry is enabled.
func (r *KonfluxReconciler) applyKonfluxInternalRegistry(ctx context.Context, tc *tracking.Client) error {
	log := logf.FromContext(ctx)

	registry := &konfluxv1alpha1.KonfluxInternalRegistry{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxInternalRegistry",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: internalregistry.CRName,
		},
	}

	log.Info("Applying KonfluxInternalRegistry CR", "name", registry.Name)
	return tc.ApplyOwned(ctx, registry)
}

// applyKonfluxDefaultTenant creates or updates the KonfluxDefaultTenant CR.
// The caller is responsible for checking if default tenant is enabled.
func (r *KonfluxReconciler) applyKonfluxDefaultTenant(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxDefaultTenantSpec
	if owner.Spec.DefaultTenant != nil && owner.Spec.DefaultTenant.LocalQueue != nil {
		lq := *owner.Spec.DefaultTenant.LocalQueue
		spec.LocalQueue = &lq
	}

	defaultTenantCR := &konfluxv1alpha1.KonfluxDefaultTenant{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxDefaultTenant",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: defaulttenant.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxDefaultTenant CR", "name", defaultTenantCR.Name)
	return tc.ApplyOwned(ctx, defaultTenantCR)
}

// applyKonfluxSegmentBridge creates or updates the KonfluxSegmentBridge CR.
// The caller is responsible for checking if segment-bridge is enabled.
func (r *KonfluxReconciler) applyKonfluxSegmentBridge(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	var spec konfluxv1alpha1.KonfluxSegmentBridgeSpec
	if owner.Spec.Telemetry != nil && owner.Spec.Telemetry.Spec != nil {
		spec = *owner.Spec.Telemetry.Spec
	}

	segmentBridgeCR := &konfluxv1alpha1.KonfluxSegmentBridge{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxSegmentBridge",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: segmentbridge.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxSegmentBridge CR", "name", segmentBridgeCR.Name)
	return tc.ApplyOwned(ctx, segmentBridgeCR)
}

// applyKonfluxMultiKueueTenantSync creates or updates the KonfluxMultiKueueTenantSync CR.
func (r *KonfluxReconciler) applyKonfluxMultiKueueTenantSync(ctx context.Context, tc *tracking.Client, owner *konfluxv1alpha1.Konflux) error {
	log := logf.FromContext(ctx)

	cfg := owner.Spec.MultiKueueTenantSync
	if cfg == nil || cfg.Spec == nil || len(cfg.Spec.SpokeKubeconfigSecretRefs) == 0 {
		// Parent CEL should reject this at admit time; keep a defensive check so a
		// bypassed/outdated CRD cannot apply an empty child Spec and stall reconcile.
		return fmt.Errorf("multiKueueTenantSync.spec.spokeKubeconfigSecretRefs must contain at least one entry when enabled")
	}
	spec := *cfg.Spec

	cr := &konfluxv1alpha1.KonfluxMultiKueueTenantSync{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxMultiKueueTenantSync",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: multikueuetenantsync.CRName,
		},
		Spec: spec,
	}

	log.Info("Applying KonfluxMultiKueueTenantSync CR", "name", cr.Name)
	return tc.ApplyOwned(ctx, cr)
}

// applyKonfluxCLI creates or updates the KonfluxCLI CR.
func (r *KonfluxReconciler) applyKonfluxCLI(ctx context.Context, tc *tracking.Client) error {
	log := logf.FromContext(ctx)

	cliCR := &konfluxv1alpha1.KonfluxCLI{
		TypeMeta: metav1.TypeMeta{
			APIVersion: konfluxv1alpha1.GroupVersion.String(),
			Kind:       "KonfluxCLI",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: clictrl.CRName,
		},
	}

	log.Info("Applying KonfluxCLI CR", "name", cliCR.Name)
	return tc.ApplyOwned(ctx, cliCR)
}

// SetupWithManager sets up the controller with the Manager.
func (r *KonfluxReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&konfluxv1alpha1.Konflux{}).
		Named("konflux").
		// Watch sub-CRs for status changes to aggregate conditions on the parent Konflux CR
		// All resource management (Deployments, Services, etc.) is handled by component-specific reconcilers
		// Watch KonfluxBuildService for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxBuildService{}).
		// Watch KonfluxIntegrationService for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxIntegrationService{}).
		// Watch KonfluxReleaseService for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxReleaseService{}).
		// Watch KonfluxUI for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxUI{}).
		// Watch KonfluxRBAC for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxRBAC{}).
		// Watch KonfluxInfo for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxInfo{}).
		// Watch KonfluxNamespaceLister for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxNamespaceLister{}).
		// Watch KonfluxEnterpriseContract for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxEnterpriseContract{}).
		// Watch KonfluxApplicationAPI for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxApplicationAPI{}).
		// Watch KonfluxImageController for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxImageController{}).
		// Watch KonfluxCertManager for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxCertManager{}).
		// Watch KonfluxInternalRegistry for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxInternalRegistry{}).
		// Watch KonfluxDefaultTenant for any changes to copy conditions to Konflux CR
		Owns(&konfluxv1alpha1.KonfluxDefaultTenant{}).
		Owns(&konfluxv1alpha1.KonfluxSegmentBridge{}).
		Owns(&konfluxv1alpha1.KonfluxMultiKueueTenantSync{}).
		Owns(&konfluxv1alpha1.KonfluxCLI{}).
		Complete(r)
}
