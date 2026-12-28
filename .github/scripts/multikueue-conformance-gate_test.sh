#!/usr/bin/env bash
# Fixture checks for multikueue-conformance-gate.sh.
set -euo pipefail

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
GATE="${ROOT}/.github/scripts/multikueue-conformance-gate.sh"
WORKFLOW="${ROOT}/.github/workflows/operator-multikueue-kind-smoke.yaml"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

run_gate() {
    local event_json=$1
    local event_name=$2
    local out status
    out=$(mktemp)
    # No token: the gate must not call the API. A failed lookup must not enable secrets.
    set +e
    GITHUB_OUTPUT="${out}" \
        EVENT_NAME="${event_name}" \
        REPOSITORY="konflux-ci/konflux-ci" \
        GITHUB_EVENT_PATH="${event_json}" \
        bash "${GATE}" >/dev/null
    status=$?
    set -e
    if [ "${status}" -ne 0 ]; then
        echo "exit=${status}"
    fi
    if [ -f "${out}" ]; then
        cat "${out}"
    fi
    rm -f "${out}"
}

assert_false() {
    local name=$1
    local got=$2
    printf '%s\n' "${got}" | grep -qx 'run_conformance=false' || fail "${name} enabled secrets: ${got}"
    printf '%s\n' "${got}" | grep -q 'run_conformance=true' && fail "${name} also wrote true: ${got}"
    return 0
}

# head_ref names only the latest PR. An earlier fork PR in that group is invisible.
mixed=$(mktemp)
printf '%s\n' '{"merge_group":{"head_ref":"gh-readonly-queue/main/pr-1-fork/pr-2-abc"}}' >"${mixed}"
assert_false "merge group named for a later same-repo PR" "$(run_gate "${mixed}" merge_group)"
rm -f "${mixed}"

empty=$(mktemp)
printf '%s\n' '{}' >"${empty}"
assert_false "merge_group with no head_ref" "$(run_gate "${empty}" merge_group)"
rm -f "${empty}"

missing_event=$(mktemp)
: >"${missing_event}"
got=$(run_gate "${missing_event}" merge_group)
assert_false "merge_group with an empty event file" "${got}"
printf '%s\n' "${got}" | grep -q '^exit=' && fail "merge_group should not depend on event JSON: ${got}"
rm -f "${missing_event}"

same=$(mktemp)
printf '%s\n' '{"pull_request":{"head":{"repo":{"full_name":"konflux-ci/konflux-ci"}}}}' >"${same}"
got=$(run_gate "${same}" pull_request)
printf '%s\n' "${got}" | grep -qx 'run_conformance=true' || fail "same-repo PR stayed smoke-only: ${got}"
rm -f "${same}"

fork=$(mktemp)
printf '%s\n' '{"pull_request":{"head":{"repo":{"full_name":"someone/konflux-ci"}}}}' >"${fork}"
assert_false "fork PR" "$(run_gate "${fork}" pull_request)"
rm -f "${fork}"

absent=$(mktemp)
printf '%s\n' '{"pull_request":{"head":{}}}' >"${absent}"
assert_false "pull_request with no head repo" "$(run_gate "${absent}" pull_request)"
rm -f "${absent}"

null_repo=$(mktemp)
printf '%s\n' '{"pull_request":{"head":{"repo":null}}}' >"${null_repo}"
assert_false "pull_request with null head repo" "$(run_gate "${null_repo}" pull_request)"
rm -f "${null_repo}"

bad=$(mktemp)
printf '%s\n' 'not-json' >"${bad}"
got=$(run_gate "${bad}" pull_request)
printf '%s\n' "${got}" | grep -q '^exit=' || fail "malformed pull_request event should fail closed: ${got}"
printf '%s\n' "${got}" | grep -q 'run_conformance=true' && fail "malformed event enabled secrets: ${got}"
rm -f "${bad}"

other=$(mktemp)
printf '%s\n' '{"pull_request":{"head":{"repo":{"full_name":"konflux-ci/konflux-ci"}}}}' >"${other}"
assert_false "non-pull_request event even when the payload names this repo" "$(run_gate "${other}" workflow_dispatch)"
rm -f "${other}"

# A change confined to a result-reader package must schedule this workflow.
for path in \
    'test/go-tests/pkg/clients/proxyaae/**' \
    'test/go-tests/pkg/clients/tektonresults/**' \
    'test/go-tests/pkg/utils/build/**'
do
    grep -F -q "${path}" "${WORKFLOW}" || fail "workflow changed-files missing ${path}"
done

echo "multikueue-conformance-gate_test: ok"
