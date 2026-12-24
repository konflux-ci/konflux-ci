#!/usr/bin/env bash
# MultiKueue wiring helpers for Kind hub+spoke bootstrap.
# Sourced from scripts/helpers/ after multicluster-common.sh.
#
# Requires: REPO_ROOT, MC_DIR, WORK_DIR, and helpers from multicluster-common.sh.

spoke_name() {
    echo "${SPOKE_CLUSTER_PREFIX}-$1"
}

kubeconfig_path() {
    echo "${WORK_DIR}/$1.kubeconfig"
}

export_kind_kubeconfig() {
    local cluster=$1
    local out out_tmp
    out="$(kubeconfig_path "${cluster}")"
    # Write via mktemp + mv so a pre-existing symlink at $out is replaced, not
    # followed (CWE-59). Same pattern as create_spoke_multikueue_identity.
    out_tmp=$(mktemp "${WORK_DIR}/${cluster}.kubeconfig.XXXXXX")
    umask 077
    kind get kubeconfig --name "${cluster}" >"${out_tmp}"
    chmod 600 "${out_tmp}"
    mv -f "${out_tmp}" "${out}"
    printf '%s\n' "${out}"
}

# Merge hub+spoke Kind contexts into one kubeconfig for tools that load the
# default client config (Go smoke, bare kubectl --context). Per-cluster files
# stay private under WORK_DIR (CWE-59); this merged file is also written via
# mktemp+mv. Missing clusters are skipped (partial deploy / diagnostics).
# Usage: write_merged_kind_kubeconfig <dest> <cluster> [<cluster>...]
write_merged_kind_kubeconfig() {
    local dest=$1
    shift
    local tmp cluster existing
    # Snapshot cluster names first. Do not use `kind get clusters | grep -q`:
    # under `set -o pipefail`, grep -q can SIGPIPE kind after the first match
    # and make an existing cluster look missing (hub dropped from the merge).
    existing=$(kind get clusters 2>/dev/null || true)
    tmp=$(mktemp "${TMPDIR:-/tmp}/konflux-merged-kubeconfig.XXXXXX")
    umask 077
    : >"${tmp}"
    for cluster in "$@"; do
        if printf '%s\n' "${existing}" | grep -qx "${cluster}"; then
            kind export kubeconfig --name "${cluster}" --kubeconfig "${tmp}"
        fi
    done
    chmod 600 "${tmp}"
    mv -f "${tmp}" "${dest}"
    printf '%s\n' "${dest}"
}

# Hub MulticlusterProxyAAE mounts proxy-server-tls (OpenShift service-CA).
# On Kind, mint a self-signed secret instead.
ensure_proxy_server_tls_secret() {
    local kubeconfig=$1
    local ns=tekton-pipelines
    local waited=0

    until kc "${kubeconfig}" get namespace "${ns}" >/dev/null 2>&1; do
        if [ "${waited}" -ge 180 ]; then
            echo "ERROR: Namespace ${ns} was not created before proxy TLS setup" >&2
            exit 1
        fi
        sleep 2
        waited=$((waited + 2))
    done

    if kc "${kubeconfig}" get secret proxy-server-tls -n "${ns}" >/dev/null 2>&1; then
        return 0
    fi

    need_cmd openssl
    local tmp
    tmp=$(mktemp -d "${TMPDIR:-/tmp}/proxy-aae-tls.XXXXXX")
    openssl req -x509 -nodes -newkey rsa:2048 -days 365 \
        -keyout "${tmp}/tls.key" -out "${tmp}/tls.crt" \
        -subj "/CN=proxy-aae.${ns}.svc" >/dev/null 2>&1
    kc "${kubeconfig}" create secret tls proxy-server-tls \
        -n "${ns}" \
        --cert="${tmp}/tls.crt" \
        --key="${tmp}/tls.key"
    rm -rf "${tmp}"
}

