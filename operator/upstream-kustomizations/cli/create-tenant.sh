#!/bin/bash -e

# Script to create a new Konflux tenant namespace with all required resources.
# Note: this script needs to be compatible with Bash 3.x to support both macOS and Linux.

# KEEP IN SYNC with setup-release.sh apply_tenant_localqueue (same YAML / defaults).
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
Usage: $(basename "$0") -n <namespace> -u <admin-user> [OPTIONS]

Create a new Konflux tenant namespace with all required resources.

Required arguments:
  -n, --namespace    Name of the tenant namespace to create
  -u, --admin-user   Name of the admin user (e.g., user1@konflux.dev)

Options:
  -q, --enable-local-queue
                     Create a Kueue LocalQueue (pipelines-queue) in the
                     namespace if absent. Existing same-name queues are
                     left unchanged when they already point at the
                     requested ClusterQueue; a different ClusterQueue is
                     a conflict error (no modify/adopt). Requires the
                     Kueue LocalQueue API and an existing ClusterQueue.
                     Also accepted via ENABLE_KUEUE_LOCAL_QUEUE=1.
  --cluster-queue <name>
                     ClusterQueue for the LocalQueue (default:
                     cluster-pipeline-queue). Only used with -q.
                     If a LocalQueue already exists with another
                     ClusterQueue, delete it (or use a new name) first.
  -h, --help         Show this help message

Example:
  $(basename "$0") -n my-tenant -u user1@konflux.dev
  $(basename "$0") -n my-tenant -u user1@konflux.dev -q
EOF
}

# Require a present, non-option operand for flags that take a value.
# Prevents e.g. `--cluster-queue -q` from swallowing -q as the ClusterQueue name.
require_option_arg() {
    local opt="$1"
    local val="${2-}"
    if [[ -z "$val" || "$val" == -* ]]; then
        echo "Error: ${opt} requires a value (got '${val:-<missing>}')" >&2
        usage >&2
        exit 1
    fi
}

# Parse arguments
ENABLE_LOCAL_QUEUE=false
if [[ "${ENABLE_KUEUE_LOCAL_QUEUE:-}" == "1" || "${ENABLE_KUEUE_LOCAL_QUEUE:-}" == "true" ]]; then
    ENABLE_LOCAL_QUEUE=true
fi
CLUSTER_QUEUE="cluster-pipeline-queue"

while [[ $# -gt 0 ]]; do
    case $1 in
        -n|--namespace)
            require_option_arg "$1" "${2-}"
            NAMESPACE="$2"
            shift 2
            ;;
        -u|--admin-user)
            require_option_arg "$1" "${2-}"
            ADMIN_USER="$2"
            shift 2
            ;;
        -q|--enable-local-queue)
            ENABLE_LOCAL_QUEUE=true
            shift
            ;;
        --cluster-queue)
            require_option_arg "$1" "${2-}"
            CLUSTER_QUEUE="$2"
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

# Validate required arguments
if [[ -z "${NAMESPACE:-}" ]]; then
    echo "Error: Namespace is required" >&2
    usage >&2
    exit 1
fi

if [[ -z "${ADMIN_USER:-}" ]]; then
    echo "Error: Admin user is required" >&2
    usage >&2
    exit 1
fi

echo "🏗️  Creating Konflux tenant namespace: ${NAMESPACE}"

# Create the namespace with tenant label
echo "📦 Creating namespace..."
kubectl apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: ${NAMESPACE}
  labels:
    konflux-ci.dev/type: tenant
EOF

# Create RoleBinding for admin user
echo "👑 Creating RoleBinding for admin user: ${ADMIN_USER}..."
kubectl apply -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ${ADMIN_USER%%@*}-konflux-admin
  namespace: ${NAMESPACE}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: konflux-admin-user-actions
subjects:
- kind: User
  name: ${ADMIN_USER}
  apiGroup: rbac.authorization.k8s.io
EOF

if [[ "${ENABLE_LOCAL_QUEUE}" == "true" ]]; then
    apply_tenant_localqueue "${NAMESPACE}" "${CLUSTER_QUEUE}"
fi

echo "✅ Tenant namespace '${NAMESPACE}' created successfully!"
echo ""
echo "Resources created:"
echo "  - Namespace: ${NAMESPACE} (with label konflux-ci.dev/type: tenant)"
echo "  - RoleBinding: ${ADMIN_USER%%@*}-konflux-admin -> ClusterRole/konflux-admin-user-actions"
if [[ "${ENABLE_LOCAL_QUEUE}" == "true" ]]; then
    echo "  - LocalQueue: pipelines-queue -> ClusterQueue/${CLUSTER_QUEUE}"
fi
