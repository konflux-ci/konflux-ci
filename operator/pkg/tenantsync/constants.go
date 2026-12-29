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

package tenantsync

// Annotation keys and defaults for MultiKueue tenant sync (#10709).
//
// Ownership markers vs authorization: these annotations record which hub
// created a spoke Namespace/LocalQueue/ServiceAccount/RoleBinding/registry Secret.
// Sync uses them to decide mutate/GC, but they are ordinary editable metadata —
// not proof against a hostile spoke principal. Anyone who can patch annotations
// on a spoke object can forge managed-by/source-hub (and a nonempty source UID)
// and, once the hub object is absent, bait orphan GC into deleting that
// object. Spoke RBAC must not grant tenants annotation edit on managed
// Namespaces/LocalQueues/ServiceAccounts/RoleBindings/Secrets; the sync
// ServiceAccount should be the writer (see Kind tenant-sync-sa).

const (
	clusterRoleKind = "ClusterRole"

	// AnnotationManagedBy marks spoke objects created by this sync.
	AnnotationManagedBy = "multikueue.konflux-ci.dev/managed-by"
	// AnnotationSourceHub identifies the hub that owns a managed spoke copy
	// (hub kube-system Namespace UID by default).
	AnnotationSourceHub = "multikueue.konflux-ci.dev/source-hub"
	// AnnotationSourceNamespaceUID is the hub Namespace UID for a managed spoke Namespace.
	AnnotationSourceNamespaceUID = "multikueue.konflux-ci.dev/source-namespace-uid"
	// AnnotationSourceLocalQueueUID is the hub LocalQueue UID for a managed spoke LocalQueue.
	AnnotationSourceLocalQueueUID = "multikueue.konflux-ci.dev/source-localqueue-uid"
	// AnnotationSourceServiceAccountUID is the hub ServiceAccount UID for a managed spoke copy.
	AnnotationSourceServiceAccountUID = "multikueue.konflux-ci.dev/source-serviceaccount-uid"
	// AnnotationSourceRoleBindingUID is the hub RoleBinding UID for a managed spoke copy.
	AnnotationSourceRoleBindingUID = "multikueue.konflux-ci.dev/source-rolebinding-uid"
	// AnnotationSourceSecretUID is the hub Secret UID for a managed spoke registry Secret.
	// #nosec G101 -- annotation key, not a credential
	AnnotationSourceSecretUID = "multikueue.konflux-ci.dev/source-secret-uid"

	// ManagedByValue is written to AnnotationManagedBy.
	ManagedByValue = "tenant-sync"

	// BuildPipelineServiceAccountPrefix matches per-component build pipeline accounts.
	BuildPipelineServiceAccountPrefix = "build-pipeline-"
	// IntegrationRunnerServiceAccountName is the integration PipelineRun account.
	IntegrationRunnerServiceAccountName = "konflux-integration-runner"
	// DefaultServiceAccountName is the namespace default account and is never synced.
	DefaultServiceAccountName = "default"
	// BuildRunnerClusterRoleName is the ClusterRole bound to build pipeline accounts.
	BuildRunnerClusterRoleName = "appstudio-pipelines-runner"
	// IntegrationRunnerClusterRoleName is the ClusterRole bound to the integration runner.
	IntegrationRunnerClusterRoleName = "konflux-integration-runner"
	// IntegrationRunnerJobsRoleName is the hub Role and RoleBinding that grant the
	// integration runner Job and pod-log access. Conformance creates both as
	// integration-runner-jobs; that name is the sync allowlist key.
	IntegrationRunnerJobsRoleName = "integration-runner-jobs"
	// IntegrationRunnerJobsClusterRoleName is the spoke ClusterRole with those
	// same rules. Bootstrap installs it. Tenant-sync binds it and does not copy
	// the hub Role, so the sync account does not need Job or pod-log verbs.
	IntegrationRunnerJobsClusterRoleName = "konflux-integration-runner-jobs"

	// ImageControllerInternalSecretLabel marks Image Controller registry
	// dockerconfig Secrets. Used as a safety check after ImageRepository
	// status references select Secret names (#10842).
	// #nosec G101 -- label key, not a credential
	ImageControllerInternalSecretLabel = "konflux-ci.dev/internal"
	// ImageControllerInternalSecretLabelLegacy is the pre-migration Image
	// Controller label for the same Secrets.
	ImageControllerInternalSecretLabelLegacy = "appstudio.redhat.com/internal"

	// ComponentsNamespacePullSecretName is linked onto build-pipeline SAs with
	// the push Secret; include it when any ImageRepository is present so SA
	// refs resolve on the spoke.
	ComponentsNamespacePullSecretName = "components-namespace-pull"

	// DefaultTenantSelector matches Konflux tenant namespaces (includes default-tenant).
	// Spoke Namespace create/replace copies only the label keys from this
	// selector (or a CR-configured TenantSelector) — not the full hub label set.
	DefaultTenantSelector = "konflux-ci.dev/type=tenant"

	// DefaultSpokeClusterQueue is the ClusterQueue name Kind spokes already install.
	DefaultSpokeClusterQueue = "cluster-pipeline-queue"

	// KubeSystemNamespace is used to derive the default hub identity.
	KubeSystemNamespace = "kube-system"

	// MultiKueueWorkloadRoleBindingName is the fixed RoleBinding name that grants
	// multikueue-sa-workload in a spoke tenant namespace (matches Kind bootstrap
	// in dependencies/multicluster-local/rbac/multikueue-sa.yaml).
	MultiKueueWorkloadRoleBindingName = "multikueue-sa-workload"
	// MultiKueueWorkloadClusterRoleName is the ClusterRole RoleBound for dispatch
	// and Git Secret sync via the MultiKueue worker kubeconfig (#10720).
	MultiKueueWorkloadClusterRoleName = "multikueue-sa-workload"
	// MultiKueueServiceAccountName is the MultiKueue worker ServiceAccount.
	MultiKueueServiceAccountName = "multikueue-sa"
	// MultiKueueServiceAccountNamespace hosts the MultiKueue worker ServiceAccount.
	MultiKueueServiceAccountNamespace = "kueue-system"
)
