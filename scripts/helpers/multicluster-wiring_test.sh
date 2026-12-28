#!/usr/bin/env bash
# Stubbed checks for spoke admission-policy apply, workload RoleBindings, and
# tenant-sync queue wait. kc is replaced after sourcing so no cluster is used.
set -euo pipefail

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
REPO_ROOT="${ROOT}"
MC_DIR="${ROOT}/dependencies/multicluster-local"
WORK_DIR=$(mktemp -d)
export REPO_ROOT MC_DIR WORK_DIR

# shellcheck disable=SC1091
. "${ROOT}/scripts/helpers/multicluster-common.sh"
# shellcheck disable=SC1091
. "${ROOT}/scripts/helpers/multicluster-wiring.sh"

KC_LOG=${WORK_DIR}/kc.log
KC_RESOURCES=""
KC_APPLY_FAILS=0
KC_APPLY_COUNT=0
KC_NAMESPACES=""
KC_HUB_QUEUES=""
KC_SPOKE_QUEUES=""
KC_SPOKE_QUEUE_MISSES=0
KC_SPOKE_QUEUE_NEVER=0
KC_API_FAIL=0
: >"${KC_LOG}"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

kc() {
    local cmdline="$*"
    printf '%s\n' "${cmdline}" >>"${KC_LOG}"
    case "${cmdline}" in
        *api-resources*)
            if [ "${KC_API_FAIL}" -eq 1 ]; then
                echo "api-resources failed" >&2
                return 1
            fi
            printf '%s\n' "${KC_RESOURCES}"
            return 0
            ;;
        *"apply -k "*)
            KC_APPLY_COUNT=$((KC_APPLY_COUNT + 1))
            if [ "${KC_APPLY_COUNT}" -le "${KC_APPLY_FAILS}" ]; then
                echo "apply failed" >&2
                return 1
            fi
            return 0
            ;;
        *"get namespace "*)
            local ns
            ns=${cmdline##*get namespace }
            case " ${KC_NAMESPACES} " in
                *" ${ns} "*) return 0 ;;
                *) return 1 ;;
            esac
            ;;
        *"get localqueue pipelines-queue -n "*)
            local ns
            ns=${cmdline##*get localqueue pipelines-queue -n }
            if [[ "${cmdline}" == "${WORK_DIR}/hub "* ]]; then
                case " ${KC_HUB_QUEUES} " in
                    *" ${ns} "*) return 0 ;;
                    *) return 1 ;;
                esac
            fi
            if [ "${KC_SPOKE_QUEUE_NEVER}" -eq 1 ]; then
                return 1
            fi
            case " ${KC_SPOKE_QUEUES} " in
                *" ${ns} "*) return 0 ;;
            esac
            if [ "${KC_SPOKE_QUEUE_MISSES}" -gt 0 ]; then
                KC_SPOKE_QUEUE_MISSES=$((KC_SPOKE_QUEUE_MISSES - 1))
                return 1
            fi
            return 0
            ;;
        *"apply -f -"*)
            cat >"${WORK_DIR}/last-apply.yaml"
            return 0
            ;;
        *)
            return 0
            ;;
    esac
}

reset_kc() {
    : >"${KC_LOG}"
    KC_RESOURCES=""
    KC_APPLY_FAILS=0
    KC_APPLY_COUNT=0
    KC_NAMESPACES=""
    KC_HUB_QUEUES=""
    KC_SPOKE_QUEUES=""
    KC_SPOKE_QUEUE_MISSES=0
    KC_SPOKE_QUEUE_NEVER=0
    KC_API_FAIL=0
    rm -f "${WORK_DIR}/last-apply.yaml"
}

reset_kc
if ! apply_spoke_ci_admission_policies "${WORK_DIR}/spoke.kubeconfig"; then
    fail "missing MutatingAdmissionPolicy API should skip, not fail"
fi
if [ "${KC_APPLY_COUNT}" -ne 0 ]; then
    fail "missing API still applied policies"
fi

reset_kc
KC_API_FAIL=1
KC_RESOURCES="mutatingadmissionpolicies.admissionregistration.k8s.io"
if ! apply_spoke_ci_admission_policies "${WORK_DIR}/spoke.kubeconfig"; then
    fail "kubectl api-resources failure should skip, not fail the spoke install"
fi
if [ "${KC_APPLY_COUNT}" -ne 0 ]; then
    fail "kubectl api-resources failure still applied policies"
fi

reset_kc
KC_RESOURCES="mutatingadmissionpolicies.admissionregistration.k8s.io"
RETRY_COUNT=3
RETRY_SLEEP=0
KC_APPLY_FAILS=2
apply_spoke_ci_admission_policies "${WORK_DIR}/spoke.kubeconfig" || fail "apply should succeed on the third attempt"
if [ "${KC_APPLY_COUNT}" -ne 3 ]; then
    fail "expected 3 apply attempts, got ${KC_APPLY_COUNT}"
fi

