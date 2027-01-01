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

package v1alpha1

import (
	"fmt"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// InstallationType defines the installation mode for Konflux.
// +kubebuilder:validation:Enum=standard;spoke
type InstallationType string

const (
	// InstallationTypeStandard deploys all core Konflux services.
	InstallationTypeStandard InstallationType = "standard"
	// InstallationTypeSpoke deploys Info and RBAC for a MultiKueue spoke cluster.
	// Opt-in components may also deploy their required PKI resources.
	InstallationTypeSpoke InstallationType = "spoke"
)

// KonfluxSpec defines the desired state of Konflux.
type KonfluxSpec struct {
	// InstallationType selects the set of services the operator deploys.
	// "standard" deploys all core services; "spoke" deploys Info and RBAC
	// for a MultiKueue spoke cluster.
	// Optional components (imageController, internalRegistry, telemetry)
	// remain independently toggleable via their own enabled fields. Enabling
	// imageController or internalRegistry in spoke also deploys cert-manager
	// resources for their TLS certificates.
	// Defaults to "standard" if not specified.
	// Cannot be changed after the Konflux CR is created.
	// +optional
	// +kubebuilder:default=standard
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="installationType is immutable. To change it, delete and recreate the Konflux CR."
	InstallationType InstallationType `json:"installationType,omitempty"`

	// ApplicationAPI configures the application-api component.
	// Deployed in standard installation type.
	// +optional
	ApplicationAPI *ApplicationAPIConfig `json:"applicationAPI,omitempty"`

	// ImageController configures the image-controller component.
	// The runtime configuration is copied to the KonfluxImageController CR by the operator.
	// +optional
	ImageController *ImageControllerConfig `json:"imageController,omitempty"`

	// KonfluxUI configures the UI component.
	// The runtime configuration is copied to the KonfluxUI CR by the operator.
	// +optional
	KonfluxUI *KonfluxUIConfig `json:"ui,omitempty"`

	// KonfluxIntegrationService configures the integration-service component.
	// The runtime configuration is copied to the KonfluxIntegrationService CR by the operator.
	// +optional
	KonfluxIntegrationService *IntegrationServiceConfig `json:"integrationService,omitempty"`

	// KonfluxReleaseService configures the release-service component.
	// The runtime configuration is copied to the KonfluxReleaseService CR by the operator.
	// +optional
	KonfluxReleaseService *ReleaseServiceConfig `json:"releaseService,omitempty"`

	// KonfluxBuildService configures the build-service component.
	// The runtime configuration is copied to the KonfluxBuildService CR by the operator.
	// +optional
	KonfluxBuildService *BuildServiceConfig `json:"buildService,omitempty"`

	// NamespaceLister configures the namespace-lister component.
	// The runtime configuration is copied to the KonfluxNamespaceLister CR by the operator.
	// +optional
	NamespaceLister *NamespaceListerConfig `json:"namespaceLister,omitempty"`

	// KonfluxInfo configures the info component.
	// The runtime configuration is copied to the KonfluxInfo CR by the operator.
	// +optional
	KonfluxInfo *KonfluxInfoConfig `json:"info,omitempty"`

	// EnterpriseContract configures the enterprise-contract component.
	// The runtime configuration is copied to the KonfluxEnterpriseContract CR by the operator.
	// +optional
	EnterpriseContract *EnterpriseContractConfig `json:"enterpriseContract,omitempty"`

	// CertManager configures the cert-manager component.
	// The runtime configuration is copied to the KonfluxCertManager CR by the operator.
	// +optional
	CertManager *CertManagerConfig `json:"certManager,omitempty"`

	// InternalRegistry configures the internal registry component.
	// Controls whether the KonfluxInternalRegistry CR is created by the operator.
	// +optional
	InternalRegistry *InternalRegistryConfig `json:"internalRegistry,omitempty"`

	// DefaultTenant configures the default tenant component.
	// The default tenant provides a namespace accessible by all authenticated users.
	// Controls whether the KonfluxDefaultTenant CR is created by the operator.
	// +optional
	DefaultTenant *DefaultTenantConfig `json:"defaultTenant,omitempty"`

	// Telemetry configures the user-facing telemetry component
	// (internally backed by segment-bridge).
	// When enabled, the operator deploys a CronJob that collects anonymized usage
	// data from the cluster and sends it to Segment for analysis.
	// The runtime configuration is copied to the KonfluxSegmentBridge CR by the operator.
	// +optional
	Telemetry *TelemetryConfig `json:"telemetry,omitempty"`

	// MultiKueueTenantSync configures hub→spoke tenant Namespace and LocalQueue sync
	// for MultiKueue. When enabled, the operator deploys a CronJob that
	// mounts spoke kubeconfig Secrets referenced in the spec.
	// The runtime configuration is copied to the KonfluxMultiKueueTenantSync CR.
	// Independently toggleable; intended for hub/standard installs.
	// Disabling deletes the owned tenant-sync Namespace (and any Secrets in it);
	// same pattern as other optional components — see issue #10785.
	//
	// EXPERIMENTAL: this feature and its API are experimental. Spec shape and
	// behavior may change in non-backward-compatible ways without a stability
	// guarantee.
	// +optional
	MultiKueueTenantSync *MultiKueueTenantSyncConfig `json:"multiKueueTenantSync,omitempty"`

	// RBAC configures the RBAC component.
	// Deployed in both standard and spoke installation types.
	// +optional
	RBAC *RBACConfig `json:"rbac,omitempty"`

	// CLI configures the CLI component.
	// Deployed in standard installation type.
	// +optional
	CLI *CLIConfig `json:"cli,omitempty"`

	// ComponentMetrics controls Prometheus scrape resources for metrics-enabled components
	// (see operator/docs/component-monitoring.md#scope). When disabled, those reconcilers
	// do not apply ServiceMonitor, metrics-reader RBAC, or operand scrape-token resources.
	// +optional
	ComponentMetrics *ComponentMetricsConfig `json:"componentMetrics,omitempty"`
}

// ImageControllerConfig defines the configuration for the image-controller component.
// The Enabled field controls whether the component is deployed (optional, defaults to false).
// The Spec field is the runtime configuration passed to the KonfluxImageController CR.
type ImageControllerConfig struct {
	// Enabled indicates whether image-controller should be deployed.
	// If false or unset, the component CR will not be created.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// Spec configures the image-controller component (excludes componentMetrics; see spec.componentMetrics).
	// +optional
	Spec *KonfluxImageControllerConfigSpec `json:"spec,omitempty"`
}

// KonfluxUIConfig defines the configuration for the UI component.
// Deployment is controlled by the installationType field on KonfluxSpec.
// The Spec field is the runtime configuration passed to the component.
type KonfluxUIConfig struct {
	// Spec configures the UI component (excludes componentMetrics; see spec.componentMetrics).
	// +optional
	Spec *KonfluxUIConfigSpec `json:"spec,omitempty"`
}

// IntegrationServiceConfig defines the configuration for the integration-service component.
// Deployment is controlled by the installationType field on KonfluxSpec.
// The Spec field is the runtime configuration passed to the component.
type IntegrationServiceConfig struct {
	// Spec configures the integration-service component (excludes componentMetrics; see spec.componentMetrics).
	// +optional
	Spec *KonfluxIntegrationServiceConfigSpec `json:"spec,omitempty"`
}

// ReleaseServiceConfig defines the configuration for the release-service component.
// Deployment is controlled by the installationType field on KonfluxSpec.
// The Spec field is the runtime configuration passed to the component.
type ReleaseServiceConfig struct {
	// Spec configures the release-service component (excludes componentMetrics; see spec.componentMetrics).
	// +optional
	Spec *KonfluxReleaseServiceConfigSpec `json:"spec,omitempty"`
}

// BuildServiceConfig defines the configuration for the build-service component.
// Deployment is controlled by the installationType field on KonfluxSpec.
// The Spec field is the runtime configuration passed to the component.
type BuildServiceConfig struct {
	// Spec configures the build-service component (excludes componentMetrics; see spec.componentMetrics).
	// +optional
	Spec *KonfluxBuildServiceConfigSpec `json:"spec,omitempty"`
}

// NamespaceListerConfig defines the configuration for the namespace-lister component.
// Deployment is controlled by the installationType field on KonfluxSpec.
// The Spec field is the runtime configuration passed to the component.
type NamespaceListerConfig struct {
	// Spec configures the namespace-lister component (excludes componentMetrics; see spec.componentMetrics).
	// +optional
	Spec *KonfluxNamespaceListerConfigSpec `json:"spec,omitempty"`
}

// EnterpriseContractConfig defines the configuration for the enterprise-contract component.
// Deployment is controlled by the installationType field on KonfluxSpec.
type EnterpriseContractConfig struct {
	// SkipPolicies disables deployment of EnterpriseContractPolicy resources.
	// When true, only CRDs, namespace, RBAC, and ConfigMap are deployed;
	// users are expected to manage policies externally.
	// +optional
	SkipPolicies bool `json:"skipPolicies,omitempty"`
}

// CertManagerConfig defines the configuration for the cert-manager component.
// Deployed in standard installations and when imageController or internalRegistry
// is enabled in spoke installations.
type CertManagerConfig struct {
	// CreateClusterIssuer controls whether cluster issuer resources are created.
	// Defaults to true if not specified.
	// When false, an external ClusterIssuer named konflux-issuer must provide
	// certificates for components that depend on it.
	// +optional
	CreateClusterIssuer *bool `json:"createClusterIssuer,omitempty"`

	// DistributeClusterCABundle controls whether the operator applies the
	// trust-manager Bundle that populates cluster-wide trusted-ca ConfigMaps.
	// When nil, the effective default is platform-aware:
	//   - OpenShift: false (native per-namespace CA injection is used instead)
	//   - Non-OpenShift (Kind, upstream): true (trust-manager Bundle needed
	//     for Tekton git resolver and similar consumers)
	// Set explicitly to override the platform detection.
	// When distribution is disabled, this controller does not apply the Bundle.
	// Orphan cleanup removes a trusted-ca Bundle owned by this controller.
	// A Bundle it does not own is left in place, including one created earlier
	// by the internal registry controller and one deployed by GitOps.
	// On OpenShift, set this field to true for KonfluxCertManager to adopt and
	// keep managing an existing Bundle.
	// Copied to the KonfluxCertManager CR by the operator.
	// +optional
	DistributeClusterCABundle *bool `json:"distributeClusterCABundle,omitempty"`
}

// InternalRegistryConfig defines the configuration for the internal registry component.
type InternalRegistryConfig struct {
	// Enabled controls whether internal registry resources are deployed.
	// Defaults to false if not specified.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
}

// DefaultTenantConfig defines the configuration for the default tenant component.
// The default tenant provides a namespace accessible by all authenticated users.
type DefaultTenantConfig struct {
	// Enabled controls whether the default tenant is created.
	// Defaults to true if not specified.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// LocalQueue opts into provisioning a Kueue LocalQueue in default-tenant.
	// Copied to KonfluxDefaultTenant.spec.localQueue when the child CR is applied.
	// Defaults to omitted/disabled (no LocalQueue).
	// +optional
	LocalQueue *DefaultTenantLocalQueueSpec `json:"localQueue,omitempty"`
}

// ComponentMetricsConfig controls Prometheus scrape resources for underlying services.
type ComponentMetricsConfig struct {
	// Enabled controls whether scrape resources are deployed for metrics-enabled components
	// (see operator/docs/component-monitoring.md#scope). HTTPS operands on the operator
	// scrape-token model use reconciler-managed prometheus-scrape-token; legacy interim
	// operands use static-token HTTP scraping until migrated.
	// Defaults to true when unset.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
}

// IsEnabled reports whether component metrics scraping resources should be deployed.
// Defaults to true when c is nil or Enabled is unset.
func (c *ComponentMetricsConfig) IsEnabled() bool {
	if c == nil || c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// TelemetryConfig defines the user-facing telemetry configuration.
// Internally, this configures the segment-bridge component.
// The Enabled field controls whether the component is deployed.
// The Spec field is the runtime configuration passed to the KonfluxSegmentBridge CR.
type TelemetryConfig struct {
	// Enabled controls whether the telemetry CronJob is deployed.
	// Defaults to false if not specified.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// Spec configures the telemetry component.
	// +optional
	Spec *KonfluxSegmentBridgeSpec `json:"spec,omitempty"`
}

// MultiKueueTenantSyncConfig defines the user-facing MultiKueue tenant sync configuration.
// The Enabled field controls whether the component is deployed.
// The Spec field is the runtime configuration passed to the KonfluxMultiKueueTenantSync CR.
//
// EXPERIMENTAL: this feature and its API are experimental. Spec shape and
// behavior may change in non-backward-compatible ways without a stability
// guarantee.
// +kubebuilder:validation:XValidation:rule="!has(self.enabled) || !self.enabled || (has(self.spec) && has(self.spec.spokeKubeconfigSecretRefs) && size(self.spec.spokeKubeconfigSecretRefs) > 0)",message="spec.spokeKubeconfigSecretRefs must contain at least one entry when multiKueueTenantSync is enabled"
type MultiKueueTenantSyncConfig struct {
	// Enabled controls whether the tenant-sync CronJob is deployed.
	// Defaults to false if not specified.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// Spec configures the MultiKueue tenant sync component.
	// Required (with at least one spokeKubeconfigSecretRefs entry) when enabled is true.
	// +optional
	Spec *KonfluxMultiKueueTenantSyncSpec `json:"spec,omitempty"`
}

// KonfluxInfoConfig defines the configuration for the info component.
// Info is deployed in both standard and spoke installation types.
// The Spec field is the runtime configuration passed to the component.
type KonfluxInfoConfig struct {
	// Spec configures the info component.
	// +optional
	Spec *KonfluxInfoSpec `json:"spec,omitempty"`
}

// ApplicationAPIConfig defines the configuration for the application-api component.
// Deployment is controlled by the installationType field on KonfluxSpec.
type ApplicationAPIConfig struct{}

// RBACConfig defines the configuration for the RBAC component.
// RBAC is deployed in both standard and spoke installation types.
type RBACConfig struct{}

// CLIConfig defines the configuration for the CLI component.
// Deployment is controlled by the installationType field on KonfluxSpec.
type CLIConfig struct{}

// ComponentStatus represents the status of a Konflux component.
type ComponentStatus struct {
	// Name of the component
	Name string `json:"name"`
	// Ready indicates if the component is ready
	Ready bool `json:"ready"`
	// Message provides additional information about the component status
	// +optional
	Message string `json:"message,omitempty"`
}

// KonfluxStatus defines the observed state of Konflux.
type KonfluxStatus struct {
	// Conditions represent the latest available observations of the Konflux state
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// Components shows the status of individual Konflux components
	// +optional
	Components []ComponentStatus `json:"components,omitempty"`

	// UIURL is the URL to access the Konflux UI.
	// This is populated from the KonfluxUI status when ingress is enabled.
	// +optional
	UIURL string `json:"uiURL,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Ready",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status",description="Ready status"
// +kubebuilder:printcolumn:name="UI-URL",type="string",JSONPath=".status.uiURL",description="URL to access the Konflux UI"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'konflux'",message="Konflux CR must be named 'konflux'. Only one instance is allowed per cluster."

// Konflux is the Schema for the konfluxes API.
type Konflux struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec defines the desired state of Konflux.
	// Defaults to an empty object so that installationType is always set.
	// +kubebuilder:default={}
	Spec   KonfluxSpec   `json:"spec,omitempty"`
	Status KonfluxStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KonfluxList contains a list of Konflux.
type KonfluxList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Konflux `json:"items"`
}

// GetConditions returns the conditions from the Konflux status.
func (k *Konflux) GetConditions() []metav1.Condition {
	return k.Status.Conditions
}

// SetConditions sets the conditions on the Konflux status.
func (k *Konflux) SetConditions(conditions []metav1.Condition) {
	k.Status.Conditions = conditions
}

// IsReady reports whether the Konflux Ready condition is True.
func (k *Konflux) IsReady() bool {
	cond := apimeta.FindStatusCondition(k.Status.Conditions, "Ready")
	return cond != nil && cond.Status == metav1.ConditionTrue
}

// ReadyConditionMessage returns a diagnostic string for the Ready condition.
func (k *Konflux) ReadyConditionMessage() string {
	cond := apimeta.FindStatusCondition(k.Status.Conditions, "Ready")
	if cond == nil {
		return "konflux Ready condition not found in status"
	}
	return fmt.Sprintf("konflux Ready=%s reason=%s message=%s", cond.Status, cond.Reason, cond.Message)
}

// IsImageControllerEnabled returns true if image-controller is enabled.
// Defaults to false if not specified.
func (k *KonfluxSpec) IsImageControllerEnabled() bool {
	if k.ImageController == nil || k.ImageController.Enabled == nil {
		return false
	}
	return *k.ImageController.Enabled
}

// IsInternalRegistryEnabled returns true if internal registry is enabled.
// Defaults to false if not specified.
func (k *KonfluxSpec) IsInternalRegistryEnabled() bool {
	if k.InternalRegistry == nil || k.InternalRegistry.Enabled == nil {
		return false
	}
	return *k.InternalRegistry.Enabled
}

// GetInstallationType returns the effective installation type.
// Defaults to InstallationTypeStandard when not specified.
func (k *KonfluxSpec) GetInstallationType() InstallationType {
	if k.InstallationType == "" {
		return InstallationTypeStandard
	}
	return k.InstallationType
}

// IsStandard returns true when the installation type is standard.
func (k *KonfluxSpec) IsStandard() bool {
	return k.GetInstallationType() == InstallationTypeStandard
}

// IsDefaultTenantEnabled returns true if the default tenant should be deployed.
// Deployed only in standard installation type; defaults to true if not specified.
func (k *KonfluxSpec) IsDefaultTenantEnabled() bool {
	if !k.IsStandard() {
		return false
	}
	if k.DefaultTenant == nil || k.DefaultTenant.Enabled == nil {
		return true
	}
	return *k.DefaultTenant.Enabled
}

// IsTelemetryEnabled returns true if telemetry is enabled.
// Defaults to false if not specified. Independently toggleable regardless of installation type.
func (k *KonfluxSpec) IsTelemetryEnabled() bool {
	return k.Telemetry != nil && k.Telemetry.Enabled != nil && *k.Telemetry.Enabled
}

// IsMultiKueueTenantSyncEnabled returns true if MultiKueue tenant sync is enabled.
// Defaults to false if not specified. Independently toggleable regardless of installation type.
func (k *KonfluxSpec) IsMultiKueueTenantSyncEnabled() bool {
	return k.MultiKueueTenantSync != nil && k.MultiKueueTenantSync.Enabled != nil && *k.MultiKueueTenantSync.Enabled
}

// IsApplicationAPIEnabled returns true if application-api should be deployed.
// Deployed only in standard installation type.
func (k *KonfluxSpec) IsApplicationAPIEnabled() bool {
	return k.IsStandard()
}

// IsUIEnabled returns true if the UI component should be deployed.
// Deployed only in standard installation type.
func (k *KonfluxSpec) IsUIEnabled() bool {
	return k.IsStandard()
}

// IsIntegrationServiceEnabled returns true if integration-service should be deployed.
// Deployed only in standard installation type.
func (k *KonfluxSpec) IsIntegrationServiceEnabled() bool {
	return k.IsStandard()
}

// IsReleaseServiceEnabled returns true if release-service should be deployed.
// Deployed only in standard installation type.
func (k *KonfluxSpec) IsReleaseServiceEnabled() bool {
	return k.IsStandard()
}

// IsBuildServiceEnabled returns true if build-service should be deployed.
// Deployed only in standard installation type.
func (k *KonfluxSpec) IsBuildServiceEnabled() bool {
	return k.IsStandard()
}

// IsNamespaceListerEnabled returns true if namespace-lister should be deployed.
// Deployed only in standard installation type.
func (k *KonfluxSpec) IsNamespaceListerEnabled() bool {
	return k.IsStandard()
}

// IsInfoEnabled returns true if the info component should be deployed.
// Deployed in both standard and spoke installation types.
func (k *KonfluxSpec) IsInfoEnabled() bool {
	return true
}

// IsEnterpriseContractEnabled returns true if enterprise-contract should be deployed.
// Deployed only in standard installation type.
func (k *KonfluxSpec) IsEnterpriseContractEnabled() bool {
	return k.IsStandard()
}

// IsCertManagerEnabled returns true if the cert-manager component should be deployed.
// Spoke installations also need its PKI when the internal registry or image
// controller is enabled.
func (k *KonfluxSpec) IsCertManagerEnabled() bool {
	return k.IsStandard() || k.IsInternalRegistryEnabled() || k.IsImageControllerEnabled()
}

// IsRBACEnabled returns true if the RBAC component should be deployed.
// Deployed in both standard and spoke installation types.
func (k *KonfluxSpec) IsRBACEnabled() bool {
	return true
}

// IsCLIEnabled returns true if the CLI component should be deployed.
// Deployed only in standard installation type.
func (k *KonfluxSpec) IsCLIEnabled() bool {
	return k.IsStandard()
}

// IsComponentMetricsEnabled returns true if component metrics scraping resources should be deployed.
// Defaults to true when unset.
func (k *KonfluxSpec) IsComponentMetricsEnabled() bool {
	return k.ComponentMetrics.IsEnabled()
}
