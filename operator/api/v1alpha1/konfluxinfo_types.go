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
	"maps"
	"strconv"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// KonfluxInfoSpec defines the desired state of KonfluxInfo.
type KonfluxInfoSpec struct {
	// PublicInfo defines the configuration for the info.json ConfigMap.
	// If not specified, default development values will be used.
	// +optional
	PublicInfo *PublicInfo `json:"publicInfo,omitempty"`

	// Banner defines the configuration for the banner-content.yaml ConfigMap.
	// +optional
	Banner *Banner `json:"banner,omitempty"`

	// BannerOverride defines a runtime banner rendered before the configured banners.
	// If not specified, only the configured banners are rendered.
	// +optional
	BannerOverride *BannerItem `json:"bannerOverride,omitempty"`

	// ClusterConfig defines cluster-wide key-value configuration.
	// The key-value pairs will be stored in a ConfigMap named "cluster-config"
	// in the "konflux-info" namespace, readable by all authenticated users.
	// User-provided values take precedence over auto-detected values.
	// +optional
	ClusterConfig *ClusterConfig `json:"clusterConfig,omitempty"`
}

// Banner contains banner configuration
type Banner struct {
	// Items is the list of banners to display
	// +optional
	Items *[]BannerItem `json:"items,omitempty"`
}

// PublicInfo contains configurable parameters for info.json
type PublicInfo struct {
	// Environment is the environment type (development, production, staging)
	// +kubebuilder:validation:Enum=development;production;staging
	// +kubebuilder:default=development
	Environment string `json:"environment"`

	// Visibility is the visibility level (public, private)
	// +kubebuilder:validation:Enum=public;private
	// +kubebuilder:default=public
	Visibility string `json:"visibility"`

	// Integrations contains integration configuration
	// +optional
	Integrations *IntegrationsConfig `json:"integrations,omitempty"`

	// StatusPageUrl is the URL to the status page
	// +optional
	StatusPageUrl string `json:"statusPageUrl,omitempty"`

	// HelpPortalUrl is the URL to the help portal shown in the UI.
	// +optional
	HelpPortalUrl string `json:"helpPortalUrl,omitempty"`

	// RBAC contains RBAC role definitions
	// +optional
	RBAC []RBACRole `json:"rbac,omitempty"`
}

// IntegrationsConfig contains integration configuration
type IntegrationsConfig struct {
	// GitHub contains GitHub integration configuration
	// +optional
	GitHub *GitHubIntegration `json:"github,omitempty"`

	// SBOMServer contains SBOM server configuration
	// +optional
	SBOMServer *SBOMServerConfig `json:"sbom_server,omitempty"`

	// ImageController contains image controller configuration
	// +optional
	ImageController *InfoImageControllerConfig `json:"image_controller,omitempty"`
}

// GitHubIntegration contains GitHub integration configuration
type GitHubIntegration struct {
	// ApplicationURL is the GitHub App installation URL
	ApplicationURL string `json:"application_url"`
}

// SBOMServerConfig contains SBOM server configuration
type SBOMServerConfig struct {
	// URL is the SBOM content URL
	URL string `json:"url"`

	// SBOMSha is the SBOM SHA URL
	SBOMSha string `json:"sbom_sha"`
}

// InfoImageControllerConfig contains image controller configuration for info.json
type InfoImageControllerConfig struct {
	// Enabled indicates if image controller is enabled
	Enabled bool `json:"enabled"`

	// Notifications contains notification configurations
	// +optional
	Notifications []InfoNotificationConfig `json:"notifications,omitempty"`
}

// InfoNotificationConfig contains notification configuration for info.json
type InfoNotificationConfig struct {
	// Title is the notification title
	Title string `json:"title"`

	// Event is the event type (e.g., "repo_push", "build_complete")
	Event string `json:"event"`

	// Method is the notification method (e.g., "webhook", "email")
	Method string `json:"method"`

	// Config contains method-specific configuration (as JSON).
	// For webhook method, use: {"url": "https://webhook.example.com/endpoint"}
	// For email method, use: {"email": "notifications@example.com"}
	// Example webhook config:
	//   config:
	//     url: "https://webhook.example.com/build"
	// Example email config:
	//   config:
	//     email: "team@example.com"
	// +kubebuilder:pruning:PreserveUnknownFields
	Config apiextensionsv1.JSON `json:"config"`
}

