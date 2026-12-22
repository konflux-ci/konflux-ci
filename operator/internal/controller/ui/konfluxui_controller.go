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

package ui

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	consolev1 "github.com/openshift/api/console/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/clock"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	crpredicate "sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	crtsource "sigs.k8s.io/controller-runtime/pkg/source"

	konfluxv1alpha1 "github.com/konflux-ci/konflux-ci/operator/api/v1alpha1"
	"github.com/konflux-ci/konflux-ci/operator/internal/common"
	"github.com/konflux-ci/konflux-ci/operator/internal/condition"
	"github.com/konflux-ci/konflux-ci/operator/internal/constant"
	"github.com/konflux-ci/konflux-ci/operator/internal/controller/segmentbridge"
	"github.com/konflux-ci/konflux-ci/operator/internal/predicate"
	"github.com/konflux-ci/konflux-ci/operator/pkg/clusterinfo"
	"github.com/konflux-ci/konflux-ci/operator/pkg/consolelink"
	"github.com/konflux-ci/konflux-ci/operator/pkg/contenthash"
	"github.com/konflux-ci/konflux-ci/operator/pkg/customization"
	"github.com/konflux-ci/konflux-ci/operator/pkg/dex"
	"github.com/konflux-ci/konflux-ci/operator/pkg/hashedconfigmap"
	"github.com/konflux-ci/konflux-ci/operator/pkg/hashedsecret"
	"github.com/konflux-ci/konflux-ci/operator/pkg/ingress"
	"github.com/konflux-ci/konflux-ci/operator/pkg/kubernetes"
	"github.com/konflux-ci/konflux-ci/operator/pkg/manifests"
	"github.com/konflux-ci/konflux-ci/operator/pkg/oauth2proxy"
	"github.com/konflux-ci/konflux-ci/operator/pkg/segment"
	"github.com/konflux-ci/konflux-ci/operator/pkg/tracking"
)

const (
	// CRName is the singleton name for the KonfluxUI CR.
	CRName = "konflux-ui"
	// FieldManager is the field manager identifier for server-side apply.
	FieldManager = "konflux-ui-controller"
	// crKind is used in error messages to identify this CR type.
	crKind = "KonfluxUI"
	// uiNamespace is the namespace for UI resources
	uiNamespace = "konflux-ui"
	// Metrics scraping constants
	uiServiceMonitorName = "konflux-ui-proxy"
	uiTLSSecretName      = "serving-cert"

	// Deployment names
	proxyDeploymentName = "proxy"
	dexDeploymentName   = "dex"

	// Service names
	proxyServiceName = "proxy"

	// ServiceAccount names
	serviceAccountName = "dex"

	// Container names
	reverseProxyContainerName        = "reverse-proxy"
	oauth2ProxyContainerName         = "oauth2-proxy"
	dexContainerName                 = "dex"
	generateProxyConfigContainerName = "generate-proxy-config"

	// Dex ConfigMap constants
	dexConfigMapBaseName   = "dex"
	dexConfigKey           = "config.yaml"
	dexConfigMapLabel      = "app.kubernetes.io/managed-by-konflux-ui-reconciler"
	dexConfigMapVolumeName = "dex"

	// dexSecretHashAnnotation is stamped on the Dex deployment pod template
	// so a Secret content change updates the pod spec and Kubernetes rolls the Deployment.
	dexSecretHashAnnotation = "konflux.konflux-ci.dev/dex-secret-content-hash" //nolint:gosec // annotation name, not credentials

	// OAuth2 proxy secret names
	oauth2ProxyClientSecretName = "oauth2-proxy-client-secret" //nolint:gosec // not credentials, just resource names
	oauth2ProxyCookieSecretName = "oauth2-proxy-cookie-secret" //nolint:gosec // not credentials, just resource names

	// Segment Secret constants
	segmentSecretBaseName = "segment-bridge-config"
	segmentSecretVolume   = "segment-bridge-config"
	segmentKeyWriteKey    = "key"
	segmentKeyAPIURL      = "url"

	// Watson endpoint constants
	watsonConfigVolumeName = "watson-config"

	// KubeArchive public CA ConfigMap and proxy configuration.
	kubeArchiveCAConfigMapName  = "kubearchive-ca-bundle"
	kubeArchiveCAHashAnnotation = "konflux.konflux-ci.dev/kubearchive-ca-hash"
	kubeArchiveCAPathEnv        = "KUBEARCHIVE_CA_PATH"
	kubeArchiveCAPath           = "/mnt/kubearchive-ca/ca-bundle.crt"

	// Tekton Results public CA ConfigMap and proxy configuration.
	tektonResultsCAConfigMapName  = "tekton-results-ca-bundle"
	tektonResultsCAHashAnnotation = "konflux.konflux-ci.dev/tekton-results-ca-hash"
	tektonResultsCAPathEnv        = "TEKTON_RESULTS_CA_PATH"
	tektonResultsCAPath           = "/mnt/tekton-results-ca/ca-bundle.crt"

	// Kite public CA ConfigMap and proxy configuration.
	kiteCAConfigMapName  = "kite-ca-bundle"
	kiteCAHashAnnotation = "konflux.konflux-ci.dev/kite-ca-hash"
	kiteCAPathEnv        = "KITE_CA_PATH"
	kiteCAPath           = "/mnt/kite-ca/ca-bundle.crt"

	// configMapKind is the Kind the published CA bundles are applied with, and
	// the Kind orphan cleanup lists them under.
	configMapKind = "ConfigMap"
)

// UICleanupGVKs defines which resource types should be cleaned up when they are
// no longer part of the desired state. Only optional/conditional resources are listed here.
// Always-applied resources don't need cleanup (they're always tracked and never become orphans).
var UICleanupGVKs = append([]schema.GroupVersionKind{
	// Ingress is optional - only created when spec.ingress.enabled is true
	{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"},
	// ConsoleLink is optional - only created on OpenShift when ingress is enabled
	{Group: "console.openshift.io", Version: "v1", Kind: "ConsoleLink"},
	// ServiceAccount is optional - only created for OpenShift OAuth when configureLoginWithOpenShift is true
	{Group: "", Version: "v1", Kind: "ServiceAccount"},
	// Secret is optional - only created for OpenShift OAuth when configureLoginWithOpenShift is true
	{Group: "", Version: "v1", Kind: "Secret"},
	// The KubeArchive CA ConfigMap is only created when a source Secret is configured.
	{Group: "", Version: "v1", Kind: configMapKind},
}, kubernetes.ComponentMetricsOrphanCleanupGVKs...)

// UIClusterScopedAllowList restricts which cluster-scoped resources can be deleted
// during orphan cleanup. This is a security measure to prevent attackers from
// triggering deletion of arbitrary cluster resources by adding the owner label.
// Only conditionally-created resources need to be listed here.
// Resources that are always applied don't need protection (they're always tracked).
var UIClusterScopedAllowList = tracking.ClusterScopedAllowList{
	// ConsoleLink is only created on OpenShift when ingress is enabled
	{Group: "console.openshift.io", Version: "v1", Kind: "ConsoleLink"}: sets.New(
		"konflux",
	),
	// Metrics-reader ClusterRole is only applied when componentMetrics is enabled
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}: sets.New(
		"konflux-ui-proxy-metrics-reader",
	),
	// Metrics-reader ClusterRoleBinding is only applied when componentMetrics is enabled
	{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"}: sets.New(
		"prometheus-konflux-ui-proxy-metrics-reader",
	),
}

