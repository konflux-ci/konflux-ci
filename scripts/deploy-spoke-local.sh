#!/usr/bin/env bash
#
# Deploy a Konflux spoke on a Kind cluster (installationType: spoke).
#
# Spoke half of the MultiKueue Kind smoke path (operator-multikueue-kind-smoke):
#   Kind cluster (no host port mappings) → cert-manager → operator → spoke CR
#
# Does not install Tekton or Kueue. MultiKueue wiring is handled by
# scripts/deploy-multicluster-local.sh after spokes are up.
#
# Usage:
#   ./scripts/deploy-spoke-local.sh
#   KIND_CLUSTER=konflux-spoke-2 ./scripts/deploy-spoke-local.sh
#   OPERATOR_INSTALL_METHOD=build OPERATOR_IMAGE=localhost/konflux-operator:local \
#     ./scripts/deploy-spoke-local.sh
#
# Operator install (OPERATOR_INSTALL_METHOD, default checkout — same as deploy-local.sh):
#   checkout — Quay image for the current git SHA (or OPERATOR_GIT_SHA)
#   build    — build localhost/konflux-operator:local and load into Kind
#
# Prerequisites: kind, kubectl, kustomize, make, podman or docker
# Go: required for OPERATOR_INSTALL_METHOD=build (image build). For checkout,
#     same as deploy-local — `make deploy` may bootstrap tools into operator/bin
#     via go install if they are missing.
#
# This script is for LOCAL DEVELOPMENT / CI convenience only.

# shellcheck source-path=SCRIPTDIR
set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(dirname "${SCRIPT_DIR}")

# shellcheck disable=SC1091 source=helpers/multicluster-common.sh
. "${SCRIPT_DIR}/helpers/multicluster-common.sh"

KIND_CLUSTER="${KIND_CLUSTER:-konflux-spoke}"
OPERATOR_INSTALL_METHOD="${OPERATOR_INSTALL_METHOD:-checkout}"
OPERATOR_IMAGE_REPO="${OPERATOR_IMAGE_REPO:-quay.io/konflux-ci/konflux-operator}"
KONFLUX_SPOKE_CR="${KONFLUX_SPOKE_CR:-${REPO_ROOT}/dependencies/multicluster-local/konflux-spoke.yaml}"
SKIP_KIND="${SKIP_KIND:-0}"

# Write Kind's kubeconfig for this cluster so probes/deploy ignore ambient KUBECONFIG.
export_spoke_kubeconfig() {
    local out
    out=$(mktemp "${TMPDIR:-/tmp}/kind-spoke-kubeconfig.XXXXXX")
    kind get kubeconfig --name "${KIND_CLUSTER}" >"${out}"
    chmod 600 "${out}"
    printf '%s\n' "${out}"
}

need_cmd kind
need_cmd kubectl
need_cmd kustomize
need_cmd make

CONTAINER_TOOL="$(normalize_container_tool "$(resolve_container_tool)")"
[ -n "${CONTAINER_TOOL}" ] || { echo "ERROR: Neither docker nor podman is available" >&2; exit 1; }
export CONTAINER_TOOL

case "${OPERATOR_INSTALL_METHOD}" in
    build|checkout) ;;
    *)
        echo "ERROR: OPERATOR_INSTALL_METHOD must be 'build' or 'checkout' (got '${OPERATOR_INSTALL_METHOD}')" >&2
        exit 1
        ;;
esac

# Image selection matches deploy-local: checkout uses OPERATOR_IMAGE if set,
# else Quay:SHA; build defaults to localhost/konflux-operator:local.
if [ "${OPERATOR_INSTALL_METHOD}" = "checkout" ]; then
    if [ -n "${OPERATOR_IMAGE:-}" ]; then
        OPERATOR_IMG="${OPERATOR_IMAGE}"
    else
        OPERATOR_GIT_SHA="${OPERATOR_GIT_SHA:-$(git -C "${REPO_ROOT}" rev-parse HEAD)}"
        OPERATOR_IMG="${OPERATOR_IMAGE_REPO}:${OPERATOR_GIT_SHA}"
    fi
    if ! "${CONTAINER_TOOL}" manifest inspect "${OPERATOR_IMG}" >/dev/null 2>&1; then
        echo "ERROR: Operator image ${OPERATOR_IMG} not found; use OPERATOR_INSTALL_METHOD=build" >&2
        exit 1
    fi
