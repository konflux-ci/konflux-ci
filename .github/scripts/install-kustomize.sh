#!/usr/bin/env bash
# Install the kustomize version from operator/.kustomize-version for later
# steps of a GitHub Actions job. It's downloaded into $RUNNER_TEMP/kustomize,
# and GITHUB_PATH puts that directory ahead of the runner's own
# /usr/local/bin/kustomize.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
version="$(tr -d ' \r\n' < "${REPO_ROOT}/operator/.kustomize-version")"
version="v${version#v}"
mkdir -p "${RUNNER_TEMP}/kustomize"
curl -fsSL "https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize/${version}/kustomize_${version}_linux_amd64.tar.gz" \
  | tar -xz -C "${RUNNER_TEMP}/kustomize" kustomize
echo "${RUNNER_TEMP}/kustomize" >> "${GITHUB_PATH}"
