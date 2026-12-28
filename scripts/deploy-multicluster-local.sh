#!/usr/bin/env bash
#
# One-command Kind hub + N spokes with MultiKueue wiring.
#
# Docs: operator/docs/content/docs/installation/install-multicluster-local.md
#
# Hub:  scripts/deploy-local.sh (unchanged) with KIND_CLUSTER=konflux-hub
# Spoke: scripts/deploy-spoke-local.sh for each spoke
# Wire:  Kueue + TektonConfig Hub/Spoke kueue + MultiKueue registration
#        (helpers in scripts/helpers/; manifests under
#        dependencies/multicluster-local/)
#
# Prerequisites:
#   - kind, kubectl, kustomize, make, openssl, podman or docker
#   - Linux inotify limits for multiple Kind nodes (best-effort raise)
#
# Usage:
#   ./scripts/deploy-multicluster-local.sh
#   SPOKE_COUNT=2 ./scripts/deploy-multicluster-local.sh
#   VERIFY_HUB_SPOKE_API=0 ./scripts/deploy-multicluster-local.sh   # skip verify pod
#   OPERATOR_INSTALL_METHOD=build ./scripts/deploy-multicluster-local.sh  # local image
#
# Operator install (OPERATOR_INSTALL_METHOD, default checkout — same as deploy-local.sh):
#   checkout — Quay image for the current git SHA (or OPERATOR_GIT_SHA)
#   build    — build localhost/konflux-operator:local and load into Kind
#
# Teardown:
#   kind delete cluster --name konflux-hub
#   kind delete cluster --name konflux-spoke-1
#
# If a single-cluster Kind named "konflux" is present and HUB_CLUSTER is not
# "konflux", it is deleted first in favor of hub+spoke (frees host ports for
# the hub). Documented in install-multicluster-local.md.
#
# LOCAL DEVELOPMENT / CI bootstrap only. Does not modify deploy-local.sh.
# On Podman with Kind, set KIND_EXPERIMENTAL_PROVIDER=podman in the environment
# (same as deploy-local / install-local docs). OPERATOR_INSTALL_METHOD=build
# loads images via podman save + kind load image-archive (shared helper).
#
# Hub→spoke API uses Kind container DNS (<spoke>-control-plane:6443). That needs
# working inter-container DNS (Docker, or Podman with the same). VERIFY_HUB_SPOKE_API
# (default on) fails fast if name resolution or auth does not work.

# shellcheck source-path=SCRIPTDIR
set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(dirname "${SCRIPT_DIR}")
# Used by sourced helpers/multicluster-wiring.sh
MC_DIR="${REPO_ROOT}/dependencies/multicluster-local"
export MC_DIR

# shellcheck disable=SC1091 source=helpers/multicluster-common.sh
. "${SCRIPT_DIR}/helpers/multicluster-common.sh"
# shellcheck disable=SC1091 source=helpers/multicluster-wiring.sh
. "${SCRIPT_DIR}/helpers/multicluster-wiring.sh"

# Same precedence as deploy-local.sh: caller env > deploy-local.env > defaults.
# Load before resolving operator image so hub and spokes share one config.
ENV_FILE="${SCRIPT_DIR}/deploy-local.env"
if [ -f "${ENV_FILE}" ]; then
    echo "Loading configuration from ${ENV_FILE}"
    _pre_env=$(export -p)
    # shellcheck disable=SC1090
    source "${ENV_FILE}"
    eval "$_pre_env"
    unset _pre_env
fi

SPOKE_COUNT="${SPOKE_COUNT:-1}"
HUB_CLUSTER="${HUB_CLUSTER:-konflux-hub}"
SPOKE_CLUSTER_PREFIX="${SPOKE_CLUSTER_PREFIX:-konflux-spoke}"
OPERATOR_INSTALL_METHOD="${OPERATOR_INSTALL_METHOD:-checkout}"
OPERATOR_IMAGE_REPO="${OPERATOR_IMAGE_REPO:-quay.io/konflux-ci/konflux-operator}"
KIND_MEMORY_GB="${KIND_MEMORY_GB:-6}"
SKIP_SECRETS="${SKIP_SECRETS:-true}"
# Default on: #10551 AC requires authenticated hub→spoke API check.
VERIFY_HUB_SPOKE_API="${VERIFY_HUB_SPOKE_API:-1}"
# Enable MultiKueue tenant Namespace/LocalQueue sync on the hub (independent of SKIP_SECRETS).
ENABLE_MULTIKUEUE_TENANT_SYNC="${ENABLE_MULTIKUEUE_TENANT_SYNC:-1}"
WORK_DIR="${WORK_DIR:-}"

