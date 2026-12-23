#!/usr/bin/env bash
# Audit all GitHub Actions workflows in the repository with zizmor.
#
# Usage:
#   run-zizmor.sh [REPO_ROOT]
#
# Requires: curl and tar on PATH.
set -euo pipefail

# renovate: datasource=github-releases depName=zizmorcore/zizmor
ZIZMOR_VERSION="1.33.1"

REPO_ROOT="${1:-${GITHUB_WORKSPACE:-$(git rev-parse --show-toplevel)}}"
REPO_ROOT="$(cd "${REPO_ROOT}" && pwd)"
cd "${REPO_ROOT}"

echo "Auditing all workflows with zizmor ${ZIZMOR_VERSION}:"

# Install the published release rather than the PyPI wheel, so the version
# Renovate bumps above is the version that runs. zizmor ships a static binary,
# which also drops the Python toolchain from this job. The workflow runs on
# ubuntu-latest, so the x86_64 Linux build is the only one needed.
ZIZMOR_DIR="$(mktemp -d)"
trap 'rm -rf "${ZIZMOR_DIR}"' EXIT
ZIZMOR_ARCHIVE="zizmor-x86_64-unknown-linux-gnu.tar.gz"
ZIZMOR_URL="https://github.com/zizmorcore/zizmor/releases/download/v${ZIZMOR_VERSION}/${ZIZMOR_ARCHIVE}"

echo "Installing zizmor ${ZIZMOR_VERSION} from ${ZIZMOR_URL}"
curl -sSfL "${ZIZMOR_URL}" -o "${ZIZMOR_DIR}/${ZIZMOR_ARCHIVE}"
tar -xzf "${ZIZMOR_DIR}/${ZIZMOR_ARCHIVE}" -C "${ZIZMOR_DIR}"
ZIZMOR="${ZIZMOR_DIR}/zizmor"

# --offline keeps the audit reproducible and token free. The online audits query
# the GitHub API, which would make the result depend on repository state rather
# than on the diff under review.
#
# --min-confidence medium is what keeps this gate worth having. The injection
# class this was added for is reported at high confidence, while the low
# confidence audits fire on things like a checkout step that was already in the
# file, which would fail changes that have nothing to do with the finding.
# Lower the floor once the backlog of those is cleared.
#
# --format github turns findings into annotations on the diff, so a reviewer
# sees them on the changed line instead of in the job log.
"${ZIZMOR}" --offline --no-progress --min-confidence medium --format github -- .github/workflows/

echo "=== zizmor found no issues in the workflows ==="