// KonfluxUIReconciler reconciles a KonfluxUI object
type KonfluxUIReconciler struct {
	client.Client
	Scheme              *runtime.Scheme
	ObjectStore         *manifests.ObjectStore
	ClusterInfo         *clusterinfo.Info
	TokenCreator        kubernetes.TokenCreator
	Clock               clock.Clock
	TokenRotationEvents <-chan event.TypedGenericEvent[client.Object]
	// SecretReader loads metrics TLS and KubeArchive CA Secrets; prefer mgr.GetAPIReader() to avoid stale cache.
	SecretReader client.Reader
}

// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxuis,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxuis/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxuis/finalizers,verbs=update
// +kubebuilder:rbac:groups=konflux.konflux-ci.dev,resources=konfluxsegmentbridges,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=services,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=configmaps,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;create;update;list;watch;patch;delete
// +kubebuilder:rbac:groups=core,resources=namespaces,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=serviceaccounts,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=core,resources=serviceaccounts/token,verbs=create
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings;clusterroles;clusterrolebindings,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,resourceNames=dex;konflux-proxy;konflux-proxy-namespace-lister;konflux-ui-proxy-metrics-reader,verbs=bind;escalate
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,resourceNames=dex;konflux-proxy;konflux-proxy-namespace-lister;prometheus-konflux-ui-proxy-metrics-reader,verbs=bind
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=console.openshift.io,resources=consolelinks,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=monitoring.coreos.com,resources=servicemonitors,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates;issuers,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=config.openshift.io,resources=ingresses,verbs=get
// +kubebuilder:rbac:groups=dex.coreos.com,resources=*,verbs=*

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.19.0/pkg/reconcile
func (r *KonfluxUIReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	// Fetch the KonfluxUI instance
	ui := &konfluxv1alpha1.KonfluxUI{}
	if err := r.Get(ctx, req.NamespacedName, ui); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	log.Info("Reconciling KonfluxUI", "name", ui.Name)

	// Create error handler for consistent error reporting
	errHandler := condition.NewReconcileErrorHandler(log, r.Status(), ui, crKind)

	// Create a tracking client for this reconcile.
	// Resources applied through this client are automatically tracked.
	// At the end of a successful reconcile, orphaned resources are cleaned up.
	tc := tracking.NewClientWithOwnership(r.Client, tracking.OwnershipConfig{
		Owner:             ui,
		OwnerLabelKey:     constant.KonfluxOwnerLabel,
		ComponentLabelKey: constant.KonfluxComponentLabel,
		Component:         string(manifests.UI),
		FieldManager:      FieldManager,
	})

	// Ensure konflux-ui namespace exists
	if err := r.ensureNamespaceExists(ctx, tc); err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonNamespaceCreationFailed, "ensure namespace exists")
	}

	// Determine the endpoint URL for ingress, dex, and oauth2-proxy configuration
	endpoint, err := ingress.DetermineEndpointURL(ctx, r.Client, ui, uiNamespace, r.ClusterInfo)
	if err != nil {
		reason := condition.ReasonEndpointDeterminationFailed
		if errors.Is(err, ingress.ErrFQDNPortWithManagedIngress) {
			reason = condition.ReasonInvalidIngressFQDN
		}
		return errHandler.HandleWithReason(ctx, err, reason, "determine endpoint URL")
	}
	log.Info("Determined endpoint for KonfluxUI", "url", endpoint.String())

	additionalFQDNs := uniqueAdditionalFQDNs(ctx, endpoint.Host, ui.Spec.GetIngress().AdditionalFQDNs)

	// Reconcile Dex ConfigMap first (if configured) to get the ConfigMap name
	// This must happen before applyManifests so we can set the correct ConfigMap reference
	dexConfigMapName, err := r.reconcileDexConfigMap(ctx, ui, endpoint, additionalFQDNs)
	if err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonConfigMapFailed, "reconcile Dex ConfigMap")
	}

	// Reconcile the Segment config Secret for the UI frontend.
	// Creates a content-hashed Secret so the proxy deployment rolls out on changes.
	segmentSecretName, err := r.reconcileSegmentSecret(ctx, tc)
	if err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonSecretCreationFailed, "reconcile segment config secret")
	}

	// Ensure UI secrets are created (including oauth2-proxy-client-secret used by dex and proxy)
	oauth2ProxyClientSecretData, err := r.ensureUISecrets(ctx, tc)
	if err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonSecretCreationFailed, "ensure UI secrets")
	}

	// Publish the public CA before applying the Deployment. Source errors must
	// preserve the last working bundle and proxy configuration.
	kubeArchiveCAHash, err := r.reconcileRouteCA(ctx, tc, ui, kubeArchiveRouteCA)
	if err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonConfigMapFailed, "reconcile KubeArchive CA bundle")
	}

	tektonResultsCAHash, err := r.reconcileRouteCA(ctx, tc, ui, tektonResultsRouteCA)
	if err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonConfigMapFailed, "reconcile Tekton Results CA bundle")
	}

	kiteCAHash, err := r.reconcileRouteCA(ctx, tc, ui, kiteRouteCA)
	if err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonConfigMapFailed, "reconcile Kite CA bundle")
	}

	// Apply all embedded manifests
	if err := r.applyManifests(ctx, tc, ui, dexConfigMapName, segmentSecretName, kubeArchiveCAHash, tektonResultsCAHash, kiteCAHash, endpoint, additionalFQDNs, oauth2ProxyClientSecretData); err != nil {
		return errHandler.HandleApplyError(ctx, err)
	}

	// Reconcile Ingress if enabled (tracked automatically, deleted if not applied)
	// On OpenShift, also creates a ConsoleLink for the application menu
	if err := r.reconcileIngress(ctx, tc, ui, endpoint); err != nil {
		return errHandler.HandleWithReason(ctx, err, condition.ReasonIngressReconcileFailed, "reconcile Ingress")
	}

	scrapeResult := reconcile.Result{}
	if ui.Spec.ComponentMetrics.IsEnabled() && r.TokenCreator != nil {
		// Note: The operator provisions prometheus-scrape-token and configures ServiceMonitor
		// bearerTokenSecret auth here, though Caddy does not enforce bearer token validation
		// on :2112 yet (see Caddyfile TODO for kube-rbac-proxy).
		scraper := kubernetes.OperandMetricsScraperSA(uiNamespace)
		var scrapeErr error
		scrapeResult, scrapeErr = common.ReconcilePrometheusScrapeToken(ctx, common.ScrapeTokenReconcilerConfig{
			Client:               r.Client,
			SecretReader:         r.SecretReader,
			Clock:                r.Clock,
			TokenCreator:         r.TokenCreator,
			Scraper:              scraper,
			OperandNamespace:     uiNamespace,
			ServiceMonitorName:   uiServiceMonitorName,
			MetricsTLSSecretName: uiTLSSecretName,
			Apply: func(applyCtx context.Context, secret *corev1.Secret) error {
				return tc.ApplyOwned(applyCtx, secret)
			},
			ApplyServiceMonitor: func(applyCtx context.Context) error {
				return r.applyOperandServiceMonitor(applyCtx, tc)
			},
		})
		if scrapeErr != nil {
			return errHandler.HandleWithReason(ctx, scrapeErr, condition.ReasonApplyFailed, "reconcile prometheus scrape token")
		}
	}

	// Cleanup orphaned resources - delete any resources with our owner label
	// that weren't applied during this reconcile. This handles cases like
	// disabling Ingress (the Ingress resource is automatically deleted).
	if err := tc.CleanupOrphans(ctx, constant.KonfluxOwnerLabel, ui.Name, UICleanupGVKs,
		tracking.WithClusterScopedAllowList(UIClusterScopedAllowList)); err != nil {
		return errHandler.HandleCleanupError(ctx, err)
	}

	// Check the status of owned deployments and update KonfluxUI status
	if err := condition.UpdateComponentStatuses(ctx, r.Client, ui,
		condition.WithAllowedUnavailableReplicas(client.ObjectKey{Namespace: uiNamespace, Name: dexDeploymentName}, 1)); err != nil {
		return errHandler.HandleStatusUpdateError(ctx, err)
	}

	// Update ingress status
	isOnOpenShift := r.ClusterInfo != nil && r.ClusterInfo.IsOpenShift()
	updateIngressStatus(ui, isOnOpenShift, endpoint)

	// Final status update
	if err := r.Status().Update(ctx, ui); err != nil {
		log.Error(err, "Failed to update final status")
		return ctrl.Result{}, err
	}

	log.Info("Successfully reconciled KonfluxUI")
	return scrapeResult, nil
}