# Deployment Available / Endpoints with addresses is not enough: the Service can
# have backends while mdeployment.kb.io still refuses connections (CI flake after
# #10727). Wait for caBundle + endpoints, then prove the webhook accepts a
# server-side dry-run Deployment create. Each of the three phases uses the same
# timeout budget (default 120s), so worst case is ~3x that before callers proceed.
wait_kueue_webhook_ready() {
    local kubeconfig=$1
    local timeout=${2:-120}
    local waited=0
    local ca endpoints probe_out probe_ret

    echo "Waiting for Kueue webhook CA bundle..."
    until ca=$(kc "${kubeconfig}" get mutatingwebhookconfiguration \
            kueue-mutating-webhook-configuration \
            -o jsonpath='{.webhooks[0].clientConfig.caBundle}' 2>/dev/null) \
        && [ -n "${ca}" ]; do
        if [ "${waited}" -ge "${timeout}" ]; then
            echo "ERROR: Kueue webhook CA bundle not ready after ${timeout}s" >&2
            exit 1
        fi
        sleep 2
        waited=$((waited + 2))
    done

    echo "Waiting for Kueue webhook endpoints..."
    waited=0
    until endpoints=$(kc "${kubeconfig}" get endpoints kueue-webhook-service \
            -n kueue-system -o jsonpath='{.subsets[0].addresses}' 2>/dev/null) \
        && [ -n "${endpoints}" ]; do
        if [ "${waited}" -ge "${timeout}" ]; then
            echo "ERROR: Kueue webhook endpoints not ready after ${timeout}s" >&2
            exit 1
        fi
        sleep 2
        waited=$((waited + 2))
    done

    # Endpoints can exist before the HTTPS listener accepts traffic. Probe the
    # same mdeployment.kb.io path Tekton Operator apply will hit (dry-run only).
    # Image is a placeholder name only: --dry-run=server never pulls it.
    echo "Waiting for Kueue mdeployment.kb.io webhook to accept traffic..."
    waited=0
    while true; do
        probe_ret=0
        probe_out=$(kc "${kubeconfig}" create deployment kueue-webhook-probe \
            --image=example.com/kueue-webhook-probe:unused \
            --dry-run=server -n default 2>&1) || probe_ret=$?
        if [ "${probe_ret}" -eq 0 ]; then
            break
        fi
        case "${probe_out}" in
            *mdeployment.kb.io*|*kueue-webhook-service*)
                if [ "${waited}" -ge "${timeout}" ]; then
                    printf '%s\n' "${probe_out}" >&2
                    echo "ERROR: Kueue Deployment mutating webhook not ready after ${timeout}s" >&2
                    exit 1
                fi
                sleep 2
                waited=$((waited + 2))
                ;;
            *)
                printf '%s\n' "${probe_out}" >&2
                echo "ERROR: Kueue webhook probe failed with unexpected error" >&2
                exit 1
                ;;
        esac
    done
}

install_kueue() {
    local kubeconfig=$1
    echo "Installing Kueue (PipelineRun MultiKueue adapter)..."
    kustomize build "${REPO_ROOT}/dependencies/kueue" \
        | kc "${kubeconfig}" apply --server-side --force-conflicts -f -
    wait_deployments_available "${kubeconfig}" kueue-system kueue-controller-manager
    wait_kueue_webhook_ready "${kubeconfig}"
}

# Apply Tekton Operator manifests, retrying transient Kueue webhook refusals.
# kubectl apply -k is idempotent for objects that already landed on a partial try.
apply_tekton_operator_with_webhook_retry() {
    local kubeconfig=$1
    local attempts=${2:-12}
    local sleep_s=${3:-5}
    local i=1
    local ret err

    while [ "${i}" -le "${attempts}" ]; do
        ret=0
        err=$(kc "${kubeconfig}" apply -k "${REPO_ROOT}/dependencies/tekton-operator" 2>&1) || ret=$?
        if [ "${ret}" -eq 0 ]; then
            printf '%s\n' "${err}"
            return 0
        fi
        case "${err}" in
            *mdeployment.kb.io*|*kueue-webhook-service*)
                printf '%s\n' "${err}" >&2
                echo "Tekton Operator apply hit Kueue webhook (attempt ${i}/${attempts}); retrying in ${sleep_s}s..." >&2
                sleep "${sleep_s}"
                ;;
            *)
                printf '%s\n' "${err}" >&2
                return "${ret}"
                ;;
        esac
        i=$((i + 1))
    done
    printf '%s\n' "${err}" >&2
    echo "ERROR: Tekton Operator apply failed after ${attempts} attempts (Kueue webhook)" >&2
    return 1
}