// RBACRole contains RBAC role definition
type RBACRole struct {
	// Name is the ClusterRole name (e.g., "konflux-admin-user-actions")
	Name string `json:"name"`

	// Description is the role description
	Description string `json:"description"`

	// DisplayName is the human-readable name displayed in the UI.
	// If not specified, defaults to the Name field.
	// +optional
	DisplayName string `json:"displayName,omitempty"`
}

// The rules below match the banner validation in konflux-ui, which skips
// banners that fail it. konflux-ui only requires the times when the first set
// field of year, month, dayOfWeek and dayOfMonth is non-zero, so a Sunday
// (dayOfWeek 0) banner does not need them. An empty time is omitted from the
// banner ConfigMap, so it counts as unset.

// BannerItem contains individual banner configuration
// +kubebuilder:validation:XValidation:rule="!(has(self.year) || has(self.month) || (has(self.dayOfWeek) ? self.dayOfWeek != 0 : has(self.dayOfMonth))) || (has(self.startTime) && size(self.startTime) > 0 && has(self.endTime) && size(self.endTime) > 0)",message="startTime and endTime are required when year, month, dayOfWeek or dayOfMonth is set"
// +kubebuilder:validation:XValidation:rule="!(has(self.year) || has(self.month)) || has(self.dayOfMonth)",message="dayOfMonth is required when year or month is set"
type BannerItem struct {
	// Summary is the banner text (5-500 chars, supports Markdown)
	// +kubebuilder:validation:MinLength=5
	// +kubebuilder:validation:MaxLength=500
	Summary string `json:"summary"`

	// Type is the banner type (info, warning, danger)
	// +kubebuilder:validation:Enum=info;warning;danger
	Type string `json:"type"`

	// StartTime is the start time in HH:mm format (required if date fields are set)
	// +kubebuilder:validation:Pattern=`^(([01][0-9]|2[0-3]):[0-5][0-9])?$`
	// +optional
	StartTime string `json:"startTime,omitempty"`

	// EndTime is the end time in HH:mm format (required if date fields are set)
	// +kubebuilder:validation:Pattern=`^(([01][0-9]|2[0-3]):[0-5][0-9])?$`
	// +optional
	EndTime string `json:"endTime,omitempty"`

	// TimeZone is the IANA timezone (optional, defaults to UTC)
	// +optional
	TimeZone string `json:"timeZone,omitempty"`

	// Year is the year for one-time banners
	// +kubebuilder:validation:Minimum=1970
	// +kubebuilder:validation:Maximum=9999
	// +optional
	Year *int `json:"year,omitempty"`

	// Month is the month (1-12)
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=12
	// +optional
	Month *int `json:"month,omitempty"`

	// DayOfWeek is the day of week (0-6, 0=Sunday)
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=6
	// +optional
	DayOfWeek *int `json:"dayOfWeek,omitempty"`

	// DayOfMonth is the day of month (1-31)
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=31
	// +optional
	DayOfMonth *int `json:"dayOfMonth,omitempty"`
}

// ClusterConfig contains cluster-wide key-value configuration.
type ClusterConfig struct {
	// Data contains structured cluster-wide configuration values.
	// These values will be stored in the "cluster-config" ConfigMap in the "konflux-info" namespace.
	// The ConfigMap keys are stable and part of the public API consumed by PipelineRuns.
	// WARNING: Changing field names or JSON tags is a BREAKING CHANGE that will affect
	// all PipelineRuns reading from the ConfigMap. Field names must remain stable.
	// +optional
	Data *ClusterConfigData `json:"data,omitempty"`
}