func (r *KonfluxUIReconciler) applyOperandServiceMonitor(ctx context.Context, tc *tracking.Client) error {
	objects, storeErr := r.ObjectStore.GetForComponent(manifests.UI)
	if storeErr != nil {
		return fmt.Errorf("get manifests for ServiceMonitor apply: %w", storeErr)
	}
	return applyServiceMonitorFromObjects(ctx, tc, objects)
}

func applyServiceMonitorFromObjects(ctx context.Context, tc *tracking.Client, objects []client.Object) error {
	sm, ok := common.OperandServiceMonitorFromObjects(objects, uiNamespace, uiServiceMonitorName)
	if !ok {
		return fmt.Errorf("operand ServiceMonitor %s/%s not found in embedded manifests",
			uiNamespace, uiServiceMonitorName)
	}
	if err := common.ApplyMetricsScraperBindingSubjects(uiNamespace, sm); err != nil {
		return fmt.Errorf("apply metrics scraper binding subjects for ServiceMonitor: %w", err)
	}
	return tc.ApplyOwned(ctx, sm)
}

// updateIngressStatus updates the ingress status fields on the KonfluxUI CR.
func updateIngressStatus(ui *konfluxv1alpha1.KonfluxUI, isOnOpenShift bool, endpoint *url.URL) {
	ui.Status.Ingress = &konfluxv1alpha1.IngressStatus{
		Enabled:  ptr.Deref(ui.GetIngressEnabledPreference(), isOnOpenShift),
		Hostname: endpoint.Hostname(),
		URL:      endpoint.String(),
	}
}

func (r *KonfluxUIReconciler) ensureNamespaceExists(ctx context.Context, tc *tracking.Client) error {
	objects, err := r.ObjectStore.GetForComponent(manifests.UI)
	if err != nil {
		return fmt.Errorf("failed to get parsed manifests for UI: %w", err)
	}

	for _, obj := range objects {
		if namespace, ok := obj.(*corev1.Namespace); ok {
			// Validate that the namespace name matches the expected uiNamespace
			if namespace.Name != uiNamespace {
				return fmt.Errorf(
					"unexpected namespace name in manifest: expected %s, got %s", uiNamespace, namespace.Name)
			}
			if err := tc.ApplyOwned(ctx, namespace); err != nil {
				return fmt.Errorf("failed to apply namespace %s: %w", namespace.Name, err)
			}
		}
	}
	return nil
}

type dexSecretKeyRef struct {
	Name string
	Key  string
}

// dexReferencedSecretKeys returns all unique Secret keys referenced by the Dex container.
// This includes the built-in oauth2-proxy-client-secret from the base Dex manifest
// and any SecretKeyRefs configured in spec.dex.dex.env.
func dexReferencedSecretKeys(spec *konfluxv1alpha1.DexDeploymentSpec) []dexSecretKeyRef {
	// Base manifest has CLIENT_SECRET pointing to oauth2-proxy-client-secret / client-secret
	baseEnv := []corev1.EnvVar{
		{
			Name: "CLIENT_SECRET",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: oauth2ProxyClientSecretName,
					},
					Key: "client-secret",
				},
			},
		},
	}

	finalEnv := make([]corev1.EnvVar, len(baseEnv))
	copy(finalEnv, baseEnv)

	if spec != nil && spec.Dex != nil {
		for _, userEnv := range spec.Dex.Env {
			found := false
			for j, e := range finalEnv {
				if e.Name == userEnv.Name {
					finalEnv[j] = userEnv
					found = true
					break
				}
			}
			if !found {
				finalEnv = append(finalEnv, userEnv)
			}
		}
	}

	seen := make(map[string]struct{})
	var refs []dexSecretKeyRef
	for _, env := range finalEnv {
		if env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil {
			name := env.ValueFrom.SecretKeyRef.Name
			key := env.ValueFrom.SecretKeyRef.Key
			id := name + "/" + key
			if _, ok := seen[id]; !ok && name != "" && key != "" {
				seen[id] = struct{}{}
				refs = append(refs, dexSecretKeyRef{Name: name, Key: key})
			}
		}
	}
	return refs
}

// dexSecretHashForApply computes a deterministic combined content hash of all Secrets
// referenced by the Dex container. If a Secret does not exist yet, it is gracefully ignored
// so that initial installation or delayed Secret creation completes normally.
// oauth2ProxyClientSecretData provides carried state from ensureUISecrets to avoid
// stale informer cache reads immediately following Secret creation/updates.
func (r *KonfluxUIReconciler) dexSecretHashForApply(ctx context.Context, ui *konfluxv1alpha1.KonfluxUI, oauth2ProxyClientSecretData map[string][]byte) (string, error) {
	refs := dexReferencedSecretKeys(ui.Spec.Dex)
	if len(refs) == 0 {
		return "", nil
	}

	dataMap := make(map[string]string)
	for _, ref := range refs {
		if ref.Name == oauth2ProxyClientSecretName && oauth2ProxyClientSecretData != nil {
			if val, ok := oauth2ProxyClientSecretData[ref.Key]; ok {
				dataMap[ref.Name+"/"+ref.Key] = string(val)
				continue
			}
		}

		secret := &corev1.Secret{}
		err := r.Get(ctx, types.NamespacedName{Namespace: uiNamespace, Name: ref.Name}, secret)
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return "", fmt.Errorf("failed to get Secret %s/%s: %w", uiNamespace, ref.Name, err)
		}
		if val, ok := secret.Data[ref.Key]; ok {
			dataMap[ref.Name+"/"+ref.Key] = string(val)
		} else if val, ok := secret.StringData[ref.Key]; ok {
			dataMap[ref.Name+"/"+ref.Key] = val
		}
	}

	if len(dataMap) == 0 {
		return "", nil
	}
	return contenthash.Map(dataMap), nil
}

