#!/usr/bin/env bash
# Decide whether the Kind MultiKueue job may use repository secrets.
#
# pull_request: conformance only when head.repo.full_name is this repository.
# A fork, a deleted head repo, or missing metadata stays smoke-only.
# merge_group and any other event: always smoke-only. head_ref names only the
# latest PR in the group, so a same-repo PR number there does not prove every
# included PR is trusted. An earlier fork PR would otherwise run with secrets.
#
# Requires EVENT_NAME, REPOSITORY, GITHUB_EVENT_PATH, and GITHUB_OUTPUT.
set -euo pipefail

if [[ "${EVENT_NAME}" != "pull_request" ]]; then
    echo "run_conformance=false" >>"${GITHUB_OUTPUT}"
    echo "::notice title=Unverified Multicluster event::Smoke only (no secrets). Conformance secrets require a same-repository pull_request."
    exit 0
fi

head_repo="$(jq -r '.pull_request.head.repo.full_name // ""' "${GITHUB_EVENT_PATH}")"
if [[ "${head_repo}" != "${REPOSITORY}" ]]; then
    echo "run_conformance=false" >>"${GITHUB_OUTPUT}"
    echo "::notice title=Untrusted pull_request::Smoke only (no secrets). Head repo is ${head_repo:-missing}; want ${REPOSITORY}."
    exit 0
fi
echo "run_conformance=true" >>"${GITHUB_OUTPUT}"