// ClusterConfigData contains the structured fields for cluster configuration.
// The field names (and their JSON tags) directly map to ConfigMap keys that are
// read by PipelineRuns. These keys are part of the stable API and must not change
// without a major version release.
type ClusterConfigData struct {
	// DefaultOIDCIssuer is the default OIDC issuer URL.
	// +optional
	DefaultOIDCIssuer string `json:"defaultOIDCIssuer,omitempty"`

	// EnableKeylessSigning determines if pipelines should perform/validate keyless signing.
	// When nil, the key is omitted from the ConfigMap (unset).
	// +optional
	EnableKeylessSigning *bool `json:"enableKeylessSigning,omitempty"`

	// FulcioInternalUrl is the internal Fulcio URL.
	// +optional
	FulcioInternalUrl string `json:"fulcioInternalUrl,omitempty"`

	// FulcioExternalUrl is the external Fulcio URL.
	// +optional
	FulcioExternalUrl string `json:"fulcioExternalUrl,omitempty"`

	// RekorInternalUrl is the internal Rekor URL.
	// +optional
	RekorInternalUrl string `json:"rekorInternalUrl,omitempty"`

	// RekorExternalUrl is the external Rekor URL.
	// +optional
	RekorExternalUrl string `json:"rekorExternalUrl,omitempty"`

	// TufInternalUrl is the internal TUF URL.
	// +optional
	TufInternalUrl string `json:"tufInternalUrl,omitempty"`

	// TufExternalUrl is the external TUF URL.
	// +optional
	TufExternalUrl string `json:"tufExternalUrl,omitempty"`

	// TrustifyServerInternalUrl is the internal URL for the Trustify server.
	// +optional
	TrustifyServerInternalUrl string `json:"trustifyServerInternalUrl,omitempty"`

	// TrustifyServerExternalUrl is the external URL for the Trustify server.
	// +optional
	TrustifyServerExternalUrl string `json:"trustifyServerExternalUrl,omitempty"`

	// BuildIdentityRegexp is a regex pattern used for matching the identity
	// that signed artifacts as part of the build pipeline.
	// +optional
	BuildIdentityRegexp string `json:"buildIdentityRegexp,omitempty"`

	// TrustifyOIDCIssuerUrl is the URL of the OIDC issuer
	// used by Trustification clients.
	// +optional
	TrustifyOIDCIssuerUrl string `json:"trustifyOIDCIssuerUrl,omitempty"`

	// TektonChainsIdentity is the identity of Tekton Chains used when verifying
	// the signature of attestations produced by Tekton Chains.
	// +optional
	TektonChainsIdentity string `json:"tektonChainsIdentity,omitempty"`

	// AllowCacheProxy enables the HTTP caching proxy for builds.
	// When true, the "allow-cache-proxy" key is set to "true" in the cluster-config ConfigMap.
	// When false, the key is set to "false". When nil (omitted), the key is absent.
	// +optional
	AllowCacheProxy *bool `json:"allowCacheProxy,omitempty"`

	// HTTPProxy is the HTTP proxy URL for builds (e.g., "squid.caching.svc.cluster.local:3128").
	// Written as "http-proxy" in the cluster-config ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@')",message="URL must not contain credentials (userinfo). Use a Secret for proxy authentication."
	HTTPProxy string `json:"httpProxy,omitempty"`

	// NoProxy is a comma-separated list of hosts that should bypass the proxy.
	// Written as "no-proxy" in the cluster-config ConfigMap.
	// An empty string is a valid value meaning no hosts are excluded from proxying.
	// When nil (omitted), the key is absent from the ConfigMap.
	// +optional
	NoProxy *string `json:"noProxy,omitempty"`

	// AllowPackageRegistryProxy enables the package registry proxy for builds.
	// When true, the "allow-package-registry-proxy" key is set to "true" in the cluster-config ConfigMap.
	// When false, the key is set to "false". When nil (omitted), the key is absent.
	// +optional
	AllowPackageRegistryProxy *bool `json:"allowPackageRegistryProxy,omitempty"`

	// PackageRegistryProxyNpmURL is the URL of the npm package registry proxy.
	// Written as "package-registry-proxy-npm-url" in the cluster-config ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@')",message="URL must not contain credentials (userinfo). Use a Secret for proxy authentication."
	PackageRegistryProxyNpmURL string `json:"packageRegistryProxyNpmUrl,omitempty"`

	// PackageRegistryProxyYarnURL is the URL of the yarn package registry proxy.
	// Written as "package-registry-proxy-yarn-url" in the cluster-config ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@')",message="URL must not contain credentials (userinfo). Use a Secret for proxy authentication."
	PackageRegistryProxyYarnURL string `json:"packageRegistryProxyYarnUrl,omitempty"`

	// PackageRegistryProxyGomodURL is the URL of the Go module proxy.
	// Written as "package-registry-proxy-gomod-url" in the cluster-config ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@')",message="URL must not contain credentials (userinfo). Use a Secret for proxy authentication."
	PackageRegistryProxyGomodURL string `json:"packageRegistryProxyGomodUrl,omitempty"`

	// PackageRegistryProxyPipURL is the URL of the pip (Python) package registry proxy.
	// Written as "package-registry-proxy-pip-url" in the cluster-config ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@')",message="URL must not contain credentials (userinfo). Use a Secret for proxy authentication."
	PackageRegistryProxyPipURL string `json:"packageRegistryProxyPipUrl,omitempty"`

	// PackageRegistryProxyPnpmURL is the URL of the pnpm package registry proxy.
	// Written as "package-registry-proxy-pnpm-url" in the cluster-config ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@')",message="URL must not contain credentials (userinfo). Use a Secret for proxy authentication."
	PackageRegistryProxyPnpmURL string `json:"packageRegistryProxyPnpmUrl,omitempty"`

	// PackageRegistryProxyBundlerURL is the URL of the RubyGems (Bundler) package registry proxy.
	// Written as "package-registry-proxy-bundler-url" in the cluster-config ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@')",message="URL must not contain credentials (userinfo). Use a Secret for proxy authentication."
	PackageRegistryProxyBundlerURL string `json:"packageRegistryProxyBundlerUrl,omitempty"`

	// PackageRegistryProxyCargoURL is the URL of the Cargo (Rust crates) package registry proxy.
	// Written as "package-registry-proxy-cargo-url" in the cluster-config ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@')",message="URL must not contain credentials (userinfo). Use a Secret for proxy authentication."
	PackageRegistryProxyCargoURL string `json:"packageRegistryProxyCargoUrl,omitempty"`

	// EnableCBOMGenerationTask enables the task which generates a CBOM in build pipelines.
	// When true, the "enable-cbom-generation-task" key is set to "true" in the cluster-config ConfigMap.
	// When false, the key is set to "false". When nil (omitted), the key is absent.
	// +optional
	EnableCBOMGenerationTask *bool `json:"enableCBOMGenerationTask,omitempty"`

	// AdditionalCBOMGenerationRulesImage is the image used by the CBOM generation task
	// for loading additional rules.
	// Written as "additional-cbom-generation-rules-image" in the cluster-config ConfigMap.
	// +optional
	AdditionalCBOMGenerationRulesImage string `json:"additionalCBOMGenerationRulesImage,omitempty"`

	// KFPGitURL is the Git repository URL for Known False Positives.
	// Written as "kfp-git-url" in the cluster-config ConfigMap.
	// When empty or omitted, the key is absent from the ConfigMap.
	// Do not embed credentials in this URL — the ConfigMap is readable by all authenticated users.
	// Query parameters and fragments are not allowed because they can contain credentials.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!self.contains('@') && !self.contains('?') && !self.contains('#')",message="URL must not contain credentials (userinfo), query parameters, or fragments."
	KFPGitURL string `json:"kfpGitUrl,omitempty"`
}