// applyManifests loads and applies all embedded manifests to the cluster.
// Manifests are parsed once and cached; deep copies are used during reconciliation.
// dexConfigMapName is the name of the Dex ConfigMap to use (empty if not configured).
// segmentSecretName is the name of the content-hashed Segment Secret (empty if not configured).
// kubeArchiveCAHash rolls the proxy when the published KubeArchive CA changes.
// tektonResultsCAHash does the same for the published Tekton Results CA.
// kiteCAHash does the same for the published Kite CA.
// endpoint is the base URL used to configure oauth2-proxy.
// additionalFQDNs are normalized alias hosts (already de-duplicated against the primary host).
// oauth2ProxyClientSecretData contains carried state for oauth2-proxy-client-secret.
func (r *KonfluxUIReconciler) applyManifests(ctx context.Context, tc *tracking.Client, ui *konfluxv1alpha1.KonfluxUI, dexConfigMapName, segmentSecretName string, kubeArchiveCAHash string, tektonResultsCAHash string, kiteCAHash string, endpoint *url.URL, additionalFQDNs []string, oauth2ProxyClientSecretData map[string][]byte) error {
	log := logf.FromContext(ctx)

	dexSecretHash, err := r.dexSecretHashForApply(ctx, ui, oauth2ProxyClientSecretData)
	if err != nil {
		return fmt.Errorf("failed to compute Dex secret hash: %w", err)
	}

	objects, err := r.ObjectStore.GetForComponent(manifests.UI)
	if err != nil {
		return fmt.Errorf("failed to get parsed manifests for UI: %w", err)
	}

	metricsEnabled := ui.Spec.ComponentMetrics.IsEnabled()
	deferServiceMonitor := metricsEnabled && r.TokenCreator != nil

	// Resolve whether OpenShift login should be enabled
	openShiftLoginEnabled := isOpenShiftLoginEnabled(ui, r.ClusterInfo)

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
			if err := applyUIDeploymentCustomizations(deployment, ui, r.ClusterInfo, dexConfigMapName, segmentSecretName, dexSecretHash, kubeArchiveCAHash, endpoint, additionalFQDNs); err != nil {
				return fmt.Errorf("failed to apply customizations to deployment %s: %w", deployment.Name, err)
			}
			// Applied after the overlay so the init container exists and keeps
			// the env var it was given.
			applyRouteCA(deployment, tektonResultsRouteCA, tektonResultsCAHash)
			applyRouteCA(deployment, kiteRouteCA, kiteCAHash)
		}

		// Apply customizations for services
		if service, ok := obj.(*corev1.Service); ok {
			applyUIServiceCustomizations(service, ui)
		}

		// Apply customizations for service accounts
		if serviceAccount, ok := obj.(*corev1.ServiceAccount); ok {
			applyUIServiceAccountCustomizations(serviceAccount, openShiftLoginEnabled, endpoint)
		}

		if err := common.ApplyMetricsScraperBindingSubjects(uiNamespace, obj); err != nil {
			return fmt.Errorf("apply metrics scraper binding subjects for %s: %w", obj.GetName(), err)
		}

		if err := tc.ApplyOwned(ctx, obj); err != nil {
			return fmt.Errorf("failed to apply object %s/%s (%s): %w",
				obj.GetNamespace(), obj.GetName(), tracking.GetKind(obj), err)
		}
	}
	return nil
}

// applyUIDeploymentCustomizations applies user-defined customizations to UI deployments.
func applyUIDeploymentCustomizations(deployment *appsv1.Deployment, ui *konfluxv1alpha1.KonfluxUI, clusterInfo *clusterinfo.Info, dexConfigMapName, segmentSecretName, dexSecretHash string, kubeArchiveCAHash string, endpoint *url.URL, additionalFQDNs []string) error {
	switch deployment.Name {
	case proxyDeploymentName:
		applyRouteCA(deployment, kubeArchiveRouteCA, kubeArchiveCAHash)
		proxySpec := ui.Spec.GetProxy()
		deployment.Spec.Replicas = &proxySpec.Replicas
		// Build oauth2-proxy options based on endpoint URL and OpenShift login state
		openShiftLoginEnabled := isOpenShiftLoginEnabled(ui, clusterInfo)
		oauth2ProxyOpts := buildOAuth2ProxyOptions(endpoint, openShiftLoginEnabled, additionalFQDNs)
		// The Caddy image uses a non-numeric USER directive ("caddy"), which
		// prevents Kubernetes from verifying runAsNonRoot on vanilla clusters.
		// OpenShift SCCs inject a numeric UID automatically so this is only
		// needed on non-OpenShift (e.g. Kind).
		needsRunAsUser := clusterInfo == nil || !clusterInfo.IsOpenShift()
		proxyOverlay, err := buildProxyOverlay(ui.Spec.Proxy, ui.Spec.RuntimeConfig, segmentSecretName, kubeArchiveCAHash, needsRunAsUser, oauth2ProxyOpts...)
		if err != nil {
			return err
		}
		if err := proxyOverlay.ApplyToDeployment(deployment); err != nil {
			return err
		}
	case dexDeploymentName:
		dexSpec := ui.Spec.GetDex()
		deployment.Spec.Replicas = &dexSpec.Replicas
		if err := buildDexOverlay(ui.Spec.Dex, dexConfigMapName, dexSecretHash).ApplyToDeployment(deployment); err != nil {
			return err
		}
	}
	return nil
}

// applyUIServiceCustomizations applies user-defined customizations to UI services.
func applyUIServiceCustomizations(service *corev1.Service, ui *konfluxv1alpha1.KonfluxUI) {
	if service.Name != proxyServiceName {
		return
	}

	nodePortSpec := ui.Spec.GetNodePortService()
	if nodePortSpec == nil {
		return
	}

	// Change Service type to NodePort
	service.Spec.Type = corev1.ServiceTypeNodePort

	// Set the HTTPS NodePort if specified
	if nodePortSpec.HTTPSPort != nil {
		for i := range service.Spec.Ports {
			if service.Spec.Ports[i].Name == "web-tls" {
				service.Spec.Ports[i].NodePort = *nodePortSpec.HTTPSPort
				break
			}
		}
	}
}

func applyUIServiceAccountCustomizations(serviceAccount *corev1.ServiceAccount, openShiftLoginEnabled bool, endpoint *url.URL) {
	// no changes are needed if OpenShift Login is disabled or
	// if it's not the ServiceAccount used to authenticate
	// with OpenShift OAuth
	if !openShiftLoginEnabled || serviceAccount.Name != serviceAccountName {
		return
	}

	// initialize Annotations if needed
	if serviceAccount.Annotations == nil {
		serviceAccount.Annotations = make(map[string]string, 1)
	}

	// set OpenShift Annotation
	serviceAccount.Annotations[dex.OpenShiftRedirectURIAnnotation] = endpoint.JoinPath(dex.DexCallbackPath).String()
}

