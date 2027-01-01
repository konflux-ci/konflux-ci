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

# Same CI bundle as deploy-deps (SET_SKIP_CHECKS=false): shrink build and
# enterprise-contract TaskRun pod requests. Admission runs on the spoke API
# server, so the hub policy never sees these pods. MultiKueue copies PipelineRun
# labels, and Tekton copies them onto the TaskRun pod, so the policy's label
# match still applies. Skip-checks stays off, matching the hub default.
apply_spoke_ci_admission_policies() {
    local kubeconfig=$1
    local policy_dir="${REPO_ROOT}/dependencies/admission-policies/policy"
    local resources
    # Same bounds as deploy-deps.sh retry() (RETRY_COUNT / RETRY_SLEEP).
    local attempts=${RETRY_COUNT:-3}
    local sleep_s=${RETRY_SLEEP:-3}
    local i=1
    local ret=0

    resources=$(kc "${kubeconfig}" api-resources --api-group=admissionregistration.k8s.io -o name 2>/dev/null || true)
    if ! printf '%s\n' "${resources}" | grep -qx 'mutatingadmissionpolicies.admissionregistration.k8s.io'; then
        echo "  WARNING: MutatingAdmissionPolicy API not available on spoke; skipping CI admission policies" >&2
        return 0
    fi
    echo "Applying spoke CI admission policies (reduce Tekton TaskRun pod requests)..."
    while [ "${i}" -le "${attempts}" ]; do
        ret=0
        kc "${kubeconfig}" apply -k "${policy_dir}" || ret=$?
        if [ "${ret}" -eq 0 ]; then
            return 0
        fi
        if [ "${i}" -lt "${attempts}" ]; then
            echo "Retrying spoke admission policy apply (attempt $((i + 1))/${attempts})..." >&2
            sleep "${sleep_s}"
        fi
        i=$((i + 1))
    done
    echo "ERROR: Failed to apply spoke MutatingAdmissionPolicies after ${attempts} attempts" >&2
    return "${ret}"
}

# Spoke-only Tekton install. Uses the same dependencies/tekton-* kustomize roots
# as deploy-deps for pins, but cannot call deploy-deps (hub-oriented). Parallel
# waits/overlays here are intentional; keep pins single-sourced under dependencies/.
install_tekton_on_spoke() {
    local kubeconfig=$1

    echo "Installing Tekton Operator on spoke..."
    apply_tekton_operator_with_webhook_retry "${kubeconfig}"
    wait_deployments_available "${kubeconfig}" tekton-operator \
        tekton-operator tekton-operator-webhook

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

    apply_spoke_ci_admission_policies "${kubeconfig}"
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

    # Hub operand may inject multiKueueOverride: true into tekton-kueue-config.
    # Re-apply our ConfigMap so CEL can keep release PipelineRuns on the hub.
    apply_hub_tekton_kueue_config "${kubeconfig}"
}

# Force tekton-kueue ConfigMap contents for Kind MultiKueue hub placement (#10711).
# Pass "restart" as $2 to rollout-restart tekton-kueue so it reloads config.yaml.
# Intermediate applies omit restart (no PipelineRuns yet); the final wire call uses it.
apply_hub_tekton_kueue_config() {
    local kubeconfig=$1
    local restart=${2:-}

    echo "Applying hub tekton-kueue ConfigMap (CEL multiKueue; multiKueueOverride false)..."
    kc "${kubeconfig}" apply --server-side --field-manager=multicluster-local \
        --force-conflicts -f "${MC_DIR}/tekton-kueue-config.yaml"
    if [ "${restart}" != "restart" ]; then
        return 0
    fi
    if kc "${kubeconfig}" get deploy tekton-kueue-webhook -n tekton-pipelines >/dev/null 2>&1; then
        echo "Restarting tekton-kueue to reload ConfigMap..."
        kc "${kubeconfig}" -n tekton-pipelines rollout restart \
            deploy/tekton-kueue-webhook deploy/tekton-kueue-controller-manager >/dev/null
        wait_deployments_available "${kubeconfig}" tekton-pipelines \
            tekton-kueue-controller-manager tekton-kueue-webhook
    fi
}

# Fail if Hub operand drift left multiKueueOverride enabled (CEL release routing would lose).
assert_hub_tekton_kueue_override_false() {
    local kubeconfig=$1
    local raw

    raw=$(kc "${kubeconfig}" -n tekton-pipelines get configmap tekton-kueue-config \
        -o jsonpath='{.data.config\.yaml}')
    if ! printf '%s\n' "${raw}" | grep -Eq '^[[:space:]]*multiKueueOverride:[[:space:]]*false[[:space:]]*$'; then
        echo "ERROR: tekton-kueue-config multiKueueOverride must be false after wiring" >&2
        printf '%s\n' "${raw}" >&2
        exit 1
    fi
    echo "Verified tekton-kueue-config multiKueueOverride: false"
}

# Namespaces that may host MultiKueue-dispatched builds (pipelines-queue) and
# need spoke multikueue-sa workload RoleBindings. Do not create these namespaces
# here — only act when they already exist (smoke NS from queues/namespace.yaml;
# tenants from DefaultTenant / managed-tenant deploy).
MULTIKUEUE_DISPATCH_NAMESPACES=(multikueue-smoke default-managed-tenant default-tenant)