// ConfigMap key constants for cluster-config fields.
// These are the kebab-case keys written to the ConfigMap, mapped from camelCase CRD fields.
const (
	ClusterConfigKeyAllowCacheProxy                    = "allow-cache-proxy"
	ClusterConfigKeyHTTPProxy                          = "http-proxy"
	ClusterConfigKeyNoProxy                            = "no-proxy"
	ClusterConfigKeyAllowPackageRegistryProxy          = "allow-package-registry-proxy"
	ClusterConfigKeyPackageRegistryProxyNpmURL         = "package-registry-proxy-npm-url"
	ClusterConfigKeyPackageRegistryProxyYarnURL        = "package-registry-proxy-yarn-url"
	ClusterConfigKeyPackageRegistryProxyGomodURL       = "package-registry-proxy-gomod-url"
	ClusterConfigKeyPackageRegistryProxyPipURL         = "package-registry-proxy-pip-url"
	ClusterConfigKeyPackageRegistryProxyPnpmURL        = "package-registry-proxy-pnpm-url"
	ClusterConfigKeyPackageRegistryProxyBundlerURL     = "package-registry-proxy-bundler-url"
	ClusterConfigKeyPackageRegistryProxyCargoURL       = "package-registry-proxy-cargo-url"
	ClusterConfigKeyEnableCBOMGenerationTask           = "enable-cbom-generation-task"
	ClusterConfigKeyAdditionalCBOMGenerationRulesImage = "additional-cbom-generation-rules-image"
	ClusterConfigKeyKFPGitURL                          = "kfp-git-url"
)