// buildProxyOverlay builds the pod overlay for the proxy deployment.
// runtimeConfig sets RUNTIME_* env vars on the generate-proxy-config init container.
// segmentSecretName is the content-hashed Secret name (empty if segment is not configured).
// kubeArchiveCAHash selects the dedicated KubeArchive CA bundle when non-empty.
// needsRunAsUser injects runAsUser on the reverse-proxy container for non-OpenShift clusters.
// oauth2ProxyOpts are applied to the oauth2-proxy container before user-provided overrides.
func buildProxyOverlay(spec *konfluxv1alpha1.ProxyDeploymentSpec, runtimeConfig *konfluxv1alpha1.RuntimeConfigSpec, segmentSecretName, kubeArchiveCAHash string, needsRunAsUser bool, oauth2ProxyOpts ...customization.ContainerOption) (*customization.PodOverlay, error) {
	// Create CA bundle volume that will be mounted in oauth2-proxy container.
	// The Secret is created by cert-manager from the oauth2-proxy-cert Certificate resource
	// (see operator/upstream-kustomizations/ui/dex/dex.yaml).
	// Uses Projected volume to:
	// 1. Only expose ca.crt (not tls.key or tls.crt) for security
	// 2. Enable automatic certificate rotation via symlinks (subPath blocks updates)
	caVolume := corev1.Volume{
		Name: oauth2proxy.CABundleVolumeName,
		VolumeSource: corev1.VolumeSource{
			Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{
					{
						Secret: &corev1.SecretProjection{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: oauth2proxy.CABundleSecretName,
							},
							Items: []corev1.KeyToPath{
								{
									Key:  oauth2proxy.CABundleSecretKey, // "ca.crt"
									Path: oauth2proxy.CABundleFilename,  // Filename in mounted directory
								},
							},
						},
					},
				},
			},
		},
	}

	// Build the list of pod-level options
	podOpts := []customization.PodOverlayOption{
		customization.WithVolumes(caVolume),
	}

	// Update the segment-bridge-config volume's Secret name when segment is configured.
	// This triggers a deployment rollout because the volume reference changes.
	if segmentSecretName != "" {
		podOpts = append(podOpts, customization.WithSecretVolumeUpdate(segmentSecretVolume, segmentSecretName))
	}

	var reverseProxyOpts []customization.ContainerOption
	if needsRunAsUser {
		reverseProxyOpts = append(reverseProxyOpts, customization.WithRunAsUser(1001))
	}

	// Build init container options for runtime config and optional proxy endpoints.
	initContainerOpts := runtimeConfigOverlays(runtimeConfig)
	if kubeArchiveCAHash != "" {
		initContainerOpts = append(initContainerOpts, customization.WithEnv(corev1.EnvVar{
			Name:  kubeArchiveCAPathEnv,
			Value: kubeArchiveCAPath,
		}))
	}

	if spec == nil {
		if len(initContainerOpts) > 0 {
			podOpts = append(podOpts, customization.WithContainerOpts(
				generateProxyConfigContainerName, customization.DeploymentContext{}, initContainerOpts...,
			))
		}
		podOpts = append(podOpts,
			customization.WithContainerBuilder(reverseProxyContainerName, reverseProxyOpts...)(
				customization.DeploymentContext{},
			),
			customization.WithContainerBuilder(oauth2ProxyContainerName, oauth2ProxyOpts...)(
				customization.DeploymentContext{},
			),
		)
		return customization.NewPodOverlay(podOpts...), nil
	}

	var endpointErr error
	initContainerOpts, podOpts, endpointErr = appendEndpointOverlays(spec.Endpoints, initContainerOpts, podOpts)
	if endpointErr != nil {
		return nil, endpointErr
	}
	initContainerOpts, endpointErr = appendTektonResultsOverlays(spec.TektonResults, initContainerOpts)
	if endpointErr != nil {
		return nil, endpointErr
	}

	// Append user overrides after system options
	reverseProxyOpts = append(reverseProxyOpts, customization.FromContainerSpec(spec.ReverseProxy))
	oauth2ProxyOpts = append(oauth2ProxyOpts, customization.FromContainerSpec(spec.OAuth2Proxy))

	if len(initContainerOpts) > 0 {
		podOpts = append(podOpts, customization.WithContainerOpts(
			generateProxyConfigContainerName, customization.DeploymentContext{}, initContainerOpts...,
		))
	}

	podOpts = append(podOpts,
		customization.WithContainerBuilder(
			reverseProxyContainerName,
			reverseProxyOpts...,
		)(customization.DeploymentContext{Replicas: spec.Replicas}),
		customization.WithContainerBuilder(
			oauth2ProxyContainerName,
			oauth2ProxyOpts...,
		)(customization.DeploymentContext{Replicas: spec.Replicas}),
	)
	return customization.NewPodOverlay(podOpts...), nil
}

// proxyBackendHostnamePattern matches a DNS name with an optional trailing
// dot and an optional numeric port. Empty is valid so Tekton Results can
// clear an override and use DNS discovery. Keep this aligned with the
// kubebuilder Pattern on the proxy hostname fields and with
// proxy_hostname_pattern in generate-proxy-config.sh.
var proxyBackendHostnamePattern = regexp.MustCompile(
	`^$|^[a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?\.?(:[0-9]{1,5})?$`,
)

func validateProxyHostname(hostname string) error {
	if proxyBackendHostnamePattern.MatchString(hostname) {
		return nil
	}
	return fmt.Errorf("invalid proxy hostname: must be a DNS name with an optional numeric port")
}

// appendEndpointOverlays adds init container env vars and pod volumes for each
// enabled optional proxy endpoint. Returns the updated slices.
func appendEndpointOverlays(
	endpoints *konfluxv1alpha1.ProxyEndpointsSpec,
	initOpts []customization.ContainerOption,
	podOpts []customization.PodOverlayOption,
) ([]customization.ContainerOption, []customization.PodOverlayOption, error) {
	if endpoints == nil {
		return initOpts, podOpts, nil
	}

	if endpoints.Kite != nil && endpoints.Kite.Enabled {
		if err := validateProxyHostname(endpoints.Kite.Hostname); err != nil {
			return nil, nil, err
		}
		initOpts = append(initOpts,
			customization.WithEnv(corev1.EnvVar{Name: "KITE_ENABLED", Value: "true"}),
			customization.WithOptionalEnvOverride("KITE_HOSTNAME", endpoints.Kite.Hostname),
		)
	}

	if endpoints.KubeArchive != nil && endpoints.KubeArchive.Enabled {
		if err := validateProxyHostname(endpoints.KubeArchive.Hostname); err != nil {
			return nil, nil, err
		}
		initOpts = append(initOpts,
			customization.WithEnv(corev1.EnvVar{Name: "KUBEARCHIVE_ENABLED", Value: "true"}),
			customization.WithOptionalEnvOverride("KUBEARCHIVE_HOSTNAME", endpoints.KubeArchive.Hostname),
		)
	}

	if endpoints.Watson != nil && endpoints.Watson.Enabled {
		if err := validateProxyHostname(endpoints.Watson.Hostname); err != nil {
			return nil, nil, err
		}
		if endpoints.Watson.SecretName == "" {
			return nil, nil, fmt.Errorf("watson endpoint is enabled but secretName is not set")
		}
		initOpts = append(initOpts,
			customization.WithEnv(corev1.EnvVar{Name: "WATSON_ENABLED", Value: "true"}),
			customization.WithOptionalEnvOverride("WATSON_HOSTNAME", endpoints.Watson.Hostname),
		)
		podOpts = append(podOpts, customization.WithSecretVolumeUpdate(
			watsonConfigVolumeName, endpoints.Watson.SecretName,
		))
	}

	return initOpts, podOpts, nil
}