apply_queue_basics() {
    local kubeconfig=$1
    local cluster_queue_file=$2

    kc "${kubeconfig}" apply -f "${MC_DIR}/queues/namespace.yaml"
    kc "${kubeconfig}" apply -f "${MC_DIR}/queues/resource-flavor.yaml"
    kc "${kubeconfig}" apply -f "${cluster_queue_file}"
    kc "${kubeconfig}" apply -f "${MC_DIR}/queues/local-queue.yaml"
}

# RoleBind multikueue-sa-workload in every dispatch namespace that exists on the spoke.
apply_spoke_multikueue_workload_bindings() {
    local kubeconfig=$1
    local ns

    for ns in "${MULTIKUEUE_DISPATCH_NAMESPACES[@]}"; do
        if kc "${kubeconfig}" get namespace "${ns}" >/dev/null 2>&1; then
            echo "Applying multikueue-sa-workload RoleBinding in namespace ${ns}..." >&2
            mc_render "${MC_DIR}/rbac/multikueue-sa-workload-binding.yaml.in" "NAMESPACE=${ns}" \
                | kc "${kubeconfig}" apply -f - >&2
        fi
    done
}

# Hub queues: MultiKueue path (pipelines-queue) plus hub-local path
# (hub-pipelines-queue) for release PipelineRuns that must not leave the hub.
# pipelines-queue for multikueue-smoke comes from apply_queue_basics
# (local-queue.yaml). Do not bootstrap pipelines-queue into default-tenant /
# default-managed-tenant — those are opt-in via KonfluxDefaultTenant /
# managed LocalQueue controllers (#10716); an unmanaged bootstrap copy breaks
# the smoke opt-out cleanup. hub-pipelines-queue is still applied in every
# listed namespace that already exists (release CRs stay hub-local).
# Tenant sync (#10709) copies labeled tenant NS + LocalQueues to spokes.
apply_hub_queues() {
    local kubeconfig=$1
    local ns

    apply_queue_basics "${kubeconfig}" "${MC_DIR}/queues/cluster-queue-hub.yaml"
    kc "${kubeconfig}" apply -f "${MC_DIR}/queues/cluster-queue-hub-local.yaml"

    for ns in "${MULTIKUEUE_DISPATCH_NAMESPACES[@]}"; do
        if kc "${kubeconfig}" get namespace "${ns}" >/dev/null 2>&1; then
            echo "Applying hub-pipelines-queue LocalQueue in namespace ${ns}..."
            mc_render "${MC_DIR}/queues/local-queue-hub.yaml.in" "NAMESPACE=${ns}" \
                | kc "${kubeconfig}" apply -f -
        fi
    done
}

create_spoke_multikueue_identity() {
    local spoke=$1
    local kubeconfig
    kubeconfig="$(kubeconfig_path "${spoke}")"

    echo "Creating MultiKueue ServiceAccount on spoke '${spoke}'..." >&2
    # queues/namespace.yaml must exist first (wire_multikueue applies queues before this).
    kc "${kubeconfig}" apply -f "${MC_DIR}/rbac/multikueue-sa.yaml" >&2
    # Bind workload writes in dispatch namespaces that already exist (smoke).
    # Tenant namespaces are bound again after tenant sync (see
    # wait_synced_tenants_and_bind_multikueue_workload).
    apply_spoke_multikueue_workload_bindings "${kubeconfig}"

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

# Cosign Secret keys we copy (whitelist). Presence of these keys is required
# on hub and spoke; extras (e.g. x509.pem) are not propagated (#10753).
CHAINS_SIGNING_SECRET_KEYS=(cosign.key cosign.password cosign.pub)
CHAINS_PUBLIC_KEY_SECRET_KEYS=(cosign.pub)
# Kind Chains runs in tekton-pipelines. The default release policy verifies
# k8s://openshift-pipelines/public-key, and the Kind signing Job publishes
# that copy from the same key. OpenShift installs keep Chains in
# openshift-pipelines only and do not use this script.
CHAINS_NS=tekton-pipelines
CHAINS_RELEASE_PUBLIC_KEY_NS=openshift-pipelines

# SHA-256 hex digest of stdin (Linux sha256sum or macOS shasum).
digest_sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum | cut -d' ' -f1
    else
        shasum -a 256 | cut -d' ' -f1
    fi
}

# Canonical public-key fingerprint: parse PEM → DER, then SHA-256.
# Raw PEM bytes differ when public-key is created via $(cosign public-key ...)
# (trailing newline stripped) while signing-secrets/cosign.pub keeps it
# (#10753 review: Yftach / EnMaaS).
fingerprint_cosign_pub_pem() {
    need_cmd openssl
    openssl pkey -pubin -outform DER 2>/dev/null | digest_sha256
}

fingerprint_cosign_pub_file() {
    local file=$1
    [ -s "${file}" ] || return 1
    fingerprint_cosign_pub_pem <"${file}"
}