# Spoke-only Tekton install. Uses the same dependencies/tekton-* kustomize roots
# as deploy-deps for pins, but cannot call deploy-deps (hub-oriented). Parallel
# waits/overlays here are intentional; keep pins single-sourced under dependencies/.
install_tekton_on_spoke() {
    local kubeconfig=$1

    echo "Installing Tekton Operator on spoke..."
    apply_tekton_operator_with_webhook_retry "${kubeconfig}"
    kc "${kubeconfig}" wait --for=condition=Ready \
        -l app=tekton-operator -n tekton-operator pod --timeout=10m

    local waited=0
    until kc "${kubeconfig}" get tektonconfig config >/dev/null 2>&1; do
        if [ "${waited}" -ge 360 ]; then
            echo "ERROR: TektonConfig/config was not created within 360s" >&2
            exit 1
        fi
        sleep 5
        waited=$((waited + 5))
    done

    # Match deploy-deps: wait for the initial TektonConfig Ready (and thus
    # tekton-pipelines NS) before applying overlays that target that namespace.
    echo "Waiting for initial TektonConfig Ready on spoke..."
    kc "${kubeconfig}" wait --for=condition=Ready tektonconfig/config --timeout=10m
    waited=0
    until kc "${kubeconfig}" get namespace tekton-pipelines >/dev/null 2>&1; do
        if [ "${waited}" -ge 120 ]; then
            echo "ERROR: Namespace tekton-pipelines was not created within 120s" >&2
            exit 1
        fi
        sleep 2
        waited=$((waited + 2))
    done

    echo "Applying TektonConfig overlays (base + kueue Spoke)..."
    kc "${kubeconfig}" apply -k "${REPO_ROOT}/dependencies/tekton-config"
    kc "${kubeconfig}" apply --server-side --field-manager=multicluster-local \
        --force-conflicts -f "${MC_DIR}/tektonconfig-kueue-spoke.yaml"
    kc "${kubeconfig}" wait --for=condition=Ready tektonconfig/config --timeout=15m

    if kc "${kubeconfig}" get deploy tekton-kueue-controller-manager -n tekton-pipelines >/dev/null 2>&1; then
        wait_deployments_available "${kubeconfig}" tekton-pipelines \
            tekton-kueue-controller-manager tekton-kueue-webhook
    fi
}

enable_hub_tekton_kueue() {
    local kubeconfig=$1

    echo "Enabling Tekton Kueue on hub (multi-cluster-role: Hub)..."
    kc "${kubeconfig}" apply --server-side --field-manager=multicluster-local \
        --force-conflicts -f "${MC_DIR}/tektonconfig-kueue-hub.yaml"
    ensure_proxy_server_tls_secret "${kubeconfig}"

    # TektonConfig Ready waits on MulticlusterProxyAAE, which stays 503 until
    # MultiKueue worker Secrets exist. Wait for tekton-kueue instead.
    local waited=0
    until kc "${kubeconfig}" get deploy tekton-kueue-controller-manager -n tekton-pipelines >/dev/null 2>&1; do
        if [ "${waited}" -ge 600 ]; then
            echo "ERROR: tekton-kueue-controller-manager did not appear on hub" >&2
            exit 1
        fi
        sleep 5
        waited=$((waited + 5))
    done
    wait_deployments_available "${kubeconfig}" tekton-pipelines \
        tekton-kueue-controller-manager tekton-kueue-webhook
}

apply_queue_basics() {
    local kubeconfig=$1
    local cluster_queue_file=$2

    kc "${kubeconfig}" apply -f "${MC_DIR}/queues/namespace.yaml"
    kc "${kubeconfig}" apply -f "${MC_DIR}/queues/resource-flavor.yaml"
    kc "${kubeconfig}" apply -f "${cluster_queue_file}"
    kc "${kubeconfig}" apply -f "${MC_DIR}/queues/local-queue.yaml"
}

create_spoke_multikueue_identity() {
    local spoke=$1
    local kubeconfig
    kubeconfig="$(kubeconfig_path "${spoke}")"

    echo "Creating MultiKueue ServiceAccount on spoke '${spoke}'..." >&2
    # queues/namespace.yaml must exist first (wire_multikueue applies queues before this).
    kc "${kubeconfig}" apply -f "${MC_DIR}/rbac/multikueue-sa.yaml" >&2

    local waited=0
    local token=""
    until token=$(kc "${kubeconfig}" get secret multikueue-sa-token -n kueue-system \
            -o jsonpath='{.data.token}' 2>/dev/null) && [ -n "${token}" ]; do
        if [ "${waited}" -ge 120 ]; then
            echo "ERROR: Timed out waiting for multikueue-sa-token on ${spoke}" >&2
            exit 1
        fi
        sleep 2
        waited=$((waited + 2))
    done

    local ca_data
    ca_data=$(kc "${kubeconfig}" config view --minify --raw \
        -o jsonpath='{.clusters[0].cluster.certificate-authority-data}')
    [ -n "${ca_data}" ] || { echo "ERROR: Failed to read CA data for spoke ${spoke}" >&2; exit 1; }

    local plain_token out out_tmp
    plain_token=$(decode_b64 "${token}" | tr -d '\n')
    out="${WORK_DIR}/${spoke}-multikueue.kubeconfig"
    # Write via mktemp + mv so a pre-existing symlink at $out is replaced, not followed.
    out_tmp=$(mktemp "${WORK_DIR}/${spoke}-multikueue.XXXXXX")
    umask 077
    mc_render "${MC_DIR}/multikueue/spoke-kubeconfig.yaml.in" \
        "SPOKE_NAME=${spoke}" \
        "CA_DATA=${ca_data}" \
        "TOKEN=${plain_token}" \
        >"${out_tmp}"
    chmod 600 "${out_tmp}"
    mv -f "${out_tmp}" "${out}"
    printf '%s\n' "${out}"
}