else
    OPERATOR_IMG="${OPERATOR_IMAGE:-localhost/konflux-operator:local}"
    if ! "${CONTAINER_TOOL}" image exists "${OPERATOR_IMG}" >/dev/null 2>&1 \
        && ! "${CONTAINER_TOOL}" inspect "${OPERATOR_IMG}" >/dev/null 2>&1; then
        echo "Building operator image ${OPERATOR_IMG}..."
        (
            cd "${REPO_ROOT}/operator"
            make docker-build IMG="${OPERATOR_IMG}" CONTAINER_TOOL="${CONTAINER_TOOL}"
        )
    fi
fi

echo "========================================="
echo "Konflux Spoke Local Deployment"
echo "========================================="
echo "  Kind cluster:    ${KIND_CLUSTER}"
echo "  Install method:  ${OPERATOR_INSTALL_METHOD}"
echo "  Operator image:  ${OPERATOR_IMG}"
echo "  Konflux CR:      ${KONFLUX_SPOKE_CR}"
echo "  Container tool:  ${CONTAINER_TOOL}"
echo ""

if [ "${SKIP_KIND}" != "1" ]; then
    if kind get clusters 2>/dev/null | grep -q "^${KIND_CLUSTER}$"; then
        KUBECONFIG="$(export_spoke_kubeconfig)"
        export KUBECONFIG
        if kubectl --kubeconfig "${KUBECONFIG}" cluster-info >/dev/null 2>&1; then
            echo "Kind cluster '${KIND_CLUSTER}' already exists; reusing."
        else
            echo "Kind cluster '${KIND_CLUSTER}' exists but is not responding; recreating."
            kind delete cluster --name "${KIND_CLUSTER}"
            SKIP_KIND=0
        fi
    fi

    if ! kind get clusters 2>/dev/null | grep -q "^${KIND_CLUSTER}$"; then
        cfg=$(mktemp "${TMPDIR:-/tmp}/kind-spoke-XXXXXX")
        cat >"${cfg}" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
EOF
        echo "Creating spoke Kind cluster '${KIND_CLUSTER}' (no host port mappings)..."
        kind create cluster --name "${KIND_CLUSTER}" --config "${cfg}" --wait 5m
        rm -f "${cfg}"
    fi
fi

# Always target this Kind cluster via an explicit kubeconfig (not ambient KUBECONFIG).
KUBECONFIG="$(export_spoke_kubeconfig)"
export KUBECONFIG

# checkout: cluster pulls from Quay (same as deploy-local). build: load local image.
if [ "${OPERATOR_INSTALL_METHOD}" = "build" ]; then
    load_image_into_kind "${KIND_CLUSTER}" "${OPERATOR_IMG}" "${CONTAINER_TOOL}"
fi

echo "Installing cert-manager..."
kubectl apply -k "${REPO_ROOT}/dependencies/cert-manager"
kubectl wait --for=condition=Available deployment \
    -l app.kubernetes.io/instance=cert-manager -n cert-manager --timeout=10m

echo "Deploying Konflux operator..."
(
    cd "${REPO_ROOT}/operator"
    # Host go may be older than go.mod; never keep GOTOOLCHAIN=local here.
    export GOTOOLCHAIN=auto
    # Match deploy-local.sh: checkout → make deploy only; build → install + deploy.
    if [ "${OPERATOR_INSTALL_METHOD}" = "checkout" ]; then
        make deploy IMG="${OPERATOR_IMG}"
    else
        make install
        make deploy IMG="${OPERATOR_IMG}"
    fi
    # Reset kustomization image edit from make deploy (same as deploy-local.sh).
    # Note: this also discards any pre-existing local edits to that file; avoid
    # hand-editing config/manager/kustomization.yaml across a spoke deploy.
    git checkout config/manager/kustomization.yaml 2>/dev/null || true
)
kubectl wait --for=condition=Available \
    deployment/konflux-operator-controller-manager -n konflux-operator --timeout=10m

echo "Applying spoke Konflux CR..."
kubectl apply -f "${KONFLUX_SPOKE_CR}"
kubectl wait --for=condition=Ready konflux/konflux --timeout=10m

echo ""
echo "✓ Spoke '${KIND_CLUSTER}' is ready (installationType: spoke)"
echo "  kubectl --kubeconfig ${KUBECONFIG} get konflux"
