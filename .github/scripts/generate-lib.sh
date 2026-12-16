#!/bin/bash
# Shared helper for the scripts that regenerate committed files.
#
# Source it with the repository root the caller already resolved:
#   source "${REPO_ROOT}/.github/scripts/generate-lib.sh"

# generate_to runs a command and replaces dest only once it has succeeded and
# produced output. Redirecting into dest directly opens it before the command
# runs, so a missing tool, a failure, or a filter that matches nothing left an
# empty file in the tree rather than the previous contents.
#
# Usage:
#   generate_to DEST COMMAND [ARG...]
generate_to() {
  local dest=$1
  shift
  local tmp
  tmp="$(mktemp)"
  if ! "$@" >"${tmp}"; then
    rm -f "${tmp}"
    echo "❌ failed to generate ${dest} from: $*" >&2
    return 1
  fi
  if [[ ! -s "${tmp}" ]]; then
    rm -f "${tmp}"
    echo "❌ refusing to write empty ${dest}, no output from: $*" >&2
    return 1
  fi
  mv "${tmp}" "${dest}"
}