// appendTektonResultsOverlays configures the core Tekton Results proxy route.
func appendTektonResultsOverlays(
	tektonResults *konfluxv1alpha1.TektonResultsSpec,
	initOpts []customization.ContainerOption,
) ([]customization.ContainerOption, error) {
	if tektonResults == nil {
		return initOpts, nil
	}
	if err := validateProxyHostname(tektonResults.Hostname); err != nil {
		return nil, err
	}
	// WithEnvOverride (not WithOptionalEnvOverride) so an empty hostname clears the
	// override; generate-proxy-config.sh treats an unset/empty value as DNS discovery.
	return append(initOpts,
		customization.WithEnvOverride("TEKTON_RESULTS_HOSTNAME", tektonResults.Hostname),
	), nil
}

// runtimeConfigOverlays returns RUNTIME_* env var options for the
// generate-proxy-config init container. The env vars are read by
// generate-proxy-config.sh to produce runtime-config.js.
func runtimeConfigOverlays(
	runtimeConfig *konfluxv1alpha1.RuntimeConfigSpec,
) []customization.ContainerOption {
	if runtimeConfig == nil {
		return nil
	}
	var opts []customization.ContainerOption
	for key, value := range runtimeConfig.All {
		opts = append(opts, customization.WithEnv(corev1.EnvVar{
			Name: key, Value: value,
		}))
	}
	return opts
}

// buildOAuth2ProxyOptions builds the container options for oauth2-proxy configuration.
// openShiftLoginEnabled controls whether to allow unverified emails (needed for OpenShift OAuth).
// additionalFQDNs must already be normalized (unique, excluding the primary host).
// When aliases are present, oauth2-proxy uses a relative callback built from the
// request Host header (lowercased, default HTTPS port omitted). The primary
// whitelist entry is normalized the same way so it matches that browser host.
func buildOAuth2ProxyOptions(
	endpoint *url.URL,
	openShiftLoginEnabled bool,
	additionalFQDNs []string,
) []customization.ContainerOption {
	primaryHost := endpoint.Host
	if len(additionalFQDNs) > 0 {
		primaryHost = normalizeFQDNHost(endpoint.Host)
	}
	whitelist := append([]string{primaryHost}, additionalFQDNs...)
	opts := []customization.ContainerOption{
		oauth2proxy.WithProvider(),
		oauth2proxy.WithOIDCURLs(endpoint, len(additionalFQDNs) > 0),
		oauth2proxy.WithInternalDexURLs(),
		oauth2proxy.WithCookieConfig(),
		oauth2proxy.WithAuthSettings(),
		oauth2proxy.WithCABundle(),
		oauth2proxy.WithWhitelistDomains(whitelist...),
	}

	// Allow unverified emails when using OpenShift OAuth
	// OpenShift OAuth may not return email verification information
	if openShiftLoginEnabled {
		opts = append(opts, oauth2proxy.WithAllowUnverifiedEmail())
	}

	return opts
}

// uniqueAdditionalFQDNs returns de-duplicated additional FQDNs that are not
// empty and not equal to the primary host. Hosts are normalized to lowercase
// and the default HTTPS port (:443) is stripped so DNS-equivalent spellings
// collapse. When equivalent entries are dropped, an Info log is emitted so
// misconfiguration is visible rather than silently collapsed.
func uniqueAdditionalFQDNs(ctx context.Context, primaryHost string, additional []string) []string {
	primaryNorm := normalizeFQDNHost(primaryHost)
	seen := map[string]struct{}{primaryNorm: {}}
	out := make([]string, 0, len(additional))
	var ignored []string
	for _, provided := range additional {
		provided = strings.TrimSpace(provided)
		normalized := normalizeFQDNHost(provided)
		if normalized == "" {
			continue
		}
		if _, ok := seen[normalized]; ok {
			ignored = append(ignored, provided)
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, normalized)
	}
	if len(ignored) > 0 {
		logf.FromContext(ctx).Info("Equivalent ingress.additionalFQDNs entries were provided and were deduplicated",
			"primaryHost", primaryNorm, "ignored", ignored, "kept", out)
	}
	return out
}

// normalizeFQDNHost lowercases a host[:port] value and strips the default HTTPS
// port so "Example.COM:443" and "example.com" compare equal. Non-443 ports
// (including :80) are kept so they are not collapsed into HTTPS Dex callbacks.
func normalizeFQDNHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	host = strings.ToLower(host)
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		return host
	}
	if port == "443" {
		return h
	}
	return net.JoinHostPort(h, port)
}

// buildDexOverlay builds the pod overlay for the dex deployment.
// dexSecretHash is the content hash of Secrets referenced by Dex (stamped as a pod template annotation).
func buildDexOverlay(spec *konfluxv1alpha1.DexDeploymentSpec, configMapName, dexSecretHash string) *customization.PodOverlay {
	opts := []customization.PodOverlayOption{
		customization.WithConfigMapVolumeUpdate(dexConfigMapVolumeName, configMapName),
	}

	if dexSecretHash != "" {
		opts = append(opts, customization.WithAnnotation(dexSecretHashAnnotation, dexSecretHash))
	} else {
		opts = append(opts, customization.WithAnnotation(dexSecretHashAnnotation, ""))
	}

	// Build container options
	var containerOpts []customization.ContainerOption

	// Add user-provided container customizations if spec is provided
	if spec != nil {
		containerOpts = append(containerOpts, customization.FromContainerSpec(spec.Dex))
		opts = append(opts, customization.WithContainerOpts(
			dexContainerName,
			customization.DeploymentContext{Replicas: spec.Replicas},
			containerOpts...,
		))
	} else if len(containerOpts) > 0 {
		// Only add container opts if we have any (e.g., OpenShift login enabled but no spec)
		opts = append(opts, customization.WithContainerOpts(
			dexContainerName,
			customization.DeploymentContext{},
			containerOpts...,
		))
	}

	return customization.NewPodOverlay(opts...)
}

