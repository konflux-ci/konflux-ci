#!/bin/bash -e

script_path="$(dirname -- "${BASH_SOURCE[0]}")"

RETRY_COUNT="${RETRY_COUNT:-3}"
RETRY_SLEEP="${RETRY_SLEEP:-3}"

# Track deployment progress for failure reporting
COMPLETED_STEPS=()
CURRENT_STEP=""

# Print deployment status on failure
print_failure_status() {
    local exit_code=$?
    if [[ $exit_code -ne 0 && -n "$CURRENT_STEP" ]]; then
        echo "" >&2
        echo "❌ Deployment failed during: $CURRENT_STEP" >&2
        if [[ ${#COMPLETED_STEPS[@]} -gt 0 ]]; then
            echo "✅ Completed steps:" >&2
            for step in "${COMPLETED_STEPS[@]}"; do
                echo "   - $step" >&2
            done
        fi
        echo "" >&2
        echo "💡 The script is idempotent - you can re-run it after fixing the issue." >&2
    fi
}

trap print_failure_status EXIT

main() {
    echo "🔍 Checking requirements" >&2
    check_req
    echo "🧪 Testing PVC creation for default storage class" >&2
    test_pvc_binding
    echo "🌊 Deploying Konflux Dependencies" >&2
    deploy
    echo "⏳ Waiting for the dependencies to be ready" >&2
    "${script_path}/wait-for-all.sh"
}

check_req(){
    # declare the requirements
    local requirements=(kubectl openssl)
    local uninstalled_requirements=()
    local min_kubectl_version="v1.31.4"

    # check if requirements are installed
    for i in "${requirements[@]}"; do
        if ! command -v "$i" &> /dev/null; then
                if [ "$i" == "kubectl" ]; then
                    uninstalled_requirements+=("kubectl (${min_kubectl_version} or newer)")
                else
                    uninstalled_requirements+=("$i")
                fi
        else
                echo -e "$i is installed"
        fi
    done

    # check kubectl version
    if command -v kubectl &> /dev/null; then
        echo -e "Checking kubectl version"
        local kubectl_version
        kubectl_version=$(kubectl version --client 2>&1 | grep -oE 'v[0-9]+\.[0-9]+\.[0-9]+' | head -1)

        if [[ -z "$kubectl_version" ]]; then
            uninstalled_requirements+=("kubectl (${min_kubectl_version} or newer, found unknown)")
        else
            # Parse version components
            local min_major min_minor min_patch cur_major cur_minor cur_patch
            IFS='.' read -r min_major min_minor min_patch <<< "${min_kubectl_version#v}"
            IFS='.' read -r cur_major cur_minor cur_patch <<< "${kubectl_version#v}"

            # Compare using arithmetic
            if (( cur_major > min_major )) || \
               (( cur_major == min_major && cur_minor > min_minor )) || \
               (( cur_major == min_major && cur_minor == min_minor && cur_patch >= min_patch )); then
                echo -e "kubectl version ${kubectl_version} meets minimum requirement (${min_kubectl_version})"
            else
                uninstalled_requirements+=("kubectl (${min_kubectl_version} or newer, found ${kubectl_version})")
            fi
        fi
    fi

    if (( ${#uninstalled_requirements[@]} == 0 )); then
        echo -e "\nAll requirements are met\nContinue"
    else
        echo -e "\nSome requirements are missing, please install the following requirements first:"
        for req in "${uninstalled_requirements[@]}"; do
                echo "$req"
        done
        exit 1
    fi
}

deploy() {
    CURRENT_STEP="Cert Manager"
    echo "🔐 Deploying Cert Manager..." >&2
    deploy_cert_manager
    COMPLETED_STEPS+=("$CURRENT_STEP")

    CURRENT_STEP="Prometheus Operator CRDs"
    echo "📊 Deploying Prometheus Operator CRDs..." >&2
    deploy_prometheus_operator_crds
    COMPLETED_STEPS+=("$CURRENT_STEP")

    CURRENT_STEP="Trust Manager"
    echo "🤝 Deploying Trust Manager..." >&2
    deploy_trust_manager
    COMPLETED_STEPS+=("$CURRENT_STEP")

    CURRENT_STEP="Cluster Issuer"
    echo "📜 Setting up Cluster Issuer..." >&2
    deploy_cluster_issuer
    COMPLETED_STEPS+=("$CURRENT_STEP")

    CURRENT_STEP="Tekton"
    echo "🐱 Deploying Tekton..." >&2
    deploy_tekton
    COMPLETED_STEPS+=("$CURRENT_STEP")

    CURRENT_STEP="Smee"
    echo "🔄 Deploying Smee..." >&2
    deploy_smee
    COMPLETED_STEPS+=("$CURRENT_STEP")

    CURRENT_STEP="Admission policies"
    echo "🛡️  Deploying admission policies..." >&2
    deploy_admission_policies
    COMPLETED_STEPS+=("$CURRENT_STEP")

    CURRENT_STEP="Konflux Info"
    echo "📋 Deploying Konflux Info..." >&2
    deploy_konflux_info
    COMPLETED_STEPS+=("$CURRENT_STEP")

    CURRENT_STEP="Quay"
    echo "🐳 Deploying Quay..." >&2
    deploy_quay
    COMPLETED_STEPS+=("$CURRENT_STEP")

    # Clear current step on success
    CURRENT_STEP=""
}

collect_storage_diagnostics() {
    local context="${1:-}"
    local verbose="${2:-false}"
    echo "" >&2
    echo "=== Storage Diagnostics ${context} ===" >&2

    echo "--- Storage Classes ---" >&2
    kubectl get storageclass -o wide 2>&1 || true

    # OpenShift-specific diagnostics (skip on non-OpenShift platforms)
    if kubectl get namespace openshift-cluster-csi-drivers &>/dev/null; then
        echo "" >&2
        echo "--- CSI Driver Pods (openshift-cluster-csi-drivers) ---" >&2
        kubectl get pods -n openshift-cluster-csi-drivers 2>&1 || true

        if [[ "$verbose" == "true" ]]; then
            echo "" >&2
            echo "--- AWS EBS CSI Driver Controller Logs (last 100 lines) ---" >&2
            kubectl logs -n openshift-cluster-csi-drivers -l app=aws-ebs-csi-driver-controller --tail=100 2>&1 || true
        fi
    fi

    if kubectl get pvc/test-pvc -n test-pvc-ns &>/dev/null; then
        echo "" >&2
        echo "--- Test PVC Description (includes events) ---" >&2
        kubectl describe pvc/test-pvc -n test-pvc-ns 2>&1 || true
    fi

    echo "=== End Storage Diagnostics ===" >&2
    echo "" >&2
}

test_pvc_binding(){
    local pvc_resources="${script_path}/dependencies/pre-deployment-pvc-binding"
    echo "Creating PVC from '$pvc_resources' using the cluster's default storage class"

    # Capture initial storage state before test (brief)
    collect_storage_diagnostics "(Initial State)" "false"

    sleep 10  # Retries are not enough to ensure the default SA is created, see https://github.com/konflux-ci/konflux-ci/issues/161
    retry "Error while creating pre-deployment-pvc-binding" kubectl apply -k "${pvc_resources}"

    # Try to wait for PVC binding, capture full diagnostics on failure
    # The {status.phase} below is a literal jsonpath expression, not brace expansion
    # (no comma/range inside the braces, so bash leaves it untouched).
    # shellcheck disable=SC1083
    if ! retry "Test PVC unable to bind on default storage class" \
          kubectl wait --for=jsonpath={status.phase}=Bound pvc/test-pvc -n test-pvc-ns --timeout=20s; then
        collect_storage_diagnostics "(Failure State)" "true"
        # Clean up before exiting
        kubectl delete -k "$pvc_resources" 2>/dev/null || true
        return 1
    fi

    kubectl delete -k "$pvc_resources"
    echo "PVC binding successfull"
}

wait_for_chains_signing_secret() {
    local namespace="$1"
    echo "  ⏳ Waiting for tekton-chains-signing-secret Job in ${namespace}..." >&2
    if ! retry "tekton-chains-signing-secret Job did not complete in ${namespace}" \
          kubectl wait --for=condition=complete job/tekton-chains-signing-secret -n "${namespace}" --timeout=120s; then
        kubectl logs -n "${namespace}" -l job-name=tekton-chains-signing-secret --tail=50 >&2 || true
        return 1
    fi
}

deploy_tekton() {
    : "${USE_OPENSHIFT_PIPELINES:=false}"
    if [[ "${USE_OPENSHIFT_PIPELINES}" == "true" ]]; then
        echo "  🐱 Installing Tekton via OpenShift Pipelines Operator..." >&2
        deploy_openshift_pipelines
    else
        echo "  🐱 Installing Tekton via upstream Operator..." >&2
        deploy_upstream_tekton
    fi
}

_osp_installplan_csvs() {
    local sub_ns="$1"
    local plan_name="$2"
    kubectl get installplan "${plan_name}" -n "${sub_ns}" \
        -o jsonpath='{.spec.clusterServiceVersionNames[*]}' 2>/dev/null || true
}

_osp_installplan_targets_csv() {
    local sub_ns="$1"
    local plan_name="$2"
    local expected_csv="$3"
    local csvs
    csvs="$(_osp_installplan_csvs "${sub_ns}" "${plan_name}")"
    [[ " ${csvs} " == *" ${expected_csv} "* ]]
}

_osp_dump_install_diagnostics() {
    local sub_ns="$1"
    local sub_name="$2"
    echo "ERROR: Subscription ${sub_ns}/${sub_name}:" >&2
    kubectl get subscription "${sub_name}" -n "${sub_ns}" -o yaml >&2 || true
    echo "ERROR: InstallPlans in ${sub_ns}:" >&2
    kubectl get installplan -n "${sub_ns}" -o wide >&2 || true
}

_osp_installplan_heartbeat() {
    local sub_ns="$1"
    local sub_name="$2"
    local waited="$3"
    local timeout="$4"
    local ref state cond_type cond_reason cond_msg
    ref="$(kubectl get subscription "${sub_name}" -n "${sub_ns}" \
        -o jsonpath='{.status.installPlanRef.name}' 2>/dev/null || true)"
    state="$(kubectl get subscription "${sub_name}" -n "${sub_ns}" \
        -o jsonpath='{.status.state}' 2>/dev/null || true)"
    cond_type="$(kubectl get subscription "${sub_name}" -n "${sub_ns}" \
        -o jsonpath='{.status.conditions[-1:].type}' 2>/dev/null || true)"
    cond_reason="$(kubectl get subscription "${sub_name}" -n "${sub_ns}" \
        -o jsonpath='{.status.conditions[-1:].reason}' 2>/dev/null || true)"
    cond_msg="$(kubectl get subscription "${sub_name}" -n "${sub_ns}" \
        -o jsonpath='{.status.conditions[-1:].message}' 2>/dev/null || true)"
    echo "  ⏳ Still waiting for InstallPlan (${waited}s/${timeout}s):" \
         "installPlanRef=${ref:-<none>} state=${state:-<none>}" \
         "condition=${cond_type:-<none>}/${cond_reason:-<none>}: ${cond_msg:-<none>}" >&2
}

approve_openshift_pipelines_installplan() {
    # With installPlanApproval: Manual, OLM leaves the InstallPlan unapproved.
    # Only approve the plan that installs Subscription.spec.startingCSV.
    local sub_ns=openshift-operators
    local sub_name=openshift-pipelines-operator
    local timeout=300
    local heartbeat_every=30
    local waited=0
    local expected_csv
    local plan=""

    expected_csv="$(kubectl get subscription "${sub_name}" -n "${sub_ns}" \
        -o jsonpath='{.spec.startingCSV}' 2>/dev/null || true)"
    if [[ -z "${expected_csv}" ]]; then
        echo "ERROR: Subscription ${sub_ns}/${sub_name} has no spec.startingCSV;" \
             "refusing to approve an unbound InstallPlan" >&2
        return 1
    fi
    echo "  ✅ Approving OpenShift Pipelines InstallPlan for startingCSV=${expected_csv}..." >&2

    until [[ -n "${plan}" ]]; do
        if [[ $waited -ge $timeout ]]; then
            echo "ERROR: Timed out after ${timeout}s waiting for an InstallPlan" \
                 "targeting startingCSV=${expected_csv}" >&2
            _osp_dump_install_diagnostics "${sub_ns}" "${sub_name}"
            return 1
        fi

        local ref
        ref="$(kubectl get subscription "${sub_name}" -n "${sub_ns}" \
            -o jsonpath='{.status.installPlanRef.name}' 2>/dev/null || true)"
        if [[ -n "${ref}" ]]; then
            if _osp_installplan_targets_csv "${sub_ns}" "${ref}" "${expected_csv}"; then
                plan="${ref}"
                break
            fi

            local csvs
            csvs="$(_osp_installplan_csvs "${sub_ns}" "${ref}")"
            if [[ -n "${csvs}" ]]; then
                echo "ERROR: Subscription ${sub_name} InstallPlan ${ref} targets" \
                     "[${csvs}], expected startingCSV=${expected_csv}" >&2
                _osp_dump_install_diagnostics "${sub_ns}" "${sub_name}"
                return 1
            fi
        fi

        sleep 5
        waited=$((waited + 5))
        if (( waited % heartbeat_every == 0 )); then
            _osp_installplan_heartbeat "${sub_ns}" "${sub_name}" "${waited}" "${timeout}"
        fi
    done

    local approved
    approved="$(kubectl get installplan "${plan}" -n "${sub_ns}" \
        -o jsonpath='{.spec.approved}')"
    if [[ "${approved}" == "true" ]]; then
        echo "  ℹ️  InstallPlan ${plan} already approved for ${expected_csv}" >&2
        return 0
    fi

    echo "  ✅ Approving InstallPlan ${plan} for ${expected_csv}" >&2
    if ! kubectl patch installplan "${plan}" -n "${sub_ns}" \
          --type merge -p '{"spec":{"approved":true}}'; then
        echo "ERROR: Failed to patch InstallPlan ${plan} to approved=true" \
             "(startingCSV=${expected_csv})" >&2
        return 1
    fi

    approved="$(kubectl get installplan "${plan}" -n "${sub_ns}" \
        -o jsonpath='{.spec.approved}')"
    if [[ "${approved}" != "true" ]]; then
        echo "ERROR: InstallPlan ${plan} still not approved after patch" \
             "(startingCSV=${expected_csv})" >&2
        return 1
    fi
}

deploy_openshift_pipelines() {
    # Install OpenShift Pipelines Operator via OLM
    kubectl apply -k "${script_path}/dependencies/openshift-pipelines-subscription"
    approve_openshift_pipelines_installplan

    # Wait for TektonConfig CRD to be available (timeout: 10 minutes)
    echo "  ⏳ Waiting for TektonConfig CRD..." >&2
    local crd_timeout=600
    local crd_waited=0
    until kubectl get crd tektonconfigs.operator.tekton.dev &>/dev/null; do
        if [[ $crd_waited -ge $crd_timeout ]]; then
            echo "ERROR: TektonConfig CRD not available after ${crd_timeout}s" >&2
            exit 1
        fi
        sleep 10
        crd_waited=$((crd_waited + 10))
    done

    # Wait for TektonConfig resource to be created (timeout: 10 minutes)
    echo "  ⏳ Waiting for TektonConfig to be ready..." >&2
    local config_timeout=600
    local config_waited=0
    until kubectl get tektonconfig config &>/dev/null; do
        if [[ $config_waited -ge $config_timeout ]]; then
            echo "ERROR: TektonConfig resource not created after ${config_timeout}s" >&2
            exit 1
        fi
        sleep 10
        config_waited=$((config_waited + 10))
    done
    retry "TektonConfig did not become ready within the allocated time" \
          kubectl wait --for=condition=Ready tektonconfig/config --timeout=600s

    # Wait for Tekton webhook services (timeout: 5 minutes)
    echo "  ⏳ Waiting for Tekton webhook services..." >&2
    local webhook_timeout=300
    local webhook_waited=0
    until kubectl get service tekton-operator-proxy-webhook -n openshift-pipelines &>/dev/null; do
        if [[ $webhook_waited -ge $webhook_timeout ]]; then
            echo "ERROR: Tekton webhook service not available after ${webhook_timeout}s" >&2
            exit 1
        fi
        sleep 10
        webhook_waited=$((webhook_waited + 10))
    done
    retry "Tekton webhook did not become available within the allocated time" \
          kubectl wait --for=condition=Available deployment/tekton-operator-proxy-webhook -n openshift-pipelines --timeout=120s

    echo "  ⚙️  Configuring Tekton..." >&2
    retry "kubectl apply -k ${script_path}/dependencies/tekton-config-ocp" \
          "The Tekton Config resource was not updated within the allocated time"
    retry "kubectl wait --for=condition=Ready tektonconfig/config --timeout=120s" \
          "TektonConfig did not reconcile after update within the allocated time"

    # Apply Tekton Chains RBAC for OpenShift Pipelines (uses openshift-pipelines namespace)
    echo "  🔐 Setting up Tekton Chains RBAC..." >&2
    kubectl apply -k "${script_path}/dependencies/tekton-chains-rbac-ocp"
    wait_for_chains_signing_secret openshift-pipelines

    echo "  ✅ OpenShift Pipelines is ready!" >&2
}

deploy_upstream_tekton() {
    # Operator
    kubectl apply -k "${script_path}/dependencies/tekton-operator"
    retry "Tekton Operator did not become available within the allocated time" \
          kubectl wait --for=condition=Ready -l app=tekton-operator -n tekton-operator pod --timeout=240s
    # Wait for the operator to create configs for the first time before applying configs
    retry "Tekton Config resource was not created within the allocated time" \
          kubectl wait --for=condition=Ready tektonconfig/config --timeout=360s
    echo "  ⚙️  Configuring Tekton..." >&2
    retry "The Tekton Config resource was not updated within the allocated time" \
          kubectl apply -k "${script_path}/dependencies/tekton-config"

    # Wait for the operator to reconcile after applying the configs.
    # PAC is deployed by the Tekton operator via TektonConfig pipelinesAsCode.enable: true;
    # on a cold image cache the new pods may take longer than 60s to start.
    retry "TektonConfig did not become ready after config update" \
          kubectl wait --for=condition=Ready tektonconfig/config --timeout=120s

    echo "  🔐 Setting up Tekton Chains RBAC..." >&2
    kubectl apply -k "${script_path}/dependencies/tekton-chains-rbac"
    wait_for_chains_signing_secret tekton-pipelines
    # Results TLS from konflux-issuer runs after Konflux Ready (issuer is
    # operator-managed; see scripts/ensure-tekton-results-tls.sh).
}

deploy_cert_manager() {
    : "${USE_OPENSHIFT_CERTMANAGER:=false}"
    if [[ "${USE_OPENSHIFT_CERTMANAGER}" == "true" ]]; then
        deploy_openshift_certmanager
    else
        deploy_upstream_certmanager
    fi
}

deploy_openshift_certmanager() {
    echo "  🔐 Installing cert-manager via Red Hat Operator..." >&2
    # Install cert-manager Operator via OLM (requires Namespace + OperatorGroup + Subscription)
    kubectl apply -k "${script_path}/dependencies/cert-manager-subscription"

    # Wait for cert-manager CRDs to be available (timeout: 10 minutes)
    echo "  ⏳ Waiting for cert-manager CRDs..." >&2
    local crd_timeout=600
    local crd_waited=0
    until kubectl get crd certificates.cert-manager.io &>/dev/null; do
        if [[ $crd_waited -ge $crd_timeout ]]; then
            echo "ERROR: cert-manager CRDs not available after ${crd_timeout}s" >&2
            exit 1
        fi
        sleep 10
        crd_waited=$((crd_waited + 10))
    done

    # Wait for cert-manager deployments to be ready (timeout: 10 minutes)
    echo "  ⏳ Waiting for cert-manager to be ready..." >&2
    local deploy_timeout=600
    local deploy_waited=0
    until kubectl get deployment cert-manager -n cert-manager &>/dev/null; do
        if [[ $deploy_waited -ge $deploy_timeout ]]; then
            echo "ERROR: cert-manager deployment not created after ${deploy_timeout}s" >&2
            exit 1
        fi
        sleep 10
        deploy_waited=$((deploy_waited + 10))
    done
    retry "cert-manager did not become available within the allocated time" \
          kubectl wait --for=condition=Available --timeout=300s deployment -l app.kubernetes.io/instance=cert-manager -n cert-manager

    # Wait for CA bundle to be injected into webhook configuration
    # The x509 errors occur when the API server doesn't have the CA bundle to verify the webhook's certificate.
    # cert-manager's cainjector component populates this field once the webhook certificate is ready.
    echo "  ⏳ Waiting for cert-manager webhook CA bundle..." >&2
    local webhook_timeout=120
    local webhook_waited=0
    until kubectl get validatingwebhookconfiguration cert-manager-webhook \
        -o jsonpath='{.webhooks[0].clientConfig.caBundle}' 2>/dev/null | grep -q .; do
        if [[ $webhook_waited -ge $webhook_timeout ]]; then
            echo "ERROR: cert-manager webhook CA bundle not ready after ${webhook_timeout}s" >&2
            exit 1
        fi
        sleep 5
        webhook_waited=$((webhook_waited + 5))
    done

    # Wait for webhook service to have endpoints
    # The "no endpoints available" error occurs when the webhook pods aren't registered yet.
    echo "  ⏳ Waiting for cert-manager webhook endpoints..." >&2
    webhook_waited=0
    until kubectl get endpoints cert-manager-webhook -n cert-manager \
        -o jsonpath='{.subsets[0].addresses}' 2>/dev/null | grep -q .; do
        if [[ $webhook_waited -ge $webhook_timeout ]]; then
            echo "ERROR: cert-manager webhook endpoints not ready after ${webhook_timeout}s" >&2
            exit 1
        fi
        sleep 5
        webhook_waited=$((webhook_waited + 5))
    done

    echo "  ✅ Red Hat cert-manager Operator is ready!" >&2
}

deploy_upstream_certmanager() {
    kubectl apply -k "${script_path}/dependencies/cert-manager"
    sleep 5  # Allow cert-manager Deployments to be created before kubectl wait
    retry "Cert manager did not become available within the allocated time" \
          kubectl wait --for=condition=Available --timeout=120s deployment -l app.kubernetes.io/instance=cert-manager -n cert-manager
}

deploy_prometheus_operator_crds() {
    if kubectl get crd servicemonitors.monitoring.coreos.com &>/dev/null; then
        echo "⏭️  Skipping Prometheus Operator CRDs (ServiceMonitor CRD already present)" >&2
        return 0
    fi
    : "${SKIP_PROMETHEUS_OPERATOR_CRDS:=false}"
    if [[ "${SKIP_PROMETHEUS_OPERATOR_CRDS}" == "true" ]]; then
        echo "⏭️  Skipping Prometheus Operator CRDs (SKIP_PROMETHEUS_OPERATOR_CRDS=true)" >&2
        return 0
    fi
    echo "📊 Installing Prometheus Operator ServiceMonitor CRD..." >&2
    kubectl apply -k "${script_path}/dependencies/prometheus-operator-crds"
}

deploy_trust_manager() {
    : "${SKIP_TRUST_MANAGER:=false}"
    if [[ "${SKIP_TRUST_MANAGER}" == "true" ]]; then
        echo "⏭️  Skipping Trust Manager deployment (not needed on OpenShift)" >&2
        return 0
    fi
    kubectl apply -k "${script_path}/dependencies/trust-manager"
    sleep 5  # Allow trust-manager Pods to be created before kubectl wait
    retry "Trust manager did not become available within the allocated time" \
          kubectl wait --for=condition=Ready --timeout=60s -l app.kubernetes.io/instance=trust-manager -n cert-manager pod
}

deploy_cluster_issuer() {
    : "${SKIP_CLUSTER_ISSUER:=false}"
    if [[ "${SKIP_CLUSTER_ISSUER}" == "true" ]]; then
        echo "⏭️  Skipping Cluster Issuer deployment (managed by operator)" >&2
        return 0
    fi
    kubectl apply -k "${script_path}/dependencies/cluster-issuer"
}

deploy_smee() {
    : "${SKIP_SMEE:=false}"
    if [[ "${SKIP_SMEE}" == "true" ]]; then
        echo "⏭️  Skipping Smee deployment (not needed for OCP CI)" >&2
        return 0
    fi
    local patch="${script_path}/dependencies/smee/smee-channel-id.yaml"
    if [ ! -f "$patch" ]; then
        echo "Randomizing smee-channel ID"
        local channel_id
        local placeholder=CHANNELID
        local template="${script_path}/dependencies/smee/smee-channel-id.tpl"
        channel_id="$(head -c 30 /dev/random | base64 | tr -dc 'a-zA-Z0-9')"
        sed "s/$placeholder/$channel_id/g" "$template" > "$patch"
    fi
    kubectl apply -k "${script_path}/dependencies/smee"

    if [[ "${USE_OPENSHIFT_PIPELINES:-false}" == "true" ]]; then
        echo "  🔧 Patching smee-client for OpenShift Pipelines namespace..." >&2
        kubectl set env deployment/gosmee-client -n smee-client -c health-check-sidecar \
            DOWNSTREAM_SERVICE_URL="http://pipelines-as-code-controller.openshift-pipelines.svc.cluster.local:8080"
    fi
}

deploy_admission_policies() {
    # In-process MutatingAdmissionPolicy (stable in Kubernetes 1.36+; Kind 0.32 default).
    # Older clusters (e.g. some OpenShift minors) may lack the API — skip with a warning.
    if ! kubectl api-resources --api-group=admissionregistration.k8s.io 2>/dev/null | grep -q '^mutatingadmissionpolicies'; then
        echo "  ⚠️  MutatingAdmissionPolicy API not available; skipping CI admission policies" >&2
        # So COMPLETED_STEPS does not look like policies were applied.
        CURRENT_STEP="Admission policies (skipped)"
        return 0
    fi
    # Default SET_SKIP_CHECKS=false: reduce-tekton only (pipeline security checks remain on).
    # SET_SKIP_CHECKS=true also applies set-skip-checks-parameter (e.g. GHA operator e2e).
    : "${SET_SKIP_CHECKS:=false}"
    local policy_dir="${script_path}/dependencies/admission-policies/policy"
    if [[ "${SET_SKIP_CHECKS}" == "true" ]]; then
        policy_dir="${script_path}/dependencies/admission-policies/policy-with-skip-checks-mutation"
    fi
    echo "  🛡️  Applying MutatingAdmissionPolicies from ${policy_dir}" >&2
    retry "Failed to apply MutatingAdmissionPolicies" \
          kubectl apply -k "${policy_dir}"
}

deploy_konflux_info() {
    : "${SKIP_KONFLUX_INFO:=false}"
    if [[ "${SKIP_KONFLUX_INFO}" == "true" ]]; then
        echo "⏭️  Skipping Konflux Info deployment (managed by operator)" >&2
        return 0
    fi
    kubectl apply -k "${script_path}/dependencies/konflux-info"
}

deploy_quay() {
    : "${SKIP_QUAY:=true}"
    if [[ "${SKIP_QUAY}" == "true" ]]; then
        echo "⏭️  Skipping Quay deployment" >&2
        return 0
    fi
    kubectl apply -k "${script_path}/dependencies/quay"

    local POSTGRES_PASSWORD
    if ! kubectl get secret quay-postgres-creds -n quay &>/dev/null; then
        echo "🔑 Creating quay-postgres-creds secret" >&2
        POSTGRES_PASSWORD="$(openssl rand -base64 20 | tr '+/' '-_' | tr -d '\n' | tr -d '=')"
        kubectl create secret generic quay-postgres-creds \
            --namespace=quay \
            --from-literal=password="$POSTGRES_PASSWORD"
    else
        POSTGRES_PASSWORD="$(kubectl get secret quay-postgres-creds -n quay \
            -o jsonpath='{.data.password}' | base64 -d)"
    fi

    if ! kubectl get secret quay-config -n quay &>/dev/null; then
        echo "🔑 Creating quay-config secret" >&2
        local DATABASE_SECRET_KEY SECRET_KEY config
        DATABASE_SECRET_KEY="$(openssl rand -hex 16)"
        SECRET_KEY="$(openssl rand -hex 16)"
        config="$(sed -e "s|\${POSTGRES_PASSWORD}|${POSTGRES_PASSWORD}|g" \
                      -e "s|\${DATABASE_SECRET_KEY}|${DATABASE_SECRET_KEY}|g" \
                      -e "s|\${SECRET_KEY}|${SECRET_KEY}|g" \
                      "${script_path}/dependencies/quay/quay-config.yaml.tpl")"
        kubectl create secret generic quay-config \
            --namespace=quay \
            --from-literal=config.yaml="$config"
    fi

    retry "Quay Postgres did not become available within the allocated time" \
          kubectl wait --for=condition=Ready --timeout=240s -n quay -l app=quay-postgres pod
    retry "Quay Redis did not become available within the allocated time" \
          kubectl wait --for=condition=Ready --timeout=240s -n quay -l app=quay-redis pod
    retry "Quay did not become available within the allocated time" \
          kubectl wait --for=condition=Ready --timeout=240s -n quay -l app=quay pod

    init_quay_admin
}

init_quay_admin() {
    : "${SKIP_QUAY_ADMIN_INIT:=false}"
    if [[ "${SKIP_QUAY_ADMIN_INIT}" == "true" ]]; then
        echo "⏭️  Skipping Quay admin initialization" >&2
        return 0
    fi

    for cmd in curl jq; do
        if ! command -v "$cmd" &>/dev/null; then
            echo "❌ '$cmd' is required for Quay admin initialization but not found" >&2
            return 1
        fi
    done

    if kubectl get secret quay-admin-token -n quay &>/dev/null; then
        echo "✅ Quay admin already initialized (quay-admin-token secret exists)" >&2
        return 0
    fi

    echo "👤 Initializing Quay admin user..." >&2

    local ADMIN_USER="quayadmin"
    local ADMIN_PASSWORD="password"  # gitleaks:allow -- throwaway ephemeral Kind cluster credential
    local ADMIN_EMAIL="admin@local.dev"

    local QUAY_URL="https://localhost:8443"

    echo "⏳ Waiting for Quay API to be reachable from host..." >&2
    local i
    for i in $(seq 1 30); do
        if curl -4 -sk --connect-timeout 2 "${QUAY_URL}/health/instance" 2>/dev/null \
            | grep -q '"status_code":200'; then
            echo "✅ Quay API is reachable" >&2
            break
        fi
        if [[ "$i" -eq 30 ]]; then
            echo "❌ Quay API not reachable from host within 60s" >&2
            return 1
        fi
        sleep 2
    done

    echo "📡 Creating admin user '${ADMIN_USER}'..." >&2
    local INIT_RESPONSE
    INIT_RESPONSE=$(curl -4 -sk --connect-timeout 10 -X POST "${QUAY_URL}/api/v1/user/initialize" \
        -H "Content-Type: application/json" \
        -d "{
            \"username\": \"${ADMIN_USER}\",
            \"password\": \"${ADMIN_PASSWORD}\",
            \"email\": \"${ADMIN_EMAIL}\",
            \"access_token\": true
        }")

    local TOKEN
    if echo "$INIT_RESPONSE" | jq -e '.access_token' &>/dev/null; then
        TOKEN=$(echo "$INIT_RESPONSE" | jq -r '.access_token')
        echo "✅ Admin user '${ADMIN_USER}' created" >&2
    else
        echo "❌ Failed to create admin: $(echo "$INIT_RESPONSE" | jq -r '.message // "unknown"')" >&2
        echo "❌ Response: ${INIT_RESPONSE}" >&2
        return 1
    fi

    kubectl create secret generic quay-admin-token --namespace=quay \
        --from-literal=token="${TOKEN}" \
        --from-literal=username="${ADMIN_USER}" \
        --from-literal=password="${ADMIN_PASSWORD}"
    echo "🔑 Admin token stored in secret 'quay-admin-token' in namespace 'quay'" >&2
}

retry() {
    local msg="$1"
    local i
    shift
    for ((i = 1; i <= RETRY_COUNT; i++)); do
        local ret=0
        "$@" || ret="$?"
        if [[ "$ret" -eq 0 ]]; then
            return 0
        fi
        if [[ "$i" -lt "${RETRY_COUNT}" ]]; then
            echo "🔄 Retrying command (attempt $((i+1))/${RETRY_COUNT})..." >&2
            sleep "${RETRY_SLEEP}"
        fi
    done

    echo "$*: ${msg}."
    return "$ret"
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    main "$@"
fi