need_cmd kind
need_cmd kubectl
need_cmd kustomize
need_cmd make
need_cmd openssl

if ! [[ "${SPOKE_COUNT}" =~ ^[1-9][0-9]*$ ]]; then
    echo "ERROR: SPOKE_COUNT must be a positive integer (got '${SPOKE_COUNT}')" >&2
    exit 1
fi

# Resolve the image the hub/spoke scripts will use (match deploy-local / deploy-spoke).
# Do not default OPERATOR_IMAGE for checkout — that would force localhost onto
# deploy-local and skip the Quay:SHA path.
case "${OPERATOR_INSTALL_METHOD}" in
    build)
        OPERATOR_IMAGE="${OPERATOR_IMAGE:-localhost/konflux-operator:local}"
        OPERATOR_IMG="${OPERATOR_IMAGE}"
        ;;
    checkout)
        if [ -n "${OPERATOR_IMAGE:-}" ]; then
            OPERATOR_IMG="${OPERATOR_IMAGE}"
        else
            OPERATOR_GIT_SHA="${OPERATOR_GIT_SHA:-$(git -C "${REPO_ROOT}" rev-parse HEAD)}"
            OPERATOR_IMG="${OPERATOR_IMAGE_REPO}:${OPERATOR_GIT_SHA}"
        fi
        ;;
    *)
        echo "ERROR: OPERATOR_INSTALL_METHOD must be 'build' or 'checkout' (got '${OPERATOR_INSTALL_METHOD}')" >&2
        exit 1
        ;;
esac

ensure_linux_inotify_limits

CONTAINER_TOOL="$(normalize_container_tool "$(resolve_container_tool)")"
[ -n "${CONTAINER_TOOL}" ] || { echo "ERROR: Neither docker nor podman is available" >&2; exit 1; }
export CONTAINER_TOOL
# Host go may be older than go.mod; never keep GOTOOLCHAIN=local for make install.
export GOTOOLCHAIN=auto

# Credentials (Kind kubeconfigs, MultiKueue SA token kubeconfigs) always go in a
# private mode-0700 directory. Never write them directly into a caller-supplied
# WORK_DIR: that path may be shared, and predictable filenames there enable a
# symlink plant before we open the file.
if [ -z "${WORK_DIR}" ]; then
    WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/konflux-multicluster.XXXXXX")
else
    mkdir -p "${WORK_DIR}"
    WORK_DIR=$(mktemp -d "${WORK_DIR}/konflux-multicluster.XXXXXX")
fi
chmod 700 "${WORK_DIR}"

echo "========================================="
echo "Konflux MultiKueue Kind Environment"
echo "========================================="
echo "  Hub:             ${HUB_CLUSTER} (via deploy-local.sh)"
echo "  Spokes:          ${SPOKE_COUNT} × ${SPOKE_CLUSTER_PREFIX}-N (via deploy-spoke-local.sh)"
echo "  Install method:  ${OPERATOR_INSTALL_METHOD}"
echo "  Operator image:  ${OPERATOR_IMG}"
echo "  Verify API:      ${VERIFY_HUB_SPOKE_API}"
echo "  Tenant sync:     ${ENABLE_MULTIKUEUE_TENANT_SYNC}"
echo "  Work dir:        ${WORK_DIR}"
echo ""

# Warn when SKIP_SECRETS=true but the CR resolver would pick konflux-e2e.yaml
# (requires quaytoken secret for image-controller). The user either needs to
# create secrets separately or switch to a CR that does not enable image-controller.
if [ "${SKIP_SECRETS}" = "true" ] && [ -n "${QUAY_TOKEN:-}" ] && [ -n "${QUAY_ORGANIZATION:-}" ] \
    && [ -z "${KONFLUX_CR:-}" ]; then
    echo "WARNING: SKIP_SECRETS=true but QUAY_TOKEN/QUAY_ORGANIZATION are set."
    echo "         deploy-local.sh will auto-select konflux-e2e.yaml, which enables"
    echo "         image-controller. Without the quaytoken secret, image-controller"
    echo "         stays unready and the Konflux CR will not reach Ready state."
    echo ""
    echo "  Options:"
    echo "    1. Set SKIP_SECRETS=false to create secrets during bootstrap."
    echo "    2. Set KONFLUX_CR to a sample that does not enable image-controller."
    echo "    3. Create the quaytoken secret manually before or after bootstrap."
    echo ""