register_spoke_on_hub() {
    local spoke=$1
    local hub_kc=$2
    local spoke_mk_kubeconfig=$3
    local secret_name="multikueue-${spoke}"

    echo "Registering spoke '${spoke}' on hub..."
    kc "${hub_kc}" create secret generic "${secret_name}" \
        -n kueue-system \
        --from-file=kubeconfig="${spoke_mk_kubeconfig}" \
        --dry-run=client -o yaml | kc "${hub_kc}" apply -f -

    mc_render "${MC_DIR}/multikueue/multikueue-cluster.yaml.in" \
        "SPOKE_NAME=${spoke}" \
        "SECRET_NAME=${secret_name}" \
        | kc "${hub_kc}" apply -f -
}

update_multikueue_config() {
    local hub_kc=$1
    shift
    local c

    # Append cluster list items after the static header (avoids multiline sed).
    {
        sed '/^__CLUSTERS_YAML__$/d' "${MC_DIR}/multikueue/multikueue-config.yaml.in"
        for c in "$@"; do
            printf '  - %s\n' "${c}"
        done
    } | kc "${hub_kc}" apply -f -
}

wait_multikueue_active() {
    local hub_kc=$1
    shift
    local spoke
    for spoke in "$@"; do
        echo "Waiting for MultiKueueCluster/${spoke} Active..."
        local waited=0 status=""
        until status=$(kc "${hub_kc}" get multikueuecluster "${spoke}" \
                -o jsonpath='{.status.conditions[?(@.type=="Active")].status}' 2>/dev/null) \
                && [ "${status}" = "True" ]; do
            if [ "${waited}" -ge 300 ]; then
                kc "${hub_kc}" get multikueuecluster "${spoke}" -o yaml >&2 || true
                echo "ERROR: MultiKueueCluster/${spoke} did not become Active" >&2
                exit 1
            fi
            sleep 5
            waited=$((waited + 5))
        done
    done

    echo "Waiting for AdmissionCheck/multikueue-spokes Active..."
    local waited=0 status=""
    until status=$(kc "${hub_kc}" get admissioncheck multikueue-spokes \
            -o jsonpath='{.status.conditions[?(@.type=="Active")].status}' 2>/dev/null) \
            && [ "${status}" = "True" ]; do
        if [ "${waited}" -ge 300 ]; then
            kc "${hub_kc}" get admissioncheck multikueue-spokes -o yaml >&2 || true
            echo "ERROR: AdmissionCheck/multikueue-spokes did not become Active" >&2
            exit 1
        fi
        sleep 5
        waited=$((waited + 5))
    done
}

restart_proxy_aae_if_present() {
    local hub_kc=$1

    # proxy-aae /ready stays 503 until it loads MultiKueueCluster + Secrets.
    # Informers sometimes miss workers that appear after the pod started.
    if kc "${hub_kc}" get deploy proxy-aae -n tekton-pipelines >/dev/null 2>&1; then
        echo "Restarting hub proxy-aae so it picks up MultiKueue workers..."
        kc "${hub_kc}" rollout restart deployment/proxy-aae -n tekton-pipelines
        kc "${hub_kc}" rollout status deployment/proxy-aae -n tekton-pipelines --timeout=5m
    fi
}

