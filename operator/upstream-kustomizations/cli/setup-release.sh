#!/bin/bash -e

# Script to set up release resources for a Konflux application.
# Creates a managed namespace with all required resources (EnterpriseContractPolicy,
# ImageRepositories, ReleasePlanAdmission) and a ReleasePlan in the tenant namespace.
# Note: this script needs to be compatible with Bash 3.x to support both macOS and Linux.

set -o pipefail
set -eu

WAIT_TIMEOUT=120  # seconds to wait for ImageRepositories to become ready
POLL_INTERVAL=5   # seconds between polls

# KEEP IN SYNC with create-tenant.sh apply_tenant_localqueue (same YAML / defaults).
# Create-only / leave-alone: never kubectl apply an existing LocalQueue (would prune
# administrator fields such as stopPolicy). Matches operator no-adopt for unmanaged queues.
apply_tenant_localqueue() {
    local ns="$1"
    local cq="${2:-cluster-pipeline-queue}"
    local name="${3:-pipelines-queue}"
    local existing_cq
    echo "📋 Creating LocalQueue '${name}' in '${ns}' (clusterQueue=${cq})..."
    if ! kubectl get clusterqueue "${cq}" >/dev/null 2>&1; then
        echo "Error: ClusterQueue '${cq}' not found; create it (or fix --cluster-queue) before enabling LocalQueue" >&2
        exit 1
    fi
    if kubectl get localqueue "${name}" -n "${ns}" >/dev/null 2>&1; then
        existing_cq="$(kubectl get localqueue "${name}" -n "${ns}" -o jsonpath='{.spec.clusterQueue}')"
        if [[ "${existing_cq}" == "${cq}" ]]; then
            echo "✅ LocalQueue '${name}' already exists in '${ns}' (clusterQueue=${cq}); leaving unchanged"
            return 0
        fi
        echo "Error: LocalQueue '${name}' in '${ns}' already exists with clusterQueue='${existing_cq}', not '${cq}'." >&2
        echo "  Refusing to modify an existing LocalQueue. Delete it or pick a different name, then re-run with -q." >&2
        exit 1
    fi
    kubectl create -f - <<EOF
apiVersion: kueue.x-k8s.io/v1beta2
kind: LocalQueue
metadata:
  name: ${name}
  namespace: ${ns}
spec:
  clusterQueue: ${cq}
EOF
}

usage() {
    cat <<EOF
Usage: $(basename "$0") [OPTIONS]

Set up release resources for a Konflux application. Creates a managed namespace
with ImageRepositories, EnterpriseContractPolicy, and ReleasePlanAdmission,
and a ReleasePlan in the tenant namespace.

Options:
  -t, --tenant-namespace    Source tenant namespace (default: default-tenant)
  -m, --managed-namespace   Managed namespace for releases (default: default-managed-tenant)
  -a, --application         Application name (default: sample-component)
  -p, --product-name        Product name to add to the ReleaseNotes (default: --application)
  -v, --product-version     Product version to add to the ReleaseNotes (default: 0.1)
  -c, --component           Component name (repeatable for multiple components;
                            if omitted, auto-detects all components from the application)
  -e, --conforma-policy     EnterpriseContractPolicy name to copy from
                            enterprise-contract-service namespace (default: default)
  -r, --release-name        Name for the ReleasePlan and ReleasePlanAdmission
                            resources (default: local-release)
  -A, --release-author      Human identity to set as the ReleasePlan's
                            release.appstudio.openshift.io/author label. The
                            release-service author webhook rejects ReleasePlans
                            authored by a service account, so this must be a
                            human identity, not a serviceaccount. Must also be
                            a valid Kubernetes label value: use '.' instead of
                            '@' if you want an email-like identity
                            (default: konflux-ci.noreply)
  -R, --catalog-revision    Release service catalog git revision (default: production)
  -I, --image-name-prefix   Prefix for Quay image repository names. Must be unique
                            across concurrent CI runs to avoid credential collisions.
                            (default: auto-generated from managed namespace + random suffix)
  -q, --enable-local-queue  Create a Kueue LocalQueue (pipelines-queue) in the
                            managed namespace if absent; leave same-CQ queues
                            unchanged; conflict if CQ differs (no modify/adopt).
                            Also via ENABLE_KUEUE_LOCAL_QUEUE=1.
  --cluster-queue <name>    ClusterQueue for that LocalQueue (default:
                            cluster-pipeline-queue). Only used with -q.
  -h, --help                Show this help message

Examples:
  # Use all defaults with auto-detected components
  $(basename "$0")

  # Set up release for a specific application (auto-detects its components)
  $(basename "$0") -a my-app

  # Specify a custom managed namespace
  $(basename "$0") -m my-managed-ns

  # Explicitly specify components
  $(basename "$0") -c component-a -c component-b

  # Full customization
  $(basename "$0") -t my-tenant -m my-managed -a my-app -c comp1 -c comp2
EOF
}