fi

MC_TOTAL_START=$(date +%s)

# Single-cluster deploy-local uses Kind name "konflux" and binds hub host ports
# (registry, UI, …). Multicluster needs those ports for HUB_CLUSTER (default
# konflux-hub). Kind cannot rename clusters — delete the leftover when present
# and HUB_CLUSTER is not itself "konflux" (documented: existing konflux is
# removed in favor of hub+spoke).
SINGLE_CLUSTER_NAME="konflux"
if [ "${HUB_CLUSTER}" != "${SINGLE_CLUSTER_NAME}" ] \
    && kind get clusters 2>/dev/null | grep -q "^${SINGLE_CLUSTER_NAME}$"; then
    echo "Deleting existing Kind cluster '${SINGLE_CLUSTER_NAME}' in favor of hub+spoke ('${HUB_CLUSTER}')."
    echo "  (Host ports such as 9443/5001 cannot be shared; see install-multicluster-local.md.)"
    kind delete cluster --name "${SINGLE_CLUSTER_NAME}"
fi
unset SINGLE_CLUSTER_NAME

# --- Hub (existing deploy-local.sh, unmodified) ---
echo "=== Hub ==="
mc_stage_start "hub"
export KIND_CLUSTER="${HUB_CLUSTER}"
export KIND_MEMORY_GB
export SKIP_SECRETS
export OPERATOR_INSTALL_METHOD
export OPERATOR_IMAGE_REPO
# Export the same image selection hub and spokes will use (after env-file load).
if [ -n "${OPERATOR_IMAGE:-}" ]; then
    export OPERATOR_IMAGE
else
    unset OPERATOR_IMAGE
fi
if [ -n "${OPERATOR_GIT_SHA:-}" ]; then
    export OPERATOR_GIT_SHA
fi
# Same default as deploy-local.sh (registry host port on). If something else already
# holds the port, disable mapping for the hub so deploy-local can proceed.
ENABLE_REGISTRY_PORT="${ENABLE_REGISTRY_PORT:-1}"
REGISTRY_HOST_PORT="${REGISTRY_HOST_PORT:-5001}"
if [ "${ENABLE_REGISTRY_PORT}" = "1" ]; then
    _registry_conflict=""
    if command -v lsof >/dev/null 2>&1 && lsof -i ":${REGISTRY_HOST_PORT}" >/dev/null 2>&1; then
        _registry_conflict="host port ${REGISTRY_HOST_PORT} is in use"
    elif command -v ss >/dev/null 2>&1 && ss -ltn "sport = :${REGISTRY_HOST_PORT}" 2>/dev/null | grep -q ":${REGISTRY_HOST_PORT}"; then
        _registry_conflict="host port ${REGISTRY_HOST_PORT} is in use"
    fi
    if [ -n "${_registry_conflict}" ]; then
        echo "WARNING: ${_registry_conflict}; setting ENABLE_REGISTRY_PORT=0 for hub."
        echo "         Hub UI still works via kind-config NodePort. To keep the registry host"
        echo "         port, free ${REGISTRY_HOST_PORT} or set REGISTRY_HOST_PORT to a free port."
        ENABLE_REGISTRY_PORT=0
    fi
    unset _registry_conflict
fi
export ENABLE_REGISTRY_PORT REGISTRY_HOST_PORT

