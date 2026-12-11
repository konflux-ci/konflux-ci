#!/usr/bin/env bash
# Fail if rendered upstream operator manifests or third-party Helm outputs are
# out of date relative to operator/upstream-kustomizations and pinned chart versions.
#
# Usage:
#   verify-manifests-in-sync.sh [REPO_ROOT]
#
# Chart versions come from export-third-party-chart-env.sh (same pins as the scheduled update workflow).
#
# Requires: kustomize, helm, yq on PATH (same expectation as other workflows that
# invoke kustomize / update-third-party-manifests.sh without installing tools).
set -euo pipefail

REPO_ROOT="${1:-${GITHUB_WORKSPACE:-$(git rev-parse --show-toplevel)}}"
REPO_ROOT="$(cd "${REPO_ROOT}" && pwd)"
cd "${REPO_ROOT}"

source "${REPO_ROOT}/.github/scripts/export-third-party-chart-env.sh"

# Checked before the first write: this script regenerates tracked files in place
# and compares with git diff, so a tool found missing partway through would
# leave the tree modified and the result meaningless.
for tool in kustomize helm yq; do
  if ! command -v "${tool}" &>/dev/null; then
    echo "${tool} is required but not installed" >&2
    exit 1
  fi
done

# extract_crd replaces dest only once yq has succeeded and matched something.
# Redirecting into dest directly emptied the committed file before yq ran, so a
# failure or a filter that matched nothing left an empty file in the tree.
extract_crd() {
  local dest=$1
  local filter=$2
  local source_file=$3
  local tmp
  tmp="$(mktemp)"
  if ! yq "${filter}" "${source_file}" >"${tmp}"; then
    rm -f "${tmp}"
    echo "❌ yq failed extracting ${dest} from ${source_file}" >&2
    return 1
  fi
  if [[ ! -s "${tmp}" ]]; then
    rm -f "${tmp}"
    echo "❌ no document matched for ${dest} in ${source_file}" >&2
    return 1
  fi
  mv "${tmp}" "${dest}"
}

fail=false

echo "== Verifying upstream kustomize outputs =="
shopt -s nullglob
for dir in "${REPO_ROOT}/operator/upstream-kustomizations"/*; do
  [[ -d "${dir}" ]] || continue
  component="$(basename "${dir}")"
  committed="${REPO_ROOT}/operator/pkg/manifests/${component}/manifests.yaml"
  if [[ ! -f "${committed}" ]]; then
    echo "❌ Missing committed manifest: ${committed} (run rebuild-upstream-manifests.sh and commit)." >&2
    fail=true
    continue
  fi
  tmp="$(mktemp)"
  if ! kustomize build "${REPO_ROOT}/operator/upstream-kustomizations/${component}" >"${tmp}" 2>/tmp/kustomize.err; then
    echo "❌ kustomize build failed for ${component}" >&2
    cat /tmp/kustomize.err >&2 || true
    rm -f "${tmp}" /tmp/kustomize.err
    fail=true
    continue
  fi
  rm -f /tmp/kustomize.err
  if ! diff -u "${committed}" "${tmp}" >/tmp/diff.out 2>&1; then
    echo "❌ Upstream manifest drift for component: ${component} (run rebuild-upstream-manifests.sh and commit)." >&2
    head -n 80 /tmp/diff.out >&2 || cat /tmp/diff.out >&2
    fail=true
  else
    echo "  OK ${component}"
  fi
  rm -f "${tmp}"
done

echo "== Verifying upstream-derived envtest CRDs =="
ec_crd_path="operator/test/crds/enterprise-contract/enterprisecontractpolicies.appstudio.redhat.com.yaml"
mkdir -p "$(dirname "${ec_crd_path}")"
extract_crd "${ec_crd_path}" \
  'select(.kind == "CustomResourceDefinition" and .metadata.name == "enterprisecontractpolicies.appstudio.redhat.com")' \
  operator/pkg/manifests/enterprise-contract/manifests.yaml
# Release has multiple CRDs; only extract the one needed by envtest (Owns() watch target).
release_crd_path="operator/test/crds/release/releaseserviceconfigs.appstudio.redhat.com.yaml"
mkdir -p "$(dirname "${release_crd_path}")"
extract_crd "${release_crd_path}" \
  'select(.kind == "CustomResourceDefinition" and .metadata.name == "releaseserviceconfigs.appstudio.redhat.com")' \
  operator/pkg/manifests/release/manifests.yaml

envtest_crd_paths=("${ec_crd_path}" "${release_crd_path}")
if ! git diff --exit-code -- "${envtest_crd_paths[@]}" 2>/dev/null; then
  echo "❌ Upstream-derived envtest CRD drift (run rebuild-upstream-manifests.sh and commit)." >&2
  git --no-pager diff -- "${envtest_crd_paths[@]}" >&2 || true
  fail=true
else
  echo "  OK upstream-derived envtest CRDs"
fi

echo "== Verifying third-party Helm outputs =="
export CERT_MANAGER_VERSION TRUST_MANAGER_VERSION PROMETHEUS_OPERATOR_VERSION
bash "${REPO_ROOT}/.github/scripts/update-third-party-manifests.sh" "${REPO_ROOT}"

third_paths=(
  "dependencies/cert-manager/cert-manager.yaml"
  "dependencies/trust-manager/trust-manager.yaml"
  "operator/test/crds/cert-manager/cert-manager.crds.yaml"
  "operator/test/crds/prometheus/servicemonitors.monitoring.coreos.com.yaml"
  "dependencies/prometheus-operator-crds/servicemonitors.monitoring.coreos.com.yaml"
)
if ! git diff --exit-code -- "${third_paths[@]}" 2>/dev/null; then
  echo "❌ Third-party manifest drift (regenerate with update-third-party-manifests.sh and commit)." >&2
  git --no-pager diff -- "${third_paths[@]}" >&2 || true
  fail=true
else
  echo "  OK third-party manifests"
fi

echo "== Verifying OpenShift envtest CRDs =="
bash "${REPO_ROOT}/.github/scripts/update-openshift-test-crds.sh" "${REPO_ROOT}"

openshift_paths=(
  "operator/test/crds/openshift/clusterversions.config.openshift.io.yaml"
  "operator/test/crds/openshift/ingresses.config.openshift.io.yaml"
  "operator/test/crds/openshift/consolelinks.console.openshift.io.yaml"
  "operator/test/crds/openshift/securitycontextconstraints.security.openshift.io.yaml"
)
if ! git diff --exit-code -- "${openshift_paths[@]}" 2>/dev/null; then
  echo "❌ OpenShift envtest CRD drift (regenerate with update-openshift-test-crds.sh and commit)." >&2
  git --no-pager diff -- "${openshift_paths[@]}" >&2 || true
  fail=true
else
  echo "  OK OpenShift envtest CRDs"
fi

if [[ "${fail}" == true ]]; then
  echo "" >&2
  echo "FAIL: One or more generated manifests are out of sync." >&2
  exit 1
fi

echo "PASS: upstream kustomize outputs and third-party manifests match the tree."
