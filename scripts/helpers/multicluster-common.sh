#!/usr/bin/env bash
# Shared helpers for Kind MultiKueue local bootstrap scripts.
# Sourced by deploy-multicluster-local.sh, deploy-spoke-local.sh, and
# deploy-local.sh (image load into Kind). Not executed directly.
#
# Expects SCRIPT_DIR / REPO_ROOT / MC_DIR to be set by the caller when needed.

need_cmd() {
    command -v "$1" >/dev/null 2>&1 || { echo "ERROR: '$1' is required but was not found on PATH" >&2; exit 1; }
}

resolve_container_tool() {
    if [ -n "${CONTAINER_TOOL:-}" ]; then
        echo "${CONTAINER_TOOL}"
        return
    fi
    if command -v docker >/dev/null 2>&1; then
        echo docker
        return
    fi
    if command -v podman >/dev/null 2>&1; then
        echo podman
        return
    fi
    echo ""
}

# Prefer real Docker; if `docker` is a Podman shim, report podman.
# Do not export KIND_EXPERIMENTAL_PROVIDER here: callers invoke this via
# command substitution ($(...)), so exports would be discarded. Same as
# deploy-local.sh — set KIND_EXPERIMENTAL_PROVIDER=podman in the caller
# environment (docs / CI) when using Podman with Kind.
normalize_container_tool() {
    local tool=$1
    if [ "${tool}" = "docker" ] \
        && docker info 2>/dev/null | grep -qi podman; then
        tool=podman
    fi
    printf '%s\n' "${tool}"
}

# Load a local image into a Kind cluster. Podman: save archive then
# `kind load image-archive` (kind load docker-image does not see Podman
# storage). Docker: `kind load docker-image`.
# Usage: load_image_into_kind <cluster> <image> <docker|podman>
load_image_into_kind() {
    local cluster=$1
    local image=$2
    local tool=$3

    echo "Loading image '${image}' into Kind cluster '${cluster}'..."
    if [ "${tool}" = "podman" ]; then
        local archive
        # Template must end in XXXXXX (BSD/macOS mktemp); no .tar suffix.
        archive=$(mktemp "${TMPDIR:-/tmp}/konflux-operator-XXXXXX")
        "${tool}" save --format docker-archive -o "${archive}" "${image}"
        kind load image-archive "${archive}" --name "${cluster}"
        rm -f "${archive}"
    else
        kind load docker-image "${image}" --name "${cluster}"
    fi
}

# Decode base64 to stdout. Streams without $(...) so trailing newlines in the
# decoded bytes are preserved (needed for cosign.password exact compare/copy).
decode_b64() {
    local data=$1
    # Linux: base64 -d; macOS: base64 -D (and some Linux builds accept -D).
    if ( set -o pipefail; printf '%s' "${data}" | base64 -d 2>/dev/null ); then
        return 0
    fi
    ( set -o pipefail; printf '%s' "${data}" | base64 -D )
}

kc() {
    local kubeconfig=$1
    shift
    kubectl --kubeconfig "${kubeconfig}" "$@"
}

# Wait until each Deployment's current rollout is complete (new ReplicaSet ready).
# Prefer this over condition=Available after rollout restart: Available can stay
# true on old pods while the new revision is still rolling out.
wait_deployments_available() {
    local kubeconfig=$1
    local namespace=$2
    shift 2
    local deploy
    for deploy in "$@"; do
        kc "${kubeconfig}" rollout status "deployment/${deploy}" \
            -n "${namespace}" --timeout=10m
    done
}

# Render a template file replacing __KEY__ placeholders.
# Usage: mc_render /path/to/file.in KEY=value OTHER=value
# Writes rendered content to stdout. Uses Bash ${//} substitution so secret
# values (e.g. SA tokens) never appear on a child process argv (CWE-214).
mc_render() {
    local template=$1
    shift
    [ -f "${template}" ] || { echo "ERROR: Template not found: ${template}" >&2; exit 1; }

    local content pair key value placeholder
    content=$(cat "${template}")
    for pair in "$@"; do
        key=${pair%%=*}
        value=${pair#*=}
        # Strip newlines only; do not spawn sed with the value on argv.
        value=${value//$'\n'/}
        placeholder="__${key}__"
        content="${content//"${placeholder}"/"${value}"}"
    done
    printf '%s\n' "${content}"
}

# Stage timing for deploy-multicluster-local.sh (wall clock).
# Usage: mc_stage_start "hub"; ...; mc_stage_end "hub"
# Accumulates into MC_STAGE_TIMINGS (name|seconds) for mc_print_stage_timings.
MC_STAGE_TIMINGS=()
MC_STAGE_START=0
MC_STAGE_NAME=""

mc_format_duration() {
    local secs=$1
    local mins=$((secs / 60))
    local rem=$((secs % 60))
    if [ "${mins}" -gt 0 ]; then
        printf '%dm%02ds' "${mins}" "${rem}"
    else
        printf '%ds' "${secs}"
    fi
}

mc_stage_start() {
    MC_STAGE_NAME=$1
    MC_STAGE_START=$(date +%s)
}

mc_stage_end() {
    local name=${1:-${MC_STAGE_NAME}}
    local elapsed=$(( $(date +%s) - MC_STAGE_START ))
    MC_STAGE_TIMINGS+=("${name}|${elapsed}")
    echo "  [${name}] $(mc_format_duration "${elapsed}")"
}

mc_print_stage_timings() {
    local total=${1:-}
    local entry name secs
    echo "Timing summary:"
    for entry in "${MC_STAGE_TIMINGS[@]}"; do
        name=${entry%%|*}
        secs=${entry#*|}
        printf '  %-28s %s\n' "${name}" "$(mc_format_duration "${secs}")"
    done
    if [ -n "${total}" ]; then
        printf '  %-28s %s\n' "total" "$(mc_format_duration "${total}")"
    fi
}

# shellcheck source-path=SCRIPTDIR
# shellcheck disable=SC1091 source=ensure-linux-inotify-limits.sh
. "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/ensure-linux-inotify-limits.sh"
