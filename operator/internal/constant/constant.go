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

package constant

// Shared constants used across all controllers
const (
	// KonfluxOwnerLabel is the label used to identify resources owned by the Konflux operator.
	KonfluxOwnerLabel = "konflux.konflux-ci.dev/owner"
	// KonfluxComponentLabel is the label used to identify which component a resource belongs to.
	KonfluxComponentLabel = "konflux.konflux-ci.dev/component"
	// InstallationTypesLabel is a single Konflux Spec.installationType value
	// (e.g. "spoke") for which an embedded object should be applied. Absent or
	// empty means all installation types. Do not put comma-separated lists in
	// the value; Kubernetes labels allow only one value per key.
	InstallationTypesLabel = "konflux.konflux-ci.dev/installation-types"
	// KonfluxSingletonName is the required name of the cluster Konflux CR.
	KonfluxSingletonName = "konflux"
	// ConditionTypeReady is the condition type for overall readiness
	ConditionTypeReady = "Ready"
	// ConditionTypeCertManagerAvailable is the condition type for cert-manager availability
	ConditionTypeCertManagerAvailable = "CertManagerAvailable"
	// ConditionTypeClusterCABundleDistributed is the condition type for trust-manager
	// Bundle distribution status. Set on the KonfluxCertManager CR and forwarded
	// to the parent Konflux CR.
	ConditionTypeClusterCABundleDistributed = "ClusterCABundleDistributed"
	// ConditionTypeLocalQueueProvisioned is the condition type for optional
	// default-tenant LocalQueue provision. Set on KonfluxDefaultTenant.
	ConditionTypeLocalQueueProvisioned = "LocalQueueProvisioned"
	// CertManagerGroup is the API group for cert-manager resources
	CertManagerGroup = "cert-manager.io"
	// SegmentBridgeNamespace is the namespace that hosts the segment-bridge
	// CronJob and its config Secret, and where any Secret referenced by
	// spec.segmentKeySecretRef (on KonfluxSegmentBridge) is expected to live.
	SegmentBridgeNamespace = "segment-bridge"
	// MultiKueueTenantSyncNamespace hosts the tenant-sync CronJob and the spoke
	// kubeconfig Secrets referenced by KonfluxMultiKueueTenantSync (required;
	// Secrets are not copied from other namespaces).
	MultiKueueTenantSyncNamespace = "tenant-sync"
)
