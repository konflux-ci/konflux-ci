#!/usr/bin/env bash
# extract-payload.sh - Extract version, image_tag, and git_ref from workflow event
#
# This script extracts release information from either:
# - repository_dispatch event (automated from Konflux): reads from github.event.client_payload
# - workflow_dispatch event (manual): reads from workflow inputs
#
# Outputs to stdout in format: key=value (one per line)
# Outputs to GITHUB_OUTPUT if GITHUB_OUTPUT is set

set -euo pipefail

EVENT_NAME="${1:-}"
VERSION_INPUT="${2:-}"
IMAGE_TAG_INPUT="${3:-}"
GIT_REF_INPUT="${4:-}"
VERSION_PAYLOAD="${5:-}"
IMAGE_TAG_PAYLOAD="${6:-}"
GIT_REF_PAYLOAD="${7:-}"

if [ -z "${EVENT_NAME}" ]; then
  echo "Usage: extract-payload.sh <event_name> [version_input] [image_tag_input] [git_ref_input] [version_payload] [image_tag_payload] [git_ref_payload]"
  exit 1
fi

if [ "${EVENT_NAME}" == "repository_dispatch" ]; then
  # Extract from repository_dispatch payload (automated from Konflux)
  VERSION="${VERSION_PAYLOAD}"
  IMAGE_TAG="${IMAGE_TAG_PAYLOAD}"
  GIT_REF="${GIT_REF_PAYLOAD}"
  SOURCE="repository_dispatch (Konflux)"
else
  # Extract from workflow_dispatch inputs (manual)
  VERSION="${VERSION_INPUT}"
  IMAGE_TAG="${IMAGE_TAG_INPUT}"
  GIT_REF="${GIT_REF_INPUT}"
  SOURCE="workflow_dispatch (manual)"
fi

# Validate required inputs
if [ -z "${VERSION}" ]; then
  echo "Error: version is required but not provided" >&2
  exit 1
fi
if [ -z "${GIT_REF}" ]; then
  echo "Error: git_ref is required but not provided" >&2
  exit 1
fi
if [ -z "${IMAGE_TAG}" ]; then
  echo "Error: image_tag is required but not provided" >&2
  exit 1
fi

# GITHUB_OUTPUT is parsed as newline-delimited key=value records, so reject
# newlines and other control characters before writing anything.
validate_single_line() {
  local name="$1" value="$2"
  local LC_ALL=C

  if [[ "${value}" =~ [[:cntrl:]] ]]; then
    printf 'Error: %s must be a single line without control characters: %q\n' \
      "${name}" "${value}" >&2
    exit 1
  fi
}

# Character allowlist, the layer above the control-character check. These values
# originate outside this workflow, a git tag name through the Release CR
# annotation or a workflow_dispatch input, and a git ref may legally contain
# $(), backticks, ';', '|', '&' and quotes, while a repository_dispatch
# client_payload is not bound by git ref rules at all. Callers bind them to env
# vars rather than interpolating them into a run: block, and this rejects the
# shell metacharacters and a leading '-', which git and gh would read as an
# option. Control characters keep their own check above so that case keeps its
# own message.
validate_field() {
  local name="$1" value="$2" pattern="$3"

  if (( ${#value} > 256 )); then
    echo "Error: ${name} is too long (${#value} characters, max 256)" >&2
    exit 1
  fi
  if [[ ! "${value}" =~ ${pattern} ]]; then
    echo "Error: ${name} contains disallowed characters: '${value}'" >&2
    echo "       Expected pattern: ${pattern}" >&2
    exit 1
  fi
}

validate_single_line version "${VERSION}"
validate_single_line image_tag "${IMAGE_TAG}"
validate_single_line git_ref "${GIT_REF}"

# Tags/branches/SHAs: must start alphanumeric; '.', '_', '-', '/' allowed after.
validate_field "version" "${VERSION}" '^[A-Za-z0-9][A-Za-z0-9._/+-]*$'
validate_field "git_ref" "${GIT_REF}" '^[A-Za-z0-9][A-Za-z0-9._/-]*$'
# OCI tag grammar: [A-Za-z0-9_][A-Za-z0-9._-]{0,127}
validate_field "image_tag" "${IMAGE_TAG}" '^[A-Za-z0-9_][A-Za-z0-9._-]*$'

echo "All required inputs validated:" >&2
echo "  version: ${VERSION}" >&2
echo "  git_ref: ${GIT_REF}" >&2
echo "  image_tag: ${IMAGE_TAG}" >&2

# Output values
echo "version=${VERSION}"
echo "image_tag=${IMAGE_TAG}"
echo "git_ref=${GIT_REF}"
echo "source=${SOURCE}"

# Also output to GITHUB_OUTPUT if set
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  {
    echo "version=${VERSION}"
    echo "image_tag=${IMAGE_TAG}"
    echo "git_ref=${GIT_REF}"
    echo "source=${SOURCE}"
  } >> "${GITHUB_OUTPUT}"
fi