// ensureUISecrets ensures that UI secrets exist and are properly configured.
// Only generates secret values if they don't already exist (preserves existing secrets).
// Uses the tracking client so secrets are tracked and not orphaned during cleanup.
// Returns the data map of oauth2-proxy-client-secret as carried state for deployment pod template hashing.
func (r *KonfluxUIReconciler) ensureUISecrets(ctx context.Context, tc *tracking.Client) (map[string][]byte, error) {
	// Helper for the actual reconciliation logic
	ensureSecret := func(name, key string, length int, urlSafe bool) (map[string][]byte, error) {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: uiNamespace,
			},
		}

		// Use the tracking client's CreateOrUpdate which tracks the object
		// regardless of whether it was created, updated, or unchanged
		_, err := tc.CreateOrUpdate(ctx, secret, func() error {
			// 1. Ensure Ownership/Labels (Updates if missing)
			if err := tc.SetOwnership(secret); err != nil {
				return err
			}

			// 2. Only generate data if it doesn't already exist
			if secret.Data == nil {
				secret.Data = make(map[string][]byte)
			}

			if len(secret.Data[key]) == 0 {
				val, err := generateRandomBytes(length, urlSafe)
				if err != nil {
					return err
				}
				secret.Data[key] = val
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return secret.Data, nil
	}

	// Execute for both secrets
	clientSecretData, err := ensureSecret(oauth2ProxyClientSecretName, "client-secret", 20, true)
	if err != nil {
		return nil, fmt.Errorf("client-secret: %w", err)
	}
	if _, err := ensureSecret(oauth2ProxyCookieSecretName, "cookie-secret", 16, false); err != nil {
		return nil, fmt.Errorf("cookie-secret: %w", err)
	}
	return clientSecretData, nil
}

// generateRandomBytes generates a random secret value with the specified encoding.
func generateRandomBytes(length int, urlSafe bool) ([]byte, error) {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if urlSafe {
		return []byte(base64.RawURLEncoding.EncodeToString(b)), nil
	}
	return []byte(base64.StdEncoding.EncodeToString(b)), nil
}

// reconcileDexConfigMap creates or updates the Dex ConfigMap based on the DexConfig in the CR.
// It generates a content-based hash suffix for the ConfigMap name (like kustomize),
// cleans up old ConfigMaps, and returns the new ConfigMap name.
// endpoint is the UI endpoint; the Dex issuer may use ResolveDexEndpoint(endpoint).
// additionalFQDNs are normalized alias hosts used for Dex redirect URIs.
func (r *KonfluxUIReconciler) reconcileDexConfigMap(ctx context.Context, ui *konfluxv1alpha1.KonfluxUI, endpoint *url.URL, additionalFQDNs []string) (string, error) {
	// Resolve whether OpenShift login should be enabled
	openShiftLoginEnabled := isOpenShiftLoginEnabled(ui, r.ClusterInfo)

	// Determine the effective endpoint: use CR spec values if provided, otherwise use the determined endpoint
	effectiveEndpoint := ui.ResolveDexEndpoint(endpoint)

	// When aliases are set, oauth2-proxy builds callbacks from the browser Host
	// header on the UI host. Pass that host already normalized so Dex's exact
	// redirect_uri match succeeds; the issuer stays on effectiveEndpoint.
	primaryOAuth2Host := ""
	if len(additionalFQDNs) > 0 {
		primaryOAuth2Host = normalizeFQDNHost(endpoint.Host)
	}

	var dexConfig *dex.Config
	if ui.HasDexConfig() {
		dexParams := ui.Spec.GetDex().Config.DeepCopy()
		// Set the resolved OpenShift login value
		dexParams.ConfigureLoginWithOpenShift = &openShiftLoginEnabled
		dexConfig = dex.NewDexConfig(effectiveEndpoint, dexParams, primaryOAuth2Host, additionalFQDNs)
	} else {
		dexConfig = dex.NewDexConfig(
			effectiveEndpoint,
			&dex.DexParams{
				// EnablePasswordDB defaults to true when no connectors are configured
				ConfigureLoginWithOpenShift: &openShiftLoginEnabled,
			},
			primaryOAuth2Host,
			additionalFQDNs,
		)
	}

	configYAML, err := dexConfig.ToYAML()
	if err != nil {
		return "", fmt.Errorf("failed to marshal Dex config to YAML: %w", err)
	}

	// Use hashedconfigmap to apply the ConfigMap with content-based hash suffix
	hcm := hashedconfigmap.New(
		r.Client,
		r.Scheme,
		dexConfigMapBaseName,
		uiNamespace,
		dexConfigKey,
		dexConfigMapLabel,
		FieldManager,
	)

	result, err := hcm.Apply(ctx, string(configYAML), ui)
	if err != nil {
		return "", err
	}

	return result.ConfigMapName, nil
}

// reconcileSegmentSecret creates a content-hashed Secret in the konflux-ui namespace
// containing the Segment write key and API URL. The Secret is mounted into the
// reverse proxy container.
//
// The Secret name includes a hash suffix derived from its content, so whenever the
// Segment key or API URL changes the name changes, which updates the volume reference
// in the proxy Deployment and triggers a rollout.
//
// Returns the full Secret name (base + hash) for the volume reference, or empty string
// if no Segment key is configured (the tracking client will clean up any stale Secret).
func (r *KonfluxUIReconciler) reconcileSegmentSecret(ctx context.Context, tc *tracking.Client) (string, error) {
	log := logf.FromContext(ctx)

	// Fetch the KonfluxSegmentBridge CR to read the segment configuration
	segmentBridge := &konfluxv1alpha1.KonfluxSegmentBridge{}
	if err := r.Get(ctx, client.ObjectKey{Name: segmentbridge.CRName}, segmentBridge); err != nil {
		if client.IgnoreNotFound(err) != nil {
			return "", fmt.Errorf("failed to get KonfluxSegmentBridge CR: %w", err)
		}
		log.Info("KonfluxSegmentBridge CR not found, skipping segment config secret")
		return "", nil
	}

	// Resolve the write key. segmentKeySecretRef is ignored when segmentKey is set,
	// so the Secret lookup is skipped entirely in that case (see segment.ResolveWriteKey).
	var secretKey string
	if segmentBridge.Spec.GetSegmentKey() == "" {
		var err error
		secretKey, err = segment.ResolveWriteKeySecretRef(ctx, r.Client, constant.SegmentBridgeNamespace, segmentBridge.Spec.GetSegmentKeySecretRef())
		if err != nil {
			return "", fmt.Errorf("failed to resolve segmentKeySecretRef: %w", err)
		}
	}

	segmentKey, source := segment.ResolveWriteKey(segmentBridge.Spec.GetSegmentKey(), secretKey)
	if !segment.LogWriteKeyResolution(log, segmentKey, source) {
		return "", nil
	}

	// The browser Segment SDK (analytics-next) expects a bare "apiHost" with
	// no scheme -- it builds the request URL itself as `${protocol}://${apiHost}`.
	// GetSegmentAPIURL() always returns a full "https://..." URL (required by
	// the CronJob's SEGMENT_BATCH_API), so strip the scheme here for this
	// browser-facing consumer only. See segment.ExtractURLHostAndPath for details.
	apiURL := segment.ExtractURLHostAndPath(segmentBridge.Spec.GetSegmentAPIURL())

	// Create the content-hashed Secret and apply it via the tracking client
	secret := hashedsecret.Build(
		segmentSecretBaseName,
		uiNamespace, map[string]string{
			segmentKeyWriteKey: segmentKey,
			segmentKeyAPIURL:   apiURL,
		},
	)

	log.Info("Applying segment config secret", "name", secret.Name, "apiURL", apiURL)
	if err := tc.ApplyOwned(ctx, secret); err != nil {
		return "", fmt.Errorf("failed to apply segment config secret: %w", err)
	}

	return secret.Name, nil
}

// mapSegmentBridgeToUI maps KonfluxSegmentBridge events to KonfluxUI reconcile requests
// so that changes to the Segment configuration trigger a UI reconcile.
func (r *KonfluxUIReconciler) mapSegmentBridgeToUI(_ context.Context, _ client.Object) []ctrl.Request {
	return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
}

// mapSegmentKeySecretToUI maps external Segment write-key Secret changes to the
// singleton KonfluxUI reconcile request so rotated keys propagate into the UI.
func (r *KonfluxUIReconciler) mapSegmentKeySecretToUI(ctx context.Context, obj client.Object) []ctrl.Request {
	secret, ok := obj.(*corev1.Secret)
	if !ok || secret.GetNamespace() != constant.SegmentBridgeNamespace {
		return nil
	}

	sb := &konfluxv1alpha1.KonfluxSegmentBridge{}
	if err := r.Get(ctx, client.ObjectKey{Name: segmentbridge.CRName}, sb); err != nil {
		return nil
	}

	ref := sb.Spec.GetSegmentKeySecretRef()
	if ref == nil || ref.Name != secret.GetName() {
		return nil
	}

	return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
}

// mapDexSecretToUI maps changes to Secrets in the konflux-ui namespace that are
// referenced by Dex (including oauth2-proxy-client-secret and connector secrets)
// to the singleton KonfluxUI reconcile request.
func (r *KonfluxUIReconciler) mapDexSecretToUI(ctx context.Context, obj client.Object) []ctrl.Request {
	if obj.GetNamespace() != uiNamespace {
		return nil
	}

	secretName := obj.GetName()
	if secretName == oauth2ProxyClientSecretName {
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
	}

	ui := &konfluxv1alpha1.KonfluxUI{}
	if err := r.Get(ctx, client.ObjectKey{Name: CRName}, ui); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		// Transient Get failure: enqueue so the Secret event is not dropped
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
	}

	if dexSpec := ui.Spec.Dex; dexSpec != nil && dexSpec.Dex != nil {
		for _, envVar := range dexSpec.Dex.Env {
			if envVar.ValueFrom != nil && envVar.ValueFrom.SecretKeyRef != nil {
				if envVar.ValueFrom.SecretKeyRef.Name == secretName {
					return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: CRName}}}
				}
			}
		}
	}

	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *KonfluxUIReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&konfluxv1alpha1.KonfluxUI{}).
		Named("konfluxui").
		// Use predicates to filter out unnecessary updates and prevent reconcile loops
		// Deployments: watch spec changes AND readiness status changes
		Owns(&appsv1.Deployment{}, builder.WithPredicates(predicate.DeploymentReadinessPredicate)).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&corev1.Secret{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Namespace{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&rbacv1.ClusterRole{}).
		Owns(&rbacv1.ClusterRoleBinding{}).
		Owns(&networkingv1.Ingress{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&certmanagerv1.Certificate{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Owns(&certmanagerv1.Issuer{}, builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Watches(&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.mapCAConfigMapToUI(kubeArchiveRouteCA)),
			builder.WithPredicates(crpredicate.ResourceVersionChangedPredicate{})).
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapCASecretToUI(kubeArchiveRouteCA)),
			builder.WithPredicates(crpredicate.ResourceVersionChangedPredicate{})).
		Watches(&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.mapCAConfigMapToUI(tektonResultsRouteCA)),
			builder.WithPredicates(crpredicate.ResourceVersionChangedPredicate{})).
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapCASecretToUI(tektonResultsRouteCA)),
			builder.WithPredicates(crpredicate.ResourceVersionChangedPredicate{})).
		Watches(&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.mapCAConfigMapToUI(kiteRouteCA)),
			builder.WithPredicates(crpredicate.ResourceVersionChangedPredicate{})).
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapCASecretToUI(kiteRouteCA)),
			builder.WithPredicates(crpredicate.ResourceVersionChangedPredicate{})).
		// Watch KonfluxSegmentBridge CR so Segment config changes trigger a UI reconcile
		Watches(&konfluxv1alpha1.KonfluxSegmentBridge{},
			handler.EnqueueRequestsFromMapFunc(r.mapSegmentBridgeToUI),
			builder.WithPredicates(predicate.IgnoreStatusUpdatesPredicate)).
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapSegmentKeySecretToUI),
			builder.WithPredicates(
				crpredicate.NewPredicateFuncs(func(o client.Object) bool {
					return o.GetNamespace() == constant.SegmentBridgeNamespace
				}),
			)).
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapDexSecretToUI),
			builder.WithPredicates(
				crpredicate.NewPredicateFuncs(func(o client.Object) bool {
					return o.GetNamespace() == uiNamespace
				}),
			))

	// ConsoleLink CRD only exists on OpenShift; skip watch on non-OpenShift clusters
	// to avoid informer startup failures when the CRD is absent.
	if r.ClusterInfo != nil && r.ClusterInfo.IsOpenShift() {
		b = b.Owns(&consolev1.ConsoleLink{})
	}
	if sm, ok := common.OperandServiceMonitorWatchObjectIfInstalled(mgr.GetRESTMapper()); ok {
		b = b.Owns(sm)
	}

	if r.TokenCreator != nil {
		// serving-cert is created by cert-manager (not CR ownerRefs).
		b = b.Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
				if obj.GetNamespace() != uiNamespace {
					return nil
				}
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: CRName}}}
			}),
			builder.WithPredicates(predicate.MetricsTLSSecretNamedPredicate(uiTLSSecretName)),
		)
	}
	if r.TokenRotationEvents != nil && r.TokenCreator != nil {
		b = b.WatchesRawSource(crtsource.Channel(
			r.TokenRotationEvents,
			handler.EnqueueRequestsFromMapFunc(func(_ context.Context, _ client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: CRName}}}
			}),
		))
	}

	return b.Complete(r)
}