# Base64 of one Secret .data entry. Missing keys yield an empty string.
# Plain {{index .data "key"}} prints "<no value>" when the key is absent, and
# that text is non-empty, so a presence check would treat it as a real value.
chains_secret_data_b64() {
    local kubeconfig=$1
    local secret=$2
    local ns=$3
    local key=$4

    kc "${kubeconfig}" get secret "${secret}" -n "${ns}" \
        -o go-template="{{with index .data \"${key}\"}}{{.}}{{end}}"
}

# True when b64 is a non-empty Secret value. "<no value>" is kubectl's
# missing-key text, not key material.
chains_b64_present() {
    local b64=$1
    [ -n "${b64}" ] && [ "${b64}" != "<no value>" ]
}

# Fingerprint cosign.pub from a named Secret. Never prints key material.
chains_cosign_pub_fingerprint() {
    local kubeconfig=$1
    local secret=$2
    local ns=${3:-${CHAINS_NS}}
    local b64

    b64=$(chains_secret_data_b64 "${kubeconfig}" "${secret}" "${ns}" cosign.pub 2>/dev/null) || return 1
    chains_b64_present "${b64}" || return 1
    decode_b64 "${b64}" | fingerprint_cosign_pub_pem
}

# Fingerprint of the Chains public key (tekton-pipelines on Kind).
chains_public_key_fingerprint() {
    chains_cosign_pub_fingerprint "$1" public-key "${CHAINS_NS}"
}

# Fingerprint of the public key the default release policy verifies.
# On Kind this is a second copy of the Chains public key.
chains_release_public_key_fingerprint() {
    chains_cosign_pub_fingerprint "$1" public-key "${CHAINS_RELEASE_PUBLIC_KEY_NS}"
}

# True if Secret has every listed .data key with a non-empty value.
chains_secret_has_keys() {
    local kubeconfig=$1
    local secret=$2
    local ns=$3
    shift 3
    local key b64

    for key in "$@"; do
        b64=$(chains_secret_data_b64 "${kubeconfig}" "${secret}" "${ns}" "${key}" 2>/dev/null) || return 1
        chains_b64_present "${b64}" || return 1
    done
    return 0
}

# SHA-256 of one decoded Secret key (exact bytes, including trailing newlines).
# Missing keys fail. The digest is not printed by this function.
chains_secret_key_sha256() {
    local kubeconfig=$1
    local secret=$2
    local ns=$3
    local key=$4
    local b64

    b64=$(chains_secret_data_b64 "${kubeconfig}" "${secret}" "${ns}" "${key}" 2>/dev/null) || return 1
    chains_b64_present "${b64}" || return 1
    # A failed decode must not hash empty stdin and look like a match.
    ( set -o pipefail; decode_b64 "${b64}" | digest_sha256 )
}

# True when spoke signing-secrets cosign.key and cosign.password match the hub.
# Public-key identity is checked separately. Does not decrypt the private key.
chains_signing_material_matches() {
    local hub_kc=$1
    local spoke_kc=$2
    local ns=$3
    local key hub_sum spoke_sum

    for key in cosign.key cosign.password; do
        hub_sum=$(chains_secret_key_sha256 "${hub_kc}" signing-secrets "${ns}" "${key}") || return 1
        spoke_sum=$(chains_secret_key_sha256 "${spoke_kc}" signing-secrets "${ns}" "${key}") || return 1
        [ "${hub_sum}" = "${spoke_sum}" ] || return 1
    done
}

# Wait until the hub Chains key exists and the release-policy public key
# matches it. The release copy can appear a moment after tekton-pipelines/public-key
# while the signing Job is still publishing EXTRA_NAMESPACE.
ensure_hub_chains_signing_secret() {
    local kubeconfig=$1
    local ns=${CHAINS_NS}
    local waited=0
    local chains_fp release_fp

    echo "Waiting for hub Chains signing-secrets..."
    until chains_secret_has_keys "${kubeconfig}" signing-secrets "${ns}" \
            "${CHAINS_SIGNING_SECRET_KEYS[@]}"; do
        if [ "${waited}" -ge 180 ]; then
            echo "ERROR: Hub ${ns}/signing-secrets missing required cosign keys after ${waited}s" >&2
            exit 1
        fi
        sleep 2
        waited=$((waited + 2))
    done

    waited=0
    echo "Waiting for hub Chains public-key..."
    until chains_secret_has_keys "${kubeconfig}" public-key "${ns}" \
            "${CHAINS_PUBLIC_KEY_SECRET_KEYS[@]}"; do
        if [ "${waited}" -ge 180 ]; then
            echo "ERROR: Hub ${ns}/public-key not ready after ${waited}s" >&2
            exit 1
        fi
        sleep 2
        waited=$((waited + 2))
    done

    waited=0
    echo "Waiting for hub ${CHAINS_RELEASE_PUBLIC_KEY_NS}/public-key to match ${ns}/public-key..."
    until chains_fp=$(chains_public_key_fingerprint "${kubeconfig}" 2>/dev/null) \
        && release_fp=$(chains_release_public_key_fingerprint "${kubeconfig}" 2>/dev/null) \
        && [ -n "${chains_fp}" ] \
        && [ "${release_fp}" = "${chains_fp}" ]; do
        if [ "${waited}" -ge 180 ]; then
            echo "ERROR: Hub ${CHAINS_RELEASE_PUBLIC_KEY_NS}/public-key does not match ${ns}/public-key after ${waited}s (release=${release_fp:-missing} chains=${chains_fp:-missing})" >&2
            exit 1
        fi
        sleep 2
        waited=$((waited + 2))
    done
    echo "Hub release public key matches Chains public key (${chains_fp})"
}