# Wait for an ImageRepository to reach "ready" state
wait_for_imagerepository() {
    local name="$1"
    local elapsed=0
    while [[ $elapsed -lt $WAIT_TIMEOUT ]]; do
        local state
        state=$(kubectl get imagerepository "${name}" -n "${MANAGED_NS}" \
            -o jsonpath='{.status.state}' 2>/dev/null || true)
        if [[ "${state}" == "ready" ]]; then
            return 0
        fi
        sleep "${POLL_INTERVAL}"
        elapsed=$((elapsed + POLL_INTERVAL))
    done
    echo "Error: ImageRepository '${name}' did not become ready within ${WAIT_TIMEOUT}s"
    echo "  Current state: $(kubectl get imagerepository "${name}" -n "${MANAGED_NS}" -o jsonpath='{.status.state}' 2>/dev/null || echo 'unknown')"
    echo "  Message: $(kubectl get imagerepository "${name}" -n "${MANAGED_NS}" -o jsonpath='{.status.message}' 2>/dev/null || echo 'none')"
    return 1
}

# Parse arguments
TENANT_NS="default-tenant"
MANAGED_NS="default-managed-tenant"
APPLICATION="sample-component"
PRODUCT_VERSION="0.1"
CONFORMA_POLICY="default"
RELEASE_NAME="local-release"
# release-service's author webhook rejects ReleasePlans authored by a service
# account, and only derives an author when the label is absent -- so this
# must be set explicitly, at create time, to a non-serviceaccount identity.
# Must be a valid Kubernetes label value (no '@'; use '.' for email-like values).
RELEASE_AUTHOR="konflux-ci.noreply"
# renovate: datasource=git-refs depName=https://github.com/konflux-ci/release-service-catalog currentValue=development
CATALOG_REVISION="cf3b0fc897c1bf48d19a8ab999c9223971cce6a2"
IMAGE_NAME_PREFIX=""
COMPONENTS=()
ENABLE_LOCAL_QUEUE=false
if [[ "${ENABLE_KUEUE_LOCAL_QUEUE:-}" == "1" || "${ENABLE_KUEUE_LOCAL_QUEUE:-}" == "true" ]]; then
    ENABLE_LOCAL_QUEUE=true
fi
CLUSTER_QUEUE="cluster-pipeline-queue"

while [[ $# -gt 0 ]]; do
    case $1 in
        -t|--tenant-namespace)
            TENANT_NS="$2"
            shift 2
            ;;
        -m|--managed-namespace)
            MANAGED_NS="$2"
            shift 2
            ;;
        -a|--application)
            APPLICATION="$2"
            shift 2
            ;;
        -p|--product-name)
            PRODUCT_NAME="$2"
            shift 2
            ;;
        -q|--enable-local-queue)
            ENABLE_LOCAL_QUEUE=true
            shift
            ;;
        --cluster-queue)
            # Reject missing / option-looking operands (e.g. `--cluster-queue -q`).
            if [[ $# -lt 2 || -z "${2-}" || "${2-}" == -* ]]; then
                echo "Error: --cluster-queue requires a value (got '${2:-<missing>}')" >&2
                usage >&2
                exit 1
            fi
            CLUSTER_QUEUE="$2"
            shift 2
            ;;
        -v|--product-version)
            PRODUCT_VERSION="$2"
            shift 2
            ;;
        -c|--component)
            COMPONENTS+=("$2")
            shift 2
            ;;
        -e|--conforma-policy)
            CONFORMA_POLICY="$2"
            shift 2
            ;;
        -r|--release-name)
            RELEASE_NAME="$2"
            shift 2
            ;;
        -A|--release-author)
            RELEASE_AUTHOR="$2"
            shift 2
            ;;
        -R|--catalog-revision)
            CATALOG_REVISION="$2"
            shift 2
            ;;
        -I|--image-name-prefix)
            IMAGE_NAME_PREFIX="$2"
            shift 2
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "Unknown option: $1" >&2
            usage >&2
            exit 1
            ;;
    esac