// reconcileIngress creates or updates the Ingress resource for KonfluxUI when enabled.
// If ingress is disabled, the resource is not applied and will be automatically
// cleaned up by the tracking client's CleanupOrphans method.
func (r *KonfluxUIReconciler) reconcileIngress(ctx context.Context, tc *tracking.Client, ui *konfluxv1alpha1.KonfluxUI, endpoint *url.URL) error {
	log := logf.FromContext(ctx)

	// If ingress is not enabled, don't apply it.
	// The tracking client will delete it during CleanupOrphans since it wasn't applied.
	// Ingress defaults to enabled on OpenShift, disabled otherwise.
	isOnOpenShift := r.ClusterInfo != nil && r.ClusterInfo.IsOpenShift()
	if !ptr.Deref(ui.GetIngressEnabledPreference(), isOnOpenShift) {
		log.Info("Ingress is disabled, skipping (will be cleaned up if exists)")
		return nil
	}

	hostname := endpoint.Hostname()
	log.Info("Reconciling Ingress", "hostname", hostname)

	ingressResource := ingress.BuildForUI(ui, uiNamespace, hostname)

	if err := tc.ApplyOwned(ctx, ingressResource); err != nil {
		return fmt.Errorf("failed to apply ingress: %w", err)
	}

	// On OpenShift, also create a ConsoleLink for the application menu
	if isOnOpenShift {
		consoleLinkResource := consolelink.Build(endpoint)
		if err := tc.ApplyOwned(ctx, consoleLinkResource); err != nil {
			return fmt.Errorf("failed to apply ConsoleLink: %w", err)
		}
	}

	return nil
}

// isOpenShiftLoginEnabled checks if OpenShift login should be enabled.
// Returns true if running on OpenShift AND the ConfigureLoginWithOpenShift option is nil or true.
// This means OpenShift login is enabled by default on OpenShift unless explicitly disabled.
func isOpenShiftLoginEnabled(ui *konfluxv1alpha1.KonfluxUI, clusterInfo *clusterinfo.Info) bool {
	// Must be running on OpenShift
	if clusterInfo == nil || !clusterInfo.IsOpenShift() {
		return false
	}

	// Default to true on OpenShift unless explicitly disabled
	return ptr.Deref(ui.GetOpenShiftLoginPreference(), true)
}