# Extract named Secret keys into dir as files (mode 0600). Only the listed keys
# are copied (whitelist). Values are not logged. Key names with '/' or '..'
# are rejected (CWE-22).
extract_secret_keys() {
    local kubeconfig=$1
    local name=$2
    local ns=$3
    local dir=$4
    shift 4
    local key b64

    if [ "$#" -eq 0 ]; then
        echo "ERROR: extract_secret_keys requires at least one key name" >&2
        return 1
    fi
    for key in "$@"; do
        case "${key}" in
            */*|*..*)
                echo "ERROR: Refusing unsafe Secret key name '${key}'" >&2
                return 1
                ;;
        esac
        b64=$(chains_secret_data_b64 "${kubeconfig}" "${name}" "${ns}" "${key}") \
            || { echo "ERROR: Failed to read ${ns}/${name} key '${key}'" >&2; return 1; }
        if ! chains_b64_present "${b64}"; then
            echo "ERROR: Empty value for ${ns}/${name} key '${key}'" >&2
            return 1
        fi
        decode_b64 "${b64}" >"${dir}/${key}" \
            || { echo "ERROR: Failed to decode ${ns}/${name} key '${key}'" >&2; return 1; }
        if [ ! -s "${dir}/${key}" ]; then
            echo "ERROR: Decoded ${ns}/${name} key '${key}' is empty" >&2
            return 1
        fi
        chmod 600 "${dir}/${key}"
    done
}

# Recreate a Secret from a kubectl get -o yaml snapshot. Deletes first so
# immutable Secrets (Cosign signing-secrets) can be restored.
restore_secret_from_yaml() {
    local kubeconfig=$1
    local name=$2
    local ns=$3
    local yaml=$4

    [ -s "${yaml}" ] || return 1
    kc "${kubeconfig}" delete secret "${name}" -n "${ns}" --ignore-not-found >/dev/null
    kc "${kubeconfig}" apply -f "${yaml}" >/dev/null
}

# Delete (immutable-safe) then create Secret from files in dir via --from-file.
# If a Secret already exists, snapshot it first and restore on create failure so a
# transient API error cannot leave the spoke without a previously usable signer.
replace_secret_from_dir() {
    local kubeconfig=$1
    local name=$2
    local ns=$3
    local dir=$4
    local args=()
    local f base backup=""

    for f in "${dir}"/*; do
        [ -f "${f}" ] || continue
        base=$(basename "${f}")
        args+=(--from-file="${base}=${f}")
    done
    if [ "${#args[@]}" -eq 0 ]; then
        echo "ERROR: No files to create Secret ${ns}/${name}" >&2
        return 1
    fi

    if kc "${kubeconfig}" get secret "${name}" -n "${ns}" >/dev/null 2>&1; then
        backup="${dir}/.backup-${name}.yaml"
        kc "${kubeconfig}" get secret "${name}" -n "${ns}" -o yaml >"${backup}" \
            || { echo "ERROR: Failed to snapshot ${ns}/${name} before replace" >&2; return 1; }
        chmod 600 "${backup}"
    fi

    kc "${kubeconfig}" delete secret "${name}" -n "${ns}" --ignore-not-found >/dev/null
    if kc "${kubeconfig}" create secret generic "${name}" -n "${ns}" "${args[@]}" >/dev/null; then
        return 0
    fi

    echo "ERROR: Failed to create ${ns}/${name} after delete" >&2
    if [ -n "${backup}" ]; then
        echo "ERROR: Restoring previous ${ns}/${name}" >&2
        # Object is already gone; apply recreates from the snapshot.
        if ! kc "${kubeconfig}" apply -f "${backup}" >/dev/null; then
            echo "ERROR: Restore of ${ns}/${name} also failed" >&2
        fi
    fi
    return 1
}

# Copy hub Chains signing-secrets + public-key to a spoke (hub is source of truth).
# Skips rewrite when public fingerprints and private material already match.
# Temp files use umask 077 (CWE-59).
sync_chains_signing_secrets_to_spoke() {
    local hub_kc=$1
    local spoke_kc=$2
    local ns=${CHAINS_NS}
    local hub_fp release_fp spoke_fp signing_fp pub_fp tmp old_umask signing_backup

    hub_fp=$(chains_public_key_fingerprint "${hub_kc}") \
        || { echo "ERROR: Failed to read hub Chains public-key fingerprint" >&2; exit 1; }
    # Spokes get the tekton-pipelines key. Release verification reads the
    # openshift-pipelines copy on the hub; refuse to sync when they differ.
    release_fp=$(chains_release_public_key_fingerprint "${hub_kc}") \
        || { echo "ERROR: Failed to read hub ${CHAINS_RELEASE_PUBLIC_KEY_NS}/public-key fingerprint" >&2; exit 1; }
    if [ "${release_fp}" != "${hub_fp}" ]; then
        echo "ERROR: Hub ${CHAINS_RELEASE_PUBLIC_KEY_NS}/public-key does not match ${ns}/public-key (release=${release_fp} chains=${hub_fp})" >&2
        exit 1
    fi

    # Skip only when the spoke has every required key, both pubs match the hub
    # (DER fingerprint — tolerant of PEM trailing-newline drift), and
    # cosign.key / cosign.password match the hub. A missing key must not skip.
    if chains_secret_has_keys "${spoke_kc}" signing-secrets "${ns}" \
            "${CHAINS_SIGNING_SECRET_KEYS[@]}" \
        && chains_secret_has_keys "${spoke_kc}" public-key "${ns}" \
            "${CHAINS_PUBLIC_KEY_SECRET_KEYS[@]}" \
        && spoke_fp=$(chains_public_key_fingerprint "${spoke_kc}" 2>/dev/null) \
        && [ "${spoke_fp}" = "${hub_fp}" ] \
        && signing_fp=$(chains_cosign_pub_fingerprint "${spoke_kc}" signing-secrets "${ns}" 2>/dev/null) \
        && [ "${signing_fp}" = "${hub_fp}" ] \
        && chains_signing_material_matches "${hub_kc}" "${spoke_kc}" "${ns}"; then
        echo "  Chains signing key already matches hub (${hub_fp})"
        return 0
    fi

    echo "  Syncing hub Chains signing-secrets and public-key to spoke..."
    tmp=$(mktemp -d "${TMPDIR:-/tmp}/konflux-chains-sync.XXXXXX")
    old_umask=$(umask)
    umask 077
    # Expand ${tmp} when the trap runs so a quote in TMPDIR cannot break cleanup.
    trap 'rm -rf -- "${tmp}"' EXIT

    mkdir -p "${tmp}/signing-secrets" "${tmp}/public-key"
    if ! extract_secret_keys "${hub_kc}" signing-secrets "${ns}" \
            "${tmp}/signing-secrets" "${CHAINS_SIGNING_SECRET_KEYS[@]}"; then
        echo "ERROR: Failed to export hub signing-secrets" >&2
        exit 1
    fi
    if ! extract_secret_keys "${hub_kc}" public-key "${ns}" \
            "${tmp}/public-key" "${CHAINS_PUBLIC_KEY_SECRET_KEYS[@]}"; then
        echo "ERROR: Failed to export hub public-key" >&2
        exit 1
    fi

    # Exported pair must agree (canonical DER) before we touch the spoke.
    signing_fp=$(fingerprint_cosign_pub_file "${tmp}/signing-secrets/cosign.pub") \
        || { echo "ERROR: Missing/unparseable cosign.pub in exported signing-secrets" >&2; exit 1; }
    pub_fp=$(fingerprint_cosign_pub_file "${tmp}/public-key/cosign.pub") \
        || { echo "ERROR: Missing/unparseable cosign.pub in exported public-key" >&2; exit 1; }
    if [ "${signing_fp}" != "${pub_fp}" ] || [ "${pub_fp}" != "${hub_fp}" ]; then
        echo "ERROR: Hub Chains key pair changed during export (signing=${signing_fp} public=${pub_fp} hub=${hub_fp})" >&2
        exit 1
    fi

    if ! replace_secret_from_dir "${spoke_kc}" signing-secrets "${ns}" "${tmp}/signing-secrets"; then
        echo "ERROR: Failed to apply signing-secrets on spoke" >&2
        exit 1
    fi
    if ! replace_secret_from_dir "${spoke_kc}" public-key "${ns}" "${tmp}/public-key"; then
        echo "ERROR: Failed to apply public-key on spoke" >&2
        # signing-secrets already moved; roll it back so the spoke is not left
        # signing with the hub private key while public-key is old or missing.
        signing_backup="${tmp}/signing-secrets/.backup-signing-secrets.yaml"
        if [ -s "${signing_backup}" ]; then
            echo "ERROR: Rolling back spoke signing-secrets after public-key failure" >&2
            if ! restore_secret_from_yaml "${spoke_kc}" signing-secrets "${ns}" "${signing_backup}"; then
                echo "ERROR: Rollback of signing-secrets also failed" >&2
            fi
        else
            echo "ERROR: Removing spoke signing-secrets created during failed sync" >&2
            kc "${spoke_kc}" delete secret signing-secrets -n "${ns}" --ignore-not-found >/dev/null || true
        fi
        exit 1
    fi

    trap - EXIT
    rm -rf -- "${tmp}"
    umask "${old_umask}"

    if ! chains_secret_has_keys "${spoke_kc}" signing-secrets "${ns}" \
            "${CHAINS_SIGNING_SECRET_KEYS[@]}"; then
        echo "ERROR: Spoke signing-secrets missing required cosign keys after sync" >&2
        exit 1
    fi
    spoke_fp=$(chains_public_key_fingerprint "${spoke_kc}") \
        || { echo "ERROR: Spoke public-key missing after sync" >&2; exit 1; }
    signing_fp=$(chains_cosign_pub_fingerprint "${spoke_kc}" signing-secrets "${ns}") \
        || { echo "ERROR: Spoke signing-secrets cosign.pub missing after sync" >&2; exit 1; }
    if [ "${spoke_fp}" != "${hub_fp}" ] || [ "${signing_fp}" != "${hub_fp}" ]; then
        echo "ERROR: Spoke Chains fingerprint mismatch after sync (public=${spoke_fp} signing=${signing_fp} hub=${hub_fp})" >&2
        exit 1
    fi
    if ! chains_signing_material_matches "${hub_kc}" "${spoke_kc}" "${ns}"; then
        echo "ERROR: Spoke signing-secrets cosign.key or cosign.password does not match hub" >&2
        exit 1
    fi
    echo "  Synced Chains signing key (${hub_fp})"
}

wire_multikueue() {
    local hub_kc=$1
    shift
    local spoke_clusters=("$@")
    local s skc mkc

    echo "Hub: install Kueue + enable TektonConfig kueue Hub..."
    install_kueue "${hub_kc}"
    enable_hub_tekton_kueue "${hub_kc}"
    ensure_hub_chains_signing_secret "${hub_kc}"

    for s in "${spoke_clusters[@]}"; do
        skc="$(kubeconfig_path "${s}")"
        echo "Spoke ${s}: install Kueue + Tekton kueue Spoke..."
        install_kueue "${skc}"
        install_tekton_on_spoke "${skc}"
        sync_chains_signing_secrets_to_spoke "${hub_kc}" "${skc}"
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
    apply_hub_queues "${hub_kc}"
    wait_multikueue_active "${hub_kc}" "${spoke_clusters[@]}"
    # Re-assert after MultiKueue registration; TektonInstallerSet may have
    # rewritten multiKueueOverride: true while spokes were registering.
    apply_hub_tekton_kueue_config "${hub_kc}"
    restart_proxy_aae_if_present "${hub_kc}"

    # Full TektonConfig Ready can stay False on Kind while SyncerService never
    # reports Ready (Kubernetes operator has no SyncerService controller).
    # MultiKueue + proxy-aae are the gates we need; install syncer manually below.
    echo "Waiting for hub TektonConfig Ready (best-effort; MultiKueue already Active)..."
    kc "${hub_kc}" wait --for=condition=Ready tektonconfig/config --timeout=2m \
        || echo "WARNING: TektonConfig not Ready yet (often SyncerService on Kind); MultiKueue registration succeeded."

    # Final re-assert + webhook reload after proxy restart / Ready wait so a
    # late Hub operand reconcile cannot leave multiKueueOverride: true for smoke/CI.
    apply_hub_tekton_kueue_config "${hub_kc}" restart
    assert_hub_tekton_kueue_override_false "${hub_kc}"

    # PaC git-auth Secret sync hub→spoke (#10720). Kind-only manual deploy.
    install_syncer_service_on_hub "${hub_kc}"
}

# Deploy openshift-pipelines/syncer-service on the Kind hub when the Tekton
# Operator does not reconcile SyncerService (Kubernetes binary). Skips if
# SyncerService is already Ready so we do not fight an operator-managed install.
# Never called from single-cluster deploy-local.sh.
install_syncer_service_on_hub() {
    local hub_kc=$1
    local ready=""

    if kc "${hub_kc}" get syncerservice syncer-service >/dev/null 2>&1; then
        ready=$(kc "${hub_kc}" get syncerservice syncer-service \
            -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)
        if [ "${ready}" = "True" ]; then
            echo "SyncerService Ready=True; skipping manual syncer-service deploy (operator-managed)."
            return 0
        fi
        echo "SyncerService present but not Ready (typical on Kind); deploying syncer-service manifests..."
    else
        echo "No SyncerService CR; deploying syncer-service manifests for Kind hub..."
    fi

    kustomize build "${MC_DIR}/syncer-service" | kc "${hub_kc}" apply -f -
    echo "Waiting for syncer-service workload-controller..."
    kc "${hub_kc}" -n syncer-service rollout status deploy/workload-controller --timeout=180s
    echo "syncer-service Deployment is available on hub; SyncerService CR readiness is not asserted."
}

# --- MultiKueue tenant sync (optional operator component, Kind bootstrap) ---
# Independent of SKIP_SECRETS (Quay/image-controller). Uses a dedicated spoke
# ServiceAccount (Namespace, LocalQueue, MultiKueue RoleBinding, and pipeline
# ServiceAccount/RoleBinding sync) — not Kind admin kubeconfigs — same pattern
# as create_spoke_multikueue_identity, separate trust boundary (#10720). Runner
# ClusterRoles, including konflux-integration-runner-jobs, are applied with the
# spoke admin kubeconfig; tenant-sync-sa only binds those names and
# multikueue-sa-workload.

# Fixed names matching the operator (not env-overridable): Secrets must live in
# tenant-sync, CronJob name is embedded, and the child CR name is CEL-validated.
TENANT_SYNC_NAMESPACE="tenant-sync"
TENANT_SYNC_KUBECONFIG_KEY="kubeconfig"
TENANT_SYNC_CRONJOB_NAME="tenant-sync"
TENANT_SYNC_CHILD_CR_NAME="konflux-multikueue-tenant-sync"

# Create tenant-sync-sa on the spoke and write a token kubeconfig under WORK_DIR.
# Prints the kubeconfig path (for hub Secret mount). Separate from multikueue-sa.
create_spoke_tenant_sync_identity() {
    local spoke=$1
    local kubeconfig
    kubeconfig="$(kubeconfig_path "${spoke}")"

    echo "Applying pipeline runner ClusterRoles on spoke '${spoke}'..." >&2
    kc "${kubeconfig}" apply -f \
        "${REPO_ROOT}/operator/upstream-kustomizations/build-service/core/appstudio-pipelines-runner.yaml" >&2
    kc "${kubeconfig}" apply -f \
        "${REPO_ROOT}/operator/upstream-kustomizations/integration/core/konflux-integration-runner.yaml" >&2
    kc "${kubeconfig}" apply -f \
        "${MC_DIR}/rbac/konflux-integration-runner-jobs.yaml" >&2

    echo "Creating tenant-sync ServiceAccount on spoke '${spoke}'..." >&2
    kc "${kubeconfig}" apply -f "${MC_DIR}/rbac/tenant-sync-sa.yaml" >&2

    local waited=0
    local token=""
    until token=$(kc "${kubeconfig}" get secret tenant-sync-sa-token -n kueue-system \
            -o jsonpath='{.data.token}' 2>/dev/null) && [ -n "${token}" ]; do
        if [ "${waited}" -ge 120 ]; then
            echo "ERROR: Timed out waiting for tenant-sync-sa-token on ${spoke}" >&2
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
    out="${WORK_DIR}/${spoke}-tenant-sync.kubeconfig"
    out_tmp=$(mktemp "${WORK_DIR}/${spoke}-tenant-sync.XXXXXX")
    umask 077
    mc_render "${MC_DIR}/tenant-sync/spoke-kubeconfig.yaml.in" \
        "SPOKE_NAME=${spoke}" \
        "CA_DATA=${ca_data}" \
        "TOKEN=${plain_token}" \
        >"${out_tmp}"
    chmod 600 "${out_tmp}"
    mv -f "${out_tmp}" "${out}"
    printf '%s\n' "${out}"
}

# Create hub Secrets tenant-sync-<spoke> for CronJob mounts (scoped spoke SA).
create_tenant_sync_spoke_secrets() {
    local hub_kc=$1
    shift
    local spoke secret spoke_kc

    kc "${hub_kc}" create namespace "${TENANT_SYNC_NAMESPACE}" --dry-run=client -o yaml \
        | kc "${hub_kc}" apply -f - >/dev/null

    for spoke in "$@"; do
        spoke_kc="$(create_spoke_tenant_sync_identity "${spoke}")"
        secret="tenant-sync-${spoke}"
        echo "Upserting ${TENANT_SYNC_NAMESPACE}/${secret} (tenant-sync-sa kubeconfig)..."
        kc "${hub_kc}" -n "${TENANT_SYNC_NAMESPACE}" create secret generic "${secret}" \
            --from-file="${TENANT_SYNC_KUBECONFIG_KEY}=${spoke_kc}" \
            --dry-run=client -o yaml | kc "${hub_kc}" apply -f - >/dev/null
        kc "${hub_kc}" -n "${TENANT_SYNC_NAMESPACE}" label secret "${secret}" \
            app.kubernetes.io/name=tenant-sync \
            app.kubernetes.io/component=spoke-kubeconfig \
            "multikueue.konflux-ci.dev/spoke=${spoke}" \
            --overwrite >/dev/null
    done
}

# Patch hub Konflux to enable multiKueueTenantSync with Secret refs for each spoke.
patch_hub_konflux_tenant_sync() {
    local hub_kc=$1
    shift
    local spoke refs first=1
    refs='['
    for spoke in "$@"; do
        [ "${first}" -eq 1 ] || refs+=','
        first=0
        refs+=$(printf '{"name":"tenant-sync-%s","key":"%s","spokeName":"%s"}' \
            "${spoke}" "${TENANT_SYNC_KUBECONFIG_KEY}" "${spoke}")
    done
    refs+=']'

    echo "Enabling multiKueueTenantSync on hub Konflux CR..."
    kc "${hub_kc}" patch konflux konflux --type merge -p "{
      \"spec\": {
        \"multiKueueTenantSync\": {
          \"enabled\": true,
          \"spec\": {
            \"spokeKubeconfigSecretRefs\": ${refs}
          }
        }
      }
    }"
}

wait_tenant_sync_ready() {
    local hub_kc=$1
    local waited=0 status="" op_img cj_img

    echo "Waiting for KonfluxMultiKueueTenantSync/${TENANT_SYNC_CHILD_CR_NAME} Ready..."
    until status=$(kc "${hub_kc}" get konfluxmultikueuetenantsync "${TENANT_SYNC_CHILD_CR_NAME}" \
            -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null) \
            && [ "${status}" = "True" ]; do
        if [ "${waited}" -ge 300 ]; then
            kc "${hub_kc}" get konfluxmultikueuetenantsync "${TENANT_SYNC_CHILD_CR_NAME}" -o yaml >&2 || true
            echo "ERROR: KonfluxMultiKueueTenantSync/${TENANT_SYNC_CHILD_CR_NAME} did not become Ready" >&2
            exit 1
        fi
        sleep 5
        waited=$((waited + 5))
    done

    echo "Waiting for CronJob ${TENANT_SYNC_NAMESPACE}/${TENANT_SYNC_CRONJOB_NAME}..."
    waited=0
    until kc "${hub_kc}" -n "${TENANT_SYNC_NAMESPACE}" get cronjob "${TENANT_SYNC_CRONJOB_NAME}" >/dev/null 2>&1; do
        if [ "${waited}" -ge 180 ]; then
            echo "ERROR: CronJob/${TENANT_SYNC_CRONJOB_NAME} not created in ${TENANT_SYNC_NAMESPACE}" >&2
            exit 1
        fi
        sleep 3
        waited=$((waited + 3))
    done

    op_img=$(kc "${hub_kc}" -n konflux-operator get deploy konflux-operator-controller-manager \
        -o jsonpath='{.spec.template.spec.containers[?(@.name=="manager")].image}')
    cj_img=$(kc "${hub_kc}" -n "${TENANT_SYNC_NAMESPACE}" get cronjob "${TENANT_SYNC_CRONJOB_NAME}" \
        -o jsonpath='{.spec.jobTemplate.spec.template.spec.containers[?(@.name=="tenantsync")].image}')
    if [ -z "${op_img}" ] || [ -z "${cj_img}" ] || [ "${op_img}" != "${cj_img}" ]; then
        echo "ERROR: tenant-sync CronJob image (${cj_img}) must match operator manager image (${op_img})" >&2
        exit 1
    fi
    echo "  CronJob image matches operator: ${cj_img}"
}

# After tenant sync is Ready: wait for hub MultiKueue pipelines-queue tenants to
# appear on each spoke, then RoleBind multikueue-sa-workload there so conformance
# builds in default-tenant can dispatch (CronJob is * * * * *; allow ~2m).
# Usage: wait_synced_tenants_and_bind_multikueue_workload <hub_kubeconfig> <spoke> [<spoke>...]
wait_synced_tenants_and_bind_multikueue_workload() {
    local hub_kc=$1
    shift
    local spoke_clusters=("$@")
    local ns spoke skc waited
    local -a pending_ns=()
    # Overridable so tests can force the timeout path without a 150s wait.
    local wait_limit=${TENANT_SYNC_SPOKE_WAIT_SECONDS:-150}
    local wait_poll=${TENANT_SYNC_SPOKE_POLL_SECONDS:-5}

    for ns in "${MULTIKUEUE_DISPATCH_NAMESPACES[@]}"; do
        [ "${ns}" = "multikueue-smoke" ] && continue
        if kc "${hub_kc}" get localqueue pipelines-queue -n "${ns}" >/dev/null 2>&1; then
            pending_ns+=("${ns}")
        fi
    done

    if [ "${#pending_ns[@]}" -eq 0 ]; then
        echo "No hub tenant pipelines-queue LocalQueues to wait for (skip spoke sync wait)."
        for spoke in "${spoke_clusters[@]}"; do
            apply_spoke_multikueue_workload_bindings "$(kubeconfig_path "${spoke}")"
        done
        return 0
    fi

    echo "Waiting for tenant sync to copy pipelines-queue to spokes (${pending_ns[*]})..."
    for spoke in "${spoke_clusters[@]}"; do
        skc="$(kubeconfig_path "${spoke}")"
        for ns in "${pending_ns[@]}"; do
            waited=0
            until kc "${skc}" get localqueue pipelines-queue -n "${ns}" >/dev/null 2>&1; do
                if [ "${waited}" -ge "${wait_limit}" ]; then
                    echo "ERROR: Spoke ${spoke} missing LocalQueue pipelines-queue in ${ns} after tenant sync wait" >&2
                    kc "${hub_kc}" get localqueue -n "${ns}" -o wide >&2 || true
                    kc "${skc}" get namespace "${ns}" -o yaml >&2 || true
                    kc "${skc}" get localqueue -n "${ns}" -o wide >&2 || true
                    exit 1
                fi
                sleep "${wait_poll}"
                waited=$((waited + wait_poll))
            done
            echo "  Spoke ${spoke}: ${ns}/pipelines-queue present"
        done
        apply_spoke_multikueue_workload_bindings "${skc}"
    done
}

# Kind-only: Secrets + enable component + wait for CronJob image co-location.
# Usage: enable_multikueue_tenant_sync <hub_kubeconfig> <spoke> [<spoke>...]
enable_multikueue_tenant_sync() {
    local hub_kc=$1
    shift
    [ "$#" -ge 1 ] || { echo "ERROR: enable_multikueue_tenant_sync needs at least one spoke" >&2; exit 1; }

    create_tenant_sync_spoke_secrets "${hub_kc}" "$@"
    patch_hub_konflux_tenant_sync "${hub_kc}" "$@"
    wait_tenant_sync_ready "${hub_kc}"
    wait_synced_tenants_and_bind_multikueue_workload "${hub_kc}" "$@"
}
