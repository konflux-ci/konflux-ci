#!/usr/bin/env bash
# Rebuild operator/pkg/manifests/<component>/manifests.yaml for every top-level
# component under operator/upstream-kustomizations (same layout as process-component.sh).
#
# Usage:
#   rebuild-upstream-manifests.sh <workspace-root>
#
# Requires: kustomize and yq on PATH.
set -euo pipefail

WORKSPACE_ROOT="${1:-}"
if [[ -z "${WORKSPACE_ROOT}" ]]; then
  echo "Usage: $0 <workspace-root>" >&2
  exit 1
fi
WORKSPACE_ROOT="$(cd "${WORKSPACE_ROOT}" && pwd)"

# Checked before anything is written: a tool found missing halfway through
# would leave the tree holding some regenerated files and some stale ones.
if ! command -v kustomize &>/dev/null; then
  echo "kustomize is required but not installed" >&2
  exit 1
fi
if ! command -v yq &>/dev/null; then
  echo "yq is required but not installed" >&2
  exit 1
fi

# generate_to runs a command and replaces dest only once it has succeeded and
# produced output. Redirecting into dest directly would empty a committed file
# before the command ran, so a failure left an empty file behind rather than
# the previous contents.
generate_to() {
  local dest=$1
  shift
  local tmp
  tmp="$(mktemp)"
  if ! "$@" >"${tmp}"; then
    rm -f "${tmp}"
    echo "failed to generate ${dest}: $1" >&2
    return 1
  fi
  if [[ ! -s "${tmp}" ]]; then
    rm -f "${tmp}"
    echo "refusing to write empty ${dest}: $1 produced no output" >&2
    return 1
  fi
  mv "${tmp}" "${dest}"
}

shopt -s nullglob
mapfile -t component_dirs < <(
  for dir in "${WORKSPACE_ROOT}/operator/upstream-kustomizations"/*; do
    if [[ -d "${dir}" ]]; then
      printf '%s\n' "${dir}"
    fi
  done | sort
)

for dir in "${component_dirs[@]}"; do
  component="$(basename "${dir}")"
  out_dir="${WORKSPACE_ROOT}/operator/pkg/manifests/${component}"
  mkdir -p "${out_dir}"
  echo "kustomize build -> operator/pkg/manifests/${component}/manifests.yaml"
  generate_to "${out_dir}/manifests.yaml" \
    kustomize build "${WORKSPACE_ROOT}/operator/upstream-kustomizations/${component}"
done

# Extract CRDs from rendered manifests into test/crds/ for envtest.
# Controllers that Owns() CRs of CRDs they install need the CRD present
# before the manager starts. Follows the cert-manager extraction pattern
# in .github/scripts/update-third-party-manifests.sh.
EC_CRD_DIR="${WORKSPACE_ROOT}/operator/test/crds/enterprise-contract"
mkdir -p "${EC_CRD_DIR}"
generate_to "${EC_CRD_DIR}/enterprisecontractpolicies.appstudio.redhat.com.yaml" \
  yq 'select(.kind == "CustomResourceDefinition" and .metadata.name == "enterprisecontractpolicies.appstudio.redhat.com")' \
  "${WORKSPACE_ROOT}/operator/pkg/manifests/enterprise-contract/manifests.yaml"
echo "Extracted enterprise-contract CRDs for envtest"

# Release has multiple CRDs; only extract the one needed by envtest (Owns() watch target).
RELEASE_CRD_DIR="${WORKSPACE_ROOT}/operator/test/crds/release"
mkdir -p "${RELEASE_CRD_DIR}"
generate_to "${RELEASE_CRD_DIR}/releaseserviceconfigs.appstudio.redhat.com.yaml" \
  yq 'select(.kind == "CustomResourceDefinition" and .metadata.name == "releaseserviceconfigs.appstudio.redhat.com")' \
  "${WORKSPACE_ROOT}/operator/pkg/manifests/release/manifests.yaml"
echo "Extracted release CRDs for envtest"
