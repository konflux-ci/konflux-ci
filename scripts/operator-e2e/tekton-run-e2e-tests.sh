#!/usr/bin/env bash
# Tekton tests step: wait for Konflux CR, run test resources + integration + conformance.
# Run from konflux-ci repo root with KUBECONFIG and env set by the Task launcher.
# Optional env (space-separated extra go test flags):
#   E2E_INTEGRATION_GO_TEST_EXTRA_ARGS — appended to: go test . ./pkg/...
#   E2E_CONFORMANCE_GO_TEST_EXTRA_ARGS — forwarded to run-conformance-tests.sh (conformance suite only).
# Optional timeouts (forwarded into conformance):
#   E2E_RELEASE_PIPELINE_TIMEOUT — per-attempt managed release PipelineRun wait (Go; default 15m).
#   E2E_CONFORMANCE_TEST_TIMEOUT — conformance go test -timeout (default 45m; Tekton Kind uses 75m).
#   KONFLUX_NAMESPACE_PREFIX — prefix applied to Konflux component namespaces (must end with a hyphen).
set -euo pipefail

REPO_ROOT="$(cd "${1:?usage: $0 REPO_ROOT}" && pwd)"
cd "${REPO_ROOT}"
# Cloned on a root-owned emptyDir mount by task-runner; go-toolset runs as a different UID.
git config --global --add safe.directory "${REPO_ROOT}"

: "${E2E_KONFLUX_READY_TIMEOUT:?}"

# kubectl / yq / jq copied by tekton-copy-shared-tools.sh (go-toolset step); jq needs shared libs in /mnt/e2e-shared/lib.
export PATH="/mnt/e2e-shared/bin:${PATH}"
export LD_LIBRARY_PATH="/mnt/e2e-shared/lib:${LD_LIBRARY_PATH:-}"

export KUBECONFIG="${KUBECONFIG:-/mnt/e2e-shared/kubeconfig}"
export RELEASE_TA_OCI_STORAGE="${E2E_RELEASE_TA_OCI_STORAGE:-}"
KONFLUX_NAMESPACE_PREFIX="${KONFLUX_NAMESPACE_PREFIX:-}"
export KONFLUX_NAMESPACE_PREFIX
E2E_APPLICATIONS_NAMESPACE="${E2E_APPLICATIONS_NAMESPACE:-${KONFLUX_NAMESPACE_PREFIX}default-tenant}"
export E2E_APPLICATIONS_NAMESPACE
kubectl config current-context

echo "Waiting for Konflux CR to exist..."
for _ in $(seq 1 120); do
  if kubectl get konflux konflux >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
if ! kubectl get konflux konflux >/dev/null 2>&1; then
  echo "Timed out waiting for konflux/konflux resource to be created." >&2
  exit 1
fi

echo "Waiting for Konflux to be Ready (timeout ${E2E_KONFLUX_READY_TIMEOUT})..."
kubectl wait --for=condition=Ready konflux konflux --timeout="${E2E_KONFLUX_READY_TIMEOUT}"

export SKIP_SAMPLE_COMPONENTS=true
./deploy-test-resources.sh

PF_LOG=/mnt/e2e-shared/port-forward.log
PF_PID=""
cleanup() {
  kill "${PF_PID:-}" 2>/dev/null || true
}
trap cleanup EXIT

kubectl port-forward -n "${KONFLUX_NAMESPACE_PREFIX}konflux-ui" svc/proxy 9443:9443 >"${PF_LOG}" 2>&1 &
PF_PID=$!

for _ in $(seq 1 90); do
  if curl -sk --connect-timeout 2 -o /dev/null "https://127.0.0.1:9443/health" 2>/dev/null; then
    echo "Konflux UI port-forward ready (127.0.0.1:9443 -> ${KONFLUX_NAMESPACE_PREFIX}konflux-ui/proxy:9443)."
    break
  fi
  if ! kill -0 "${PF_PID}" 2>/dev/null; then
    echo "kubectl port-forward exited before becoming ready; log:" >&2
    cat "${PF_LOG}" >&2 || true
    exit 1
  fi
  sleep 1
done
if ! kill -0 "${PF_PID}" 2>/dev/null; then
  echo "kubectl port-forward is not running." >&2
  cat "${PF_LOG}" >&2 || true
  exit 1
fi
if ! curl -sk --connect-timeout 2 -o /dev/null "https://127.0.0.1:9443/health" 2>/dev/null; then
  echo "Timed out waiting for https://localhost:9443/health via port-forward." >&2
  cat "${PF_LOG}" >&2 || true
  exit 1
fi

(
  cd "${REPO_ROOT}/test/go-tests"
  # Deliberate word-splitting for multiple flags; see scripts/operator-e2e/README.md.
  # shellcheck disable=SC2086
  go test . ./pkg/... ${E2E_INTEGRATION_GO_TEST_EXTRA_ARGS:-}
)
# Operand metrics only: the deploy Task runs bin/manager OOC; operator metrics have no endpoints here.
METRICS_GINKGO_LABEL_FILTER='metrics && component' \
  bash scripts/operator-e2e/run-metrics-integration-tests.sh "${REPO_ROOT}"
eval "$(bash scripts/operator-e2e/prepare-conformance-env.sh "${REPO_ROOT}")"
export GITHUB_TOKEN="${GH_TOKEN:-}"
export MY_GITHUB_ORG="${GH_ORG:-}"
export QUAY_TOKEN=""
JUNIT="${REPO_ROOT}/junit-conformance.xml"
bash scripts/operator-e2e/run-conformance-tests.sh "${REPO_ROOT}" "${JUNIT}"