// All is an iterator that yields all non-empty key-value pairs from ClusterConfigData.
// This enables using maps.Collect to convert the struct to a map[string]string.
// The keys match the ConfigMap keys used in the cluster-config ConfigMap.
// Note: CRD fields use camelCase but some ConfigMap keys use kebab-case for backward
// compatibility with consumers (PipelineRuns).
//
//nolint:gocyclo // Linear field-by-field iteration; complexity is proportional to field count, not logic depth.
func (d ClusterConfigData) All(yield func(key, value string) bool) {
	if d.DefaultOIDCIssuer != "" {
		if !yield("defaultOIDCIssuer", d.DefaultOIDCIssuer) {
			return
		}
	}
	if d.EnableKeylessSigning != nil {
		if !yield("enableKeylessSigning", strconv.FormatBool(*d.EnableKeylessSigning)) {
			return
		}
	}
	if d.FulcioInternalUrl != "" {
		if !yield("fulcioInternalUrl", d.FulcioInternalUrl) {
			return
		}
	}
	if d.FulcioExternalUrl != "" {
		if !yield("fulcioExternalUrl", d.FulcioExternalUrl) {
			return
		}
	}
	if d.RekorInternalUrl != "" {
		if !yield("rekorInternalUrl", d.RekorInternalUrl) {
			return
		}
	}
	if d.RekorExternalUrl != "" {
		if !yield("rekorExternalUrl", d.RekorExternalUrl) {
			return
		}
	}
	if d.TufInternalUrl != "" {
		if !yield("tufInternalUrl", d.TufInternalUrl) {
			return
		}
	}
	if d.TufExternalUrl != "" {
		if !yield("tufExternalUrl", d.TufExternalUrl) {
			return
		}
	}
	if d.TrustifyServerInternalUrl != "" {
		if !yield("trustifyServerInternalUrl", d.TrustifyServerInternalUrl) {
			return
		}
	}
	if d.TrustifyServerExternalUrl != "" {
		if !yield("trustifyServerExternalUrl", d.TrustifyServerExternalUrl) {
			return
		}
	}
	if d.BuildIdentityRegexp != "" {
		if !yield("buildIdentityRegexp", d.BuildIdentityRegexp) {
			return
		}
	}
	if d.TrustifyOIDCIssuerUrl != "" {
		if !yield("trustifyOIDCIssuerUrl", d.TrustifyOIDCIssuerUrl) {
			return
		}
	}
	if d.TektonChainsIdentity != "" {
		if !yield("tektonChainsIdentity", d.TektonChainsIdentity) {
			return
		}
	}
	if d.AllowCacheProxy != nil {
		if !yield(ClusterConfigKeyAllowCacheProxy, strconv.FormatBool(*d.AllowCacheProxy)) {
			return
		}
	}
	if d.HTTPProxy != "" {
		if !yield(ClusterConfigKeyHTTPProxy, d.HTTPProxy) {
			return
		}
	}
	if d.NoProxy != nil {
		if !yield(ClusterConfigKeyNoProxy, *d.NoProxy) {
			return
		}
	}
	if d.AllowPackageRegistryProxy != nil {
		if !yield(ClusterConfigKeyAllowPackageRegistryProxy, strconv.FormatBool(*d.AllowPackageRegistryProxy)) {
			return
		}
	}
	if d.PackageRegistryProxyNpmURL != "" {
		if !yield(ClusterConfigKeyPackageRegistryProxyNpmURL, d.PackageRegistryProxyNpmURL) {
			return
		}
	}
	if d.PackageRegistryProxyYarnURL != "" {
		if !yield(ClusterConfigKeyPackageRegistryProxyYarnURL, d.PackageRegistryProxyYarnURL) {
			return
		}
	}
	if d.PackageRegistryProxyGomodURL != "" {
		if !yield(ClusterConfigKeyPackageRegistryProxyGomodURL, d.PackageRegistryProxyGomodURL) {
			return
		}
	}
	if d.PackageRegistryProxyPipURL != "" {
		if !yield(ClusterConfigKeyPackageRegistryProxyPipURL, d.PackageRegistryProxyPipURL) {
			return
		}
	}
	if d.PackageRegistryProxyPnpmURL != "" {
		if !yield(ClusterConfigKeyPackageRegistryProxyPnpmURL, d.PackageRegistryProxyPnpmURL) {
			return
		}
	}
	if d.PackageRegistryProxyBundlerURL != "" {
		if !yield(ClusterConfigKeyPackageRegistryProxyBundlerURL, d.PackageRegistryProxyBundlerURL) {
			return
		}
	}
	if d.PackageRegistryProxyCargoURL != "" {
		if !yield(ClusterConfigKeyPackageRegistryProxyCargoURL, d.PackageRegistryProxyCargoURL) {
			return
		}
	}
	if d.EnableCBOMGenerationTask != nil {
		if !yield(ClusterConfigKeyEnableCBOMGenerationTask, strconv.FormatBool(*d.EnableCBOMGenerationTask)) {
			return
		}
	}
	if d.AdditionalCBOMGenerationRulesImage != "" {
		if !yield(ClusterConfigKeyAdditionalCBOMGenerationRulesImage, d.AdditionalCBOMGenerationRulesImage) {
			return
		}
	}
	if d.KFPGitURL != "" {
		if !yield(ClusterConfigKeyKFPGitURL, d.KFPGitURL) {
			return
		}
	}
}