done

# Validate RELEASE_AUTHOR before creating anything: a value kubectl apply rejects at
# step 13 (e.g. containing '@') would otherwise fail after step 12 has already
# created the ReleasePlanAdmission, under set -eu, reproducing the exact
# dangling-ReleasePlanAdmission state this flag exists to avoid.
if [[ -z "${RELEASE_AUTHOR}" ]] || ! [[ "${RELEASE_AUTHOR}" =~ ^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$ ]]; then
    echo "Error: --release-author value '${RELEASE_AUTHOR}' is not a valid Kubernetes label value." >&2
    echo "  Must be non-empty, <=63 chars, start/end alphanumeric, and contain only" >&2
    echo "  alphanumerics, '-', '_', '.' ('@' is not allowed in label values)." >&2
    exit 1
fi

# Parse PRODUCT_NAME default value based on APPLICATION value (after args parsing)
PRODUCT_NAME=${PRODUCT_NAME:-$APPLICATION}

# Generate a unique image name prefix to avoid credential collisions between
# concurrent CI runs that share the same Quay organization.
if [[ -z "${IMAGE_NAME_PREFIX}" ]]; then
    RANDOM_SUFFIX=$(od -An -tx1 -N3 /dev/urandom | tr -d ' ')
    IMAGE_NAME_PREFIX="${MANAGED_NS}-${RANDOM_SUFFIX}"
fi

# OpenShift registers config.openshift.io API resources. Without -o name, kubectl still exits 0
# when the group is absent (header-only table); -o name yields no lines on vanilla k8s / Kind.
IS_OPENSHIFT=false
if [[ -n "$(kubectl api-resources --api-group=config.openshift.io -o name 2>/dev/null)" ]]; then
    IS_OPENSHIFT=true