# Pin hub deploy/probes to a private Kind kubeconfig under WORK_DIR (never the
# caller's ambient KUBECONFIG; CWE-59 symlink-safe export_kind_kubeconfig).
# deploy-local runs with DEPLOY_LOCAL_SKIP_KIND=0 so a parent env cannot skip
# Kind context selection. Smoke/CI must use the merged kubeconfig printed at
# the end — contexts are not written to ~/.kube/config.
HUB_KUBECONFIG="$(kubeconfig_path "${HUB_CLUSTER}")"
hub_konflux_ready=0
if kind get clusters 2>/dev/null | grep -q "^${HUB_CLUSTER}$"; then
    # Populate from Kind when the hub already exists.
    HUB_KUBECONFIG="$(export_kind_kubeconfig "${HUB_CLUSTER}")"
    if kc "${HUB_KUBECONFIG}" get konflux konflux >/dev/null 2>&1 \
        && [ "$(kc "${HUB_KUBECONFIG}" get konflux konflux \
            -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = "True" ]; then
        hub_konflux_ready=1
    fi
fi

if [ "${hub_konflux_ready}" -eq 1 ] && [ "${FORCE_HUB_REINSTALL:-0}" != "1" ]; then
    echo "Hub Kind cluster '${HUB_CLUSTER}' already has Ready Konflux; skipping deploy-local.sh."
    echo "Set FORCE_HUB_REINSTALL=1 to force a full hub reinstall."
else
    # deploy-local → deploy-deps waits for TektonConfig Ready. A leftover Hub
    # kueue config keeps TektonMulticlusterProxyAAE (and thus TektonConfig)
    # NotReady, which makes that wait time out. Clear multi-cluster kueue
    # before calling deploy-local; wiring re-enables it later.
    if kind get clusters 2>/dev/null | grep -q "^${HUB_CLUSTER}$"; then
        HUB_KUBECONFIG="$(export_kind_kubeconfig "${HUB_CLUSTER}")"
        if kc "${HUB_KUBECONFIG}" get tektonconfig config >/dev/null 2>&1; then
            echo "Temporarily disabling TektonConfig multi-cluster kueue on hub so deploy-deps can proceed..."
            if ! kc "${HUB_KUBECONFIG}" patch tektonconfig config --type merge -p '{
              "spec": {
                "kueue": {
                  "disabled": true,
                  "multi-cluster-disabled": true
                }
              }
            }'; then
                echo "ERROR: Failed to patch TektonConfig kueue off on hub '${HUB_CLUSTER}' before deploy-local" >&2
                exit 1
            fi
            if ! kc "${HUB_KUBECONFIG}" wait --for=condition=Ready \
                tektonconfig/config --timeout=5m; then
                echo "WARNING: TektonConfig not Ready after disabling kueue; continuing to deploy-local.sh."
            fi
        fi
    fi

    echo "Running deploy-local.sh for hub (KUBECONFIG=${HUB_KUBECONFIG})..."
    # Subshell env only: do not export into the rest of this script (spokes set their own).
    # If the hub Kind cluster does not exist yet, kind create populates this path.
    env \
        KUBECONFIG="${HUB_KUBECONFIG}" \
        DEPLOY_LOCAL_SKIP_KIND=0 \
        "${SCRIPT_DIR}/deploy-local.sh"
fi
HUB_KUBECONFIG="$(export_kind_kubeconfig "${HUB_CLUSTER}")"
mc_stage_end "hub"

# Ensure Tekton Results TLS is issued by konflux-issuer regardless of whether
# deploy-local.sh ran. The script is idempotent: it no-ops when the applied CR
# does not set proxy.tektonResults.caBundleSecretRef and on OpenShift.
echo ""
echo "=== Tekton Results TLS (konflux-issuer) ==="
env KUBECONFIG="${HUB_KUBECONFIG}" bash "${SCRIPT_DIR}/ensure-tekton-results-tls.sh" "${REPO_ROOT}"

# --- Spokes ---
SPOKE_CLUSTERS=()
i=1
while [ "${i}" -le "${SPOKE_COUNT}" ]; do
    s="$(spoke_name "${i}")"
    SPOKE_CLUSTERS+=("${s}")
    echo ""
    echo "=== Spoke: deploy-spoke-local.sh (${s}) ==="
    mc_stage_start "spoke ${s}"
    spoke_env=(
        "KIND_CLUSTER=${s}"
        "OPERATOR_INSTALL_METHOD=${OPERATOR_INSTALL_METHOD}"
        "OPERATOR_IMAGE_REPO=${OPERATOR_IMAGE_REPO}"
        "CONTAINER_TOOL=${CONTAINER_TOOL}"
        "KIND_EXPERIMENTAL_PROVIDER=${KIND_EXPERIMENTAL_PROVIDER:-}"
    )
    if [ -n "${OPERATOR_IMAGE:-}" ]; then
        spoke_env+=("OPERATOR_IMAGE=${OPERATOR_IMAGE}")
    fi
    if [ -n "${OPERATOR_GIT_SHA:-}" ]; then
        spoke_env+=("OPERATOR_GIT_SHA=${OPERATOR_GIT_SHA}")
    fi
    env "${spoke_env[@]}" "${SCRIPT_DIR}/deploy-spoke-local.sh"
    export_kind_kubeconfig "${s}" >/dev/null
    mc_stage_end "spoke ${s}"
    i=$((i + 1))