// MergeOver merges this ClusterConfigData over the base, returning a map.
// Values from this struct override values from base when both are non-empty.
// This is useful for merging discovered values (base) with user-provided values (this).
// The returned map can be directly used as ConfigMap.Data.
func (d ClusterConfigData) MergeOver(base ClusterConfigData) map[string]string {
	baseMap := maps.Collect(base.All)
	overrideMap := maps.Collect(d.All)

	result := make(map[string]string)
	maps.Copy(result, baseMap)
	maps.Copy(result, overrideMap)
	return result
}

// KonfluxInfoStatus defines the observed state of KonfluxInfo.
type KonfluxInfoStatus struct {
	// Conditions represent the latest available observations of the KonfluxInfo state
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'konflux-info'",message="KonfluxInfo CR must be named 'konflux-info'. Only one instance is allowed per cluster."

// KonfluxInfo is the Schema for the konfluxinfoes API.
type KonfluxInfo struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +kubebuilder:default:={}
	Spec   KonfluxInfoSpec   `json:"spec"`
	Status KonfluxInfoStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KonfluxInfoList contains a list of KonfluxInfo.
type KonfluxInfoList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KonfluxInfo `json:"items"`
}

// GetConditions returns the conditions from the KonfluxInfo status.
func (k *KonfluxInfo) GetConditions() []metav1.Condition {
	return k.Status.Conditions
}

// SetConditions sets the conditions on the KonfluxInfo status.
func (k *KonfluxInfo) SetConditions(conditions []metav1.Condition) {
	k.Status.Conditions = conditions
}

// -----------------------------------------------------------------------------
// Spec Accessor Methods
// These methods provide safe access to optional fields with sensible defaults,
// reducing nil checks throughout the codebase.
// -----------------------------------------------------------------------------

// GetClusterConfigData returns the ClusterConfigData with safe defaults if nil.
func (s *KonfluxInfoSpec) GetClusterConfigData() ClusterConfigData {
	if s.ClusterConfig == nil || s.ClusterConfig.Data == nil {
		return ClusterConfigData{}
	}
	return *s.ClusterConfig.Data
}