fi
# Auto-detect components if none specified
if [[ ${#COMPONENTS[@]} -eq 0 ]]; then
    echo "🔍 No components specified, auto-detecting from application '${APPLICATION}' in namespace '${TENANT_NS}'..."
    while IFS= read -r line; do
        COMPONENTS+=("$line")
    done < <(kubectl get components -n "${TENANT_NS}" \
        -o jsonpath="{range .items[?(@.spec.application==\"${APPLICATION}\")]}{.metadata.name}{\"\n\"}{end}" \
        2>/dev/null | grep -v '^$')

    if [[ ${#COMPONENTS[@]} -eq 0 ]]; then
        echo "Error: No components found for application '${APPLICATION}' in namespace '${TENANT_NS}'."
        echo "Make sure the application and its components exist, or specify components explicitly with -c."
        exit 1
    fi
    echo "   Found ${#COMPONENTS[@]} component(s): ${COMPONENTS[*]}"
fi

echo ""
echo "🏗️  Setting up release resources"
echo "   Tenant namespace:  ${TENANT_NS}"
echo "   Managed namespace: ${MANAGED_NS}"
echo "   Application:       ${APPLICATION}"
echo "   Product Name:      ${PRODUCT_NAME}"
echo "   Product Version:   ${PRODUCT_VERSION}"
echo "   EC policy:         ${CONFORMA_POLICY}"
echo "   Release name:      ${RELEASE_NAME}"
echo "   Catalog revision:  ${CATALOG_REVISION}"
echo "   Image name prefix: ${IMAGE_NAME_PREFIX}"
echo "   Components:        ${COMPONENTS[*]}"
echo ""

# Step 1: Create managed namespace
echo "📦 Creating managed namespace '${MANAGED_NS}'..."
kubectl apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: ${MANAGED_NS}
  labels:
    konflux-ci.dev/type: tenant
EOF

if [[ "${ENABLE_LOCAL_QUEUE}" == "true" ]]; then
    apply_tenant_localqueue "${MANAGED_NS}" "${CLUSTER_QUEUE}"
fi

# Step 2: On OpenShift, create a ConfigMap to inject the cluster-wide trusted CA bundle
if [[ "${IS_OPENSHIFT}" == "true" ]]; then
    echo "🔒 OpenShift detected — creating trusted-ca ConfigMap in '${MANAGED_NS}'..."
    # Use server-side apply with --force-conflicts because this ConfigMap is also
    # managed by a Kyverno policy in some environments. Plain apply would fail with
    # resource version conflicts when both managers update the resource concurrently.
    kubectl apply --server-side --force-conflicts -f - <<EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: trusted-ca
  namespace: ${MANAGED_NS}
  labels:
    config.openshift.io/inject-trusted-cabundle: "true"
data: {}
EOF
fi

# Step 3: Copy EnterpriseContractPolicy from enterprise-contract-service namespace
echo "📜 Copying EnterpriseContractPolicy '${CONFORMA_POLICY}' from enterprise-contract-service namespace..."
CONFORMA_POLICY_SPEC=$(kubectl get enterprisecontractpolicy "${CONFORMA_POLICY}" -n enterprise-contract-service \
    -o jsonpath='{.spec}')
kubectl apply -f - <<EOF
apiVersion: appstudio.redhat.com/v1alpha1
kind: EnterpriseContractPolicy
metadata:
  name: ${CONFORMA_POLICY}
  namespace: ${MANAGED_NS}
spec: ${CONFORMA_POLICY_SPEC}
EOF

# Step 4: Create RoleBinding for authenticated users
echo "🔗 Creating RoleBinding for authenticated users..."
kubectl apply -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: authenticated-konflux-viewer
  namespace: ${MANAGED_NS}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: konflux-viewer-user-actions
subjects:
  - kind: Group
    name: system:authenticated
    apiGroup: rbac.authorization.k8s.io
EOF

# Step 5: Create ImageRepository for trusted-artifacts
echo "🖼️  Creating ImageRepository for trusted-artifacts..."
kubectl apply -f - <<EOF
apiVersion: appstudio.redhat.com/v1alpha1
kind: ImageRepository
metadata:
  name: trusted-artifacts
  namespace: ${MANAGED_NS}
spec:
  image:
    name: ${IMAGE_NAME_PREFIX}/trusted-artifacts
    visibility: public
EOF

# Step 6: Create ImageRepository for each component
for COMPONENT in "${COMPONENTS[@]}"; do
    echo "🖼️  Creating ImageRepository for component '${COMPONENT}'..."
    kubectl apply -f - <<EOF
apiVersion: appstudio.redhat.com/v1alpha1
kind: ImageRepository
metadata:
  name: ${COMPONENT}
  namespace: ${MANAGED_NS}
spec:
  image:
    name: ${IMAGE_NAME_PREFIX}/${COMPONENT}
    visibility: public
EOF
done

# Step 7: Wait for all ImageRepositories to become ready
echo ""
echo "⏳ Waiting for ImageRepositories to become ready (timeout: ${WAIT_TIMEOUT}s)..."

ALL_REPOS=("trusted-artifacts" "${COMPONENTS[@]}")

for repo in "${ALL_REPOS[@]}"; do
    echo "   Waiting for '${repo}'..."
    wait_for_imagerepository "${repo}"
    echo "   ✅ '${repo}' is ready"
done

# Step 8: Fetch dynamic values from ImageRepository status
echo ""
echo "📡 Fetching image URLs and push secrets from ImageRepository status..."

TA_PUSH_SECRET=$(kubectl get imagerepository trusted-artifacts -n "${MANAGED_NS}" \
    -o jsonpath='{.status.credentials.push-secret}')
TA_IMAGE_URL=$(kubectl get imagerepository trusted-artifacts -n "${MANAGED_NS}" \
    -o jsonpath='{.status.image.url}')
echo "   trusted-artifacts:"
echo "     Image URL:   ${TA_IMAGE_URL}"

# Per-component ImageRepository push secret and image URL; index i matches COMPONENTS[i].
REPO_PUSH_SECRETS=()
REPO_IMAGE_URLS=()
for ((i = 0; i < ${#COMPONENTS[@]}; i++)); do
    COMPONENT="${COMPONENTS[i]}"
    REPO_PUSH_SECRETS[i]=$(kubectl get imagerepository "${COMPONENT}" -n "${MANAGED_NS}" \
        -o jsonpath='{.status.credentials.push-secret}')
    REPO_IMAGE_URLS[i]=$(kubectl get imagerepository "${COMPONENT}" -n "${MANAGED_NS}" \
        -o jsonpath='{.status.image.url}')
    echo "   ${COMPONENT}:"
    echo "     Image URL:   ${REPO_IMAGE_URLS[i]}"
done

# Step 9: Create release-pipeline ServiceAccount with push secrets
echo ""
echo "👤 Creating release-pipeline ServiceAccount..."

# Build the secrets list YAML
SECRETS_YAML="  - name: ${TA_PUSH_SECRET}"
for ((i = 0; i < ${#COMPONENTS[@]}; i++)); do
    SECRETS_YAML="${SECRETS_YAML}
  - name: ${REPO_PUSH_SECRETS[i]}"
done

kubectl apply -f - <<EOF
apiVersion: v1
kind: ServiceAccount
metadata:
  name: release-pipeline
  namespace: ${MANAGED_NS}
secrets:
${SECRETS_YAML}
EOF

# Step 10: Create RoleBinding for release-pipeline ServiceAccount
echo "🔗 Creating RoleBinding for release-pipeline ServiceAccount..."
kubectl apply -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: release-pipeline-resource-role-binding
  namespace: ${MANAGED_NS}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: release-pipeline-resource-role
subjects:
  - kind: ServiceAccount
    name: release-pipeline
    namespace: ${MANAGED_NS}
EOF

# Step 11: Copy SSO credentials from tpa-realm-clients secret in tsf namespace
SSO_SECRET_CREATED=false
SSO_ACCOUNT=release
SSO_TOKEN=$(kubectl get secret tpa-realm-clients -n tsf \
  --ignore-not-found -o jsonpath="{.data.$SSO_ACCOUNT}")
if [ -n "$SSO_TOKEN" ]; then
    echo "🔑 Creating SSO credentials secret from tpa-realm-clients..."
    kubectl apply -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: release-sso-secret
  namespace: ${MANAGED_NS}
type: Opaque
stringData:
  sso_account: ${SSO_ACCOUNT}
data:
  sso_token: ${SSO_TOKEN}
EOF
    SSO_SECRET_CREATED=true
fi
if [ "$SSO_SECRET_CREATED" == false ]; then
    echo "⚠️ Secret 'tpa-realm-client' in namespace 'tsf' not found, skipping SSO credentials creation"
fi

# Step 12: Create ReleasePlanAdmission
echo "📋 Creating ReleasePlanAdmission..."

# YAML single-quoted scalars escape an apostrophe by doubling it.
PRODUCT_NAME_YAML=${PRODUCT_NAME//\'/\'\'}
PRODUCT_VERSION_YAML=${PRODUCT_VERSION//\'/\'\'}

# Build the components mapping YAML
COMPONENTS_YAML=""
for ((i = 0; i < ${#COMPONENTS[@]}; i++)); do
    COMPONENT="${COMPONENTS[i]}"
    COMPONENTS_YAML="${COMPONENTS_YAML}
        - name: ${COMPONENT}
          repositories:
            - url: ${REPO_IMAGE_URLS[i]}"
done

kubectl apply -f - <<EOF
apiVersion: appstudio.redhat.com/v1alpha1
kind: ReleasePlanAdmission
metadata:
  name: ${RELEASE_NAME}
  namespace: ${MANAGED_NS}
  labels:
    release.appstudio.openshift.io/auto-release: 'true'
spec:
  applications:
    - ${APPLICATION}
  origin: ${TENANT_NS}
  policy: ${CONFORMA_POLICY}
  data:
    mapping:
      defaults:
        pushSourceContainer: false
        tags:
          - latest
          - '{{ git_sha }}'
      components:${COMPONENTS_YAML}
    releaseNotes:
      product_name: '${PRODUCT_NAME_YAML}'
      product_version: '${PRODUCT_VERSION_YAML}'
  pipeline:
    pipelineRef:
      resolver: git
      ociStorage: ${TA_IMAGE_URL}
      useEmptyDir: true
      params:
        - name: url
          value: "https://github.com/konflux-ci/release-service-catalog.git"
        - name: revision
          value: ${CATALOG_REVISION}
        - name: pathInRepo
          value: "pipelines/managed/push-to-external-registry/push-to-external-registry.yaml"
    serviceAccountName: release-pipeline
    taskRunSpecs:
      - pipelineTaskName: push-snapshot
        stepSpecs:
          - name: push-snapshot
            computeResources:
              requests:
                cpu: 10m
                memory: 256Mi
              limits:
                memory: 1Gi
EOF

# Step 13: Create ReleasePlan in tenant namespace
#
# The author label is set explicitly here, at create time, to a non-serviceaccount
# identity (RELEASE_AUTHOR). release-service's author webhook only derives an author
# from the requester when the label is absent; since this script runs as whatever
# ServiceAccount the caller is using (e.g. a CI pod's SA), an auto-derived author would
# be in the "system_serviceaccount_<ns>_<sa>" form, which the webhook rejects.
echo "📋 Creating ReleasePlan in tenant namespace '${TENANT_NS}'..."
kubectl apply -f - <<EOF
apiVersion: appstudio.redhat.com/v1alpha1
kind: ReleasePlan
metadata:
  labels:
    release.appstudio.openshift.io/auto-release: "true"
    release.appstudio.openshift.io/standing-attribution: "true"
    release.appstudio.openshift.io/author: "${RELEASE_AUTHOR}"
  name: ${RELEASE_NAME}
  namespace: ${TENANT_NS}
spec:
  application: ${APPLICATION}
  target: ${MANAGED_NS}
EOF

echo ""
echo "✅ Release setup completed successfully!"
echo ""
echo "Resources created in managed namespace '${MANAGED_NS}':"
echo "  - Namespace: ${MANAGED_NS} (with label konflux-ci.dev/type: tenant)"
if [[ "${IS_OPENSHIFT}" == "true" ]]; then
    echo "  - ConfigMap: trusted-ca (OpenShift trusted CA bundle injection)"
fi
echo "  - EnterpriseContractPolicy: ${CONFORMA_POLICY}"
echo "  - RoleBinding: authenticated-konflux-viewer -> ClusterRole/konflux-viewer-user-actions"
echo "  - ImageRepository: trusted-artifacts"
for COMPONENT in "${COMPONENTS[@]}"; do
    echo "  - ImageRepository: ${COMPONENT}"
done
echo "  - ServiceAccount: release-pipeline (with push secrets)"
echo "  - RoleBinding: release-pipeline-resource-role-binding -> ClusterRole/release-pipeline-resource-role"
if [[ "${SSO_SECRET_CREATED}" == "true" ]]; then
    echo "  - Secret: release-sso-secret (SSO credentials from 'tpa-realm-clients')"
else
    echo "  - Secret: release-sso-secret (SKIPPED - Secret 'tpa-realm-client' in 'tsf' not found)"
fi
echo "  - ReleasePlanAdmission: ${RELEASE_NAME}"
echo ""
echo "Resources created in tenant namespace '${TENANT_NS}':"
echo "  - ReleasePlan: ${RELEASE_NAME} -> ${MANAGED_NS}"