done

# --- MultiKueue wiring ---
echo ""
echo "=== MultiKueue wiring ==="
mc_stage_start "wire MultiKueue"
wire_multikueue "${HUB_KUBECONFIG}" "${SPOKE_CLUSTERS[@]}"
mc_stage_end "wire MultiKueue"

if [ "${VERIFY_HUB_SPOKE_API}" = "1" ]; then
    echo ""
    echo "=== Verifying hub→spoke API connectivity ==="
    mc_stage_start "verify hub→spoke API"
    for s in "${SPOKE_CLUSTERS[@]}"; do
        verify_spoke_api_from_hub "${HUB_KUBECONFIG}" "${s}"
    done
    mc_stage_end "verify hub→spoke API"
else
    echo "Skipping hub→spoke API verify (VERIFY_HUB_SPOKE_API=${VERIFY_HUB_SPOKE_API})."
fi

if [ "${ENABLE_MULTIKUEUE_TENANT_SYNC}" = "1" ]; then
    echo ""
    echo "=== MultiKueue tenant sync (hub→spoke Namespaces + LocalQueues) ==="
    mc_stage_start "tenant sync"
    enable_multikueue_tenant_sync "${HUB_KUBECONFIG}" "${SPOKE_CLUSTERS[@]}"
    mc_stage_end "tenant sync"
else
    echo "Skipping MultiKueue tenant sync (ENABLE_MULTIKUEUE_TENANT_SYNC=${ENABLE_MULTIKUEUE_TENANT_SYNC})."
fi

EXPECTED_CLUSTERS=$((1 + SPOKE_COUNT))
ACTUAL_CLUSTERS=$(kind get clusters | grep -cE "^(${HUB_CLUSTER}|${SPOKE_CLUSTER_PREFIX}-[0-9]+)$" || true)
if [ "${ACTUAL_CLUSTERS}" -lt "${EXPECTED_CLUSTERS}" ]; then
    echo "ERROR: Expected ${EXPECTED_CLUSTERS} Kind clusters matching hub/spokes, found ${ACTUAL_CLUSTERS}" >&2
    exit 1
fi

MC_TOTAL_ELAPSED=$(( $(date +%s) - MC_TOTAL_START ))

# Merged contexts for Go smoke / kubectl --context (private per-cluster files
# alone are not on the default kubeconfig load path; see CWE-59 notes above).
MERGED_KUBECONFIG="$(write_merged_kind_kubeconfig \
    "${WORK_DIR}/kubeconfig" "${HUB_CLUSTER}" "${SPOKE_CLUSTERS[@]}")"

echo ""
echo "========================================="
echo "MultiKueue Kind environment is ready"
echo "========================================="
echo "  Clusters:        ${EXPECTED_CLUSTERS} (hub + ${SPOKE_COUNT} spoke(s))"
echo "  Hub kubeconfig:  ${HUB_KUBECONFIG}"
echo "  Merged kubeconfig (smoke): ${MERGED_KUBECONFIG}"
echo "  Smoke namespace:  multikueue-smoke"
echo "  MultiKueueCluster + AdmissionCheck: Active"
if [ "${ENABLE_MULTIKUEUE_TENANT_SYNC}" = "1" ]; then
    echo "  Tenant sync:     enabled (CronJob tenant-sync/tenant-sync)"
fi
echo ""
mc_print_stage_timings "${MC_TOTAL_ELAPSED}"
echo ""
echo "  export KUBECONFIG=${MERGED_KUBECONFIG}"
echo "  kubectl --context kind-${HUB_CLUSTER} get multikueuecluster"
echo ""
echo "Access the UI (hub):"
echo "  https://localhost:9443"
echo ""
echo "Demo user credentials:"
echo "  user1@konflux.dev / password"
echo "  user2@konflux.dev / password"
echo ""
echo "Work dir: ${WORK_DIR}"