verify_spoke_api_from_hub() {
    local hub_kc=$1
    local spoke=$2
    local secret_name="multikueue-${spoke}"
    local pod="mk-verify-${spoke}"
    local expected_user="system:serviceaccount:kueue-system:multikueue-sa"

    echo "Verifying authenticated API access from hub to spoke '${spoke}'..."
    kc "${hub_kc}" delete pod "${pod}" -n kueue-system --ignore-not-found >/dev/null 2>&1 || true
    mc_render "${MC_DIR}/multikueue/verify-spoke-api-pod.yaml.in" \
        "POD_NAME=${pod}" \
        "SECRET_NAME=${secret_name}" \
        | kc "${hub_kc}" apply -f -

    local waited=0 phase=""
    until phase=$(kc "${hub_kc}" get pod "${pod}" -n kueue-system -o jsonpath='{.status.phase}' 2>/dev/null) \
            && { [ "${phase}" = "Succeeded" ] || [ "${phase}" = "Failed" ]; }; do
        if [ "${waited}" -ge 180 ]; then
            kc "${hub_kc}" describe pod "${pod}" -n kueue-system >&2 || true
            kc "${hub_kc}" delete pod "${pod}" -n kueue-system --ignore-not-found >/dev/null 2>&1 || true
            echo "ERROR: Timed out verifying hub→${spoke} API connectivity" >&2
            exit 1
        fi
        sleep 3
        waited=$((waited + 3))
    done

    local logs
    logs=$(kc "${hub_kc}" logs "${pod}" -n kueue-system 2>/dev/null || true)
    if [ "${phase}" != "Succeeded" ]; then
        printf '%s\n' "${logs}" >&2
        kc "${hub_kc}" delete pod "${pod}" -n kueue-system --ignore-not-found >/dev/null 2>&1 || true
        echo "ERROR: Hub could not authenticate to spoke ${spoke} via registered kubeconfig" >&2
        exit 1
    fi

    local got_user=""
    if command -v jq >/dev/null 2>&1; then
        got_user=$(printf '%s\n' "${logs}" | jq -r '.status.userInfo.username // empty' 2>/dev/null || true)
    fi
    if [ -z "${got_user}" ]; then
        # Fallback when jq is missing: SelfSubjectReview JSON embeds the username once.
        got_user=$(printf '%s\n' "${logs}" | sed -n 's/.*"username"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n1)
    fi
    if [ "${got_user}" != "${expected_user}" ]; then
        printf '%s\n' "${logs}" >&2
        kc "${hub_kc}" delete pod "${pod}" -n kueue-system --ignore-not-found >/dev/null 2>&1 || true
        echo "ERROR: Hub→${spoke} whoami username='${got_user}' want '${expected_user}'" >&2
        exit 1
    fi

    echo "  ${spoke}: authenticated as ${got_user}"
    kc "${hub_kc}" delete pod "${pod}" -n kueue-system --ignore-not-found >/dev/null 2>&1 || true
}

wire_multikueue() {
    local hub_kc=$1
    shift
    local spoke_clusters=("$@")
    local s skc mkc

    echo "Hub: install Kueue + enable TektonConfig kueue Hub..."
    install_kueue "${hub_kc}"
    enable_hub_tekton_kueue "${hub_kc}"

    for s in "${spoke_clusters[@]}"; do
        skc="$(kubeconfig_path "${s}")"
        echo "Spoke ${s}: install Kueue + Tekton kueue Spoke..."
        install_kueue "${skc}"
        install_tekton_on_spoke "${skc}"
    done

    echo "Configuring queues and MultiKueue registration..."
    # MultiKueueConfig.spec.clusters requires >= 1 item — register clusters first.
    for s in "${spoke_clusters[@]}"; do
        skc="$(kubeconfig_path "${s}")"
        apply_queue_basics "${skc}" "${MC_DIR}/queues/cluster-queue.yaml"
        mkc="$(create_spoke_multikueue_identity "${s}")"
        register_spoke_on_hub "${s}" "${hub_kc}" "${mkc}"
    done

    update_multikueue_config "${hub_kc}" "${spoke_clusters[@]}"
    kc "${hub_kc}" apply -f "${MC_DIR}/multikueue/admission-check.yaml"
    apply_queue_basics "${hub_kc}" "${MC_DIR}/queues/cluster-queue-hub.yaml"
    wait_multikueue_active "${hub_kc}" "${spoke_clusters[@]}"
    restart_proxy_aae_if_present "${hub_kc}"

    # Full TektonConfig Ready can stay False on Kind while SyncerService never
    # reports Ready. MultiKueue + proxy-aae are the gates we need.
    echo "Waiting for hub TektonConfig Ready (best-effort; MultiKueue already Active)..."
    kc "${hub_kc}" wait --for=condition=Ready tektonconfig/config --timeout=2m \
        || echo "WARNING: TektonConfig not Ready yet (often SyncerService on Kind); MultiKueue registration succeeded."
}