reset_kc
KC_RESOURCES="mutatingadmissionpolicies.admissionregistration.k8s.io"
RETRY_COUNT=2
RETRY_SLEEP=0
KC_APPLY_FAILS=5
if apply_spoke_ci_admission_policies "${WORK_DIR}/spoke.kubeconfig"; then
    fail "exhausted apply retries should fail"
fi

reset_kc
apply_spoke_multikueue_workload_bindings "${WORK_DIR}/spoke.kubeconfig"
if [ -f "${WORK_DIR}/last-apply.yaml" ]; then
    fail "absent dispatch namespaces must not be bound"
fi

reset_kc
KC_NAMESPACES="default-tenant"
apply_spoke_multikueue_workload_bindings "${WORK_DIR}/spoke.kubeconfig"
grep -q 'namespace: default-tenant' "${WORK_DIR}/last-apply.yaml" || fail "binding was not rendered for default-tenant"
if grep -q 'namespace: multikueue-smoke' "${KC_LOG}" && grep -q 'apply -f -' "${KC_LOG}"; then
    # smoke namespace was not listed as present; the only apply is default-tenant.
    true
fi
apply_count=$(grep -c 'apply -f -' "${KC_LOG}" || true)
if [ "${apply_count}" -ne 1 ]; then
    fail "expected one RoleBinding apply, got ${apply_count}"
fi

reset_kc
(
    wait_synced_tenants_and_bind_multikueue_workload "${WORK_DIR}/hub" spoke-1
)
if [ -f "${WORK_DIR}/last-apply.yaml" ]; then
    fail "no eligible hub queues should still not invent a tenant binding when namespaces are absent"
fi

reset_kc
KC_HUB_QUEUES="default-tenant"
KC_SPOKE_QUEUE_NEVER=1
TENANT_SYNC_SPOKE_WAIT_SECONDS=0
TENANT_SYNC_SPOKE_POLL_SECONDS=0
set +e
(
    wait_synced_tenants_and_bind_multikueue_workload "${WORK_DIR}/hub" spoke-1
)
status=$?
set -e
if [ "${status}" -eq 0 ]; then
    fail "spoke queue timeout should fail"
fi

reset_kc
KC_HUB_QUEUES="default-tenant"
KC_SPOKE_QUEUE_MISSES=1
KC_NAMESPACES="default-tenant"
TENANT_SYNC_SPOKE_WAIT_SECONDS=5
TENANT_SYNC_SPOKE_POLL_SECONDS=0
wait_synced_tenants_and_bind_multikueue_workload "${WORK_DIR}/hub" spoke-1
grep -q 'namespace: default-tenant' "${WORK_DIR}/last-apply.yaml" || fail "delayed spoke queue was not bound"

reset_kc
KC_HUB_QUEUES="default-tenant"
KC_SPOKE_QUEUES="default-tenant"
KC_NAMESPACES="default-tenant"
TENANT_SYNC_SPOKE_WAIT_SECONDS=5
TENANT_SYNC_SPOKE_POLL_SECONDS=0
wait_synced_tenants_and_bind_multikueue_workload "${WORK_DIR}/hub" spoke-1
grep -q 'namespace: default-tenant' "${WORK_DIR}/last-apply.yaml" || fail "synced tenant was not bound"

# Discovery ClusterRole may read TaskRuns. The workload ClusterRole must not
# grant TaskRun writes. Checked from the manifests the helpers apply.
discovery=$(awk '
    $0 ~ /^kind: ClusterRole$/ { role=1; next }
    role && $0 ~ /^  name: multikueue-sa-discovery$/ { grab=1; next }
    grab && $0 ~ /^---$/ { exit }
    grab { print }
' "${MC_DIR}/rbac/multikueue-sa.yaml")
taskrun_verbs=$(printf '%s\n' "${discovery}" | awk '
    /resources:.*taskruns/ { grab=1; next }
    grab && /verbs:/ { print; exit }
')
[ -n "${taskrun_verbs}" ] || fail "discovery role has no TaskRun verb list"
for verb in create update patch delete; do
    if printf '%s\n' "${taskrun_verbs}" | grep -q "\"${verb}\""; then
        fail "discovery TaskRun rule allows ${verb}: ${taskrun_verbs}"
    fi
done
for verb in get list watch; do
    printf '%s\n' "${taskrun_verbs}" | grep -q "\"${verb}\"" || fail "discovery TaskRun rule dropped ${verb}: ${taskrun_verbs}"
done
workload=$(awk '
    $0 ~ /^  name: multikueue-sa-workload$/ { grab=1; next }
    grab && $0 ~ /^---$/ { exit }
    grab { print }
' "${MC_DIR}/rbac/multikueue-sa.yaml")
if printf '%s\n' "${workload}" | grep -q 'taskruns'; then
    fail "workload role grants TaskRun access; writes must stay off that role"
fi

# Read by the sourced helpers. Expanded here so unused-variable lint sees them.
: "${RETRY_COUNT}" "${RETRY_SLEEP}" "${TENANT_SYNC_SPOKE_WAIT_SECONDS}" "${TENANT_SYNC_SPOKE_POLL_SECONDS}"

echo "multicluster-wiring_test: ok"
