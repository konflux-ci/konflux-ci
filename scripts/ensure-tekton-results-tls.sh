#!/usr/bin/env bash
# Issue tekton-results-tls from konflux-issuer so Kind can verify Results TLS via
# proxy.tektonResults.caBundleSecretRef (konflux-e2e.yaml).
#
# Run AFTER Konflux is Ready (operator createClusterIssuer has created
# konflux-issuer). OpenShift Pipelines uses the service CA instead — no-op there.
#
# Usage: ensure-tekton-results-tls.sh [REPO_ROOT]
set -euo pipefail

REPO_ROOT="$(cd "${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}" && pwd)"

# OpenShift: Results is covered by the service CA; leave the operator/Pipelines Secret alone.
# Fail closed if the platform probe fails — an empty/erroring probe must not look like Kind
# and delete a service-CA-owned Results Secret.
api_resources_out=""
if ! api_resources_out="$(kubectl api-resources --api-group=route.openshift.io -o name 2>/dev/null)"; then
	echo "ERROR: failed to probe route.openshift.io; refusing to modify tekton-results-tls" >&2
	exit 1
fi
if grep -q 'routes.route.openshift.io' <<<"${api_resources_out}"; then
	echo "Skipping Tekton Results TLS replace (OpenShift service CA)" >&2
	exit 0
fi

if ! kubectl get namespace tekton-pipelines &>/dev/null; then
	echo "Skipping Tekton Results TLS replace (tekton-pipelines namespace not found)" >&2
	exit 0
fi

echo "Waiting for konflux-issuer (operator-managed cluster PKI)..." >&2
for _ in $(seq 1 60); do
	if kubectl get clusterissuer konflux-issuer &>/dev/null &&
		kubectl get secret konflux-ca-secret -n cert-manager &>/dev/null; then
		break
	fi
	sleep 2
done
if ! kubectl get clusterissuer konflux-issuer &>/dev/null; then
	echo "ERROR: clusterissuer/konflux-issuer not found after waiting" >&2
	echo "       Ensure Konflux createClusterIssuer has reconciled." >&2
	exit 1
fi
if ! kubectl get secret konflux-ca-secret -n cert-manager &>/dev/null; then
	echo "ERROR: secret/konflux-ca-secret in cert-manager not found after waiting" >&2
	exit 1
fi

echo "Issuing Tekton Results TLS from konflux-issuer..." >&2
kubectl apply -k "${REPO_ROOT}/dependencies/tekton-results"

# Tekton Operator mints a self-signed leaf when the Secret is missing and does
# not rotate it. cert-manager will not overwrite a Secret it does not own. If the
# Tekton Operator wins the race after we delete, drop the Secret again until the
# Certificate is Ready (cert-manager owned).
tekton_results_tls_owned_by_cert_manager() {
	local owned_by
	owned_by="$(kubectl get secret tekton-results-tls -n tekton-pipelines \
		-o jsonpath='{.metadata.annotations.cert-manager\.io/certificate-name}' 2>/dev/null || true)"
	[[ -n "${owned_by}" ]]
}

replace_attempts=6
for attempt in $(seq 1 "${replace_attempts}"); do
	if kubectl wait --for=condition=Ready \
		certificate/tekton-results-api -n tekton-pipelines --timeout=20s 2>/dev/null; then
		break
	fi
	if tekton_results_tls_owned_by_cert_manager; then
		# Issued but status not Ready yet; keep waiting on the next iteration.
		continue
	fi
	echo "Replacing non-cert-manager tekton-results-tls (attempt ${attempt}/${replace_attempts})..." >&2
	kubectl delete secret tekton-results-tls -n tekton-pipelines --ignore-not-found
	sleep 2
done

if ! kubectl wait --for=condition=Ready \
	certificate/tekton-results-api -n tekton-pipelines --timeout=120s; then
	echo "ERROR: certificate/tekton-results-api did not become Ready" >&2
	kubectl describe certificate tekton-results-api -n tekton-pipelines >&2 || true
	exit 1
fi
if ! tekton_results_tls_owned_by_cert_manager; then
	echo "ERROR: tekton-results-tls is Ready path but not owned by cert-manager" >&2
	exit 1
fi

# Results loads TLS at process start and the Tekton Operator owns the
# Deployment, so rollout-restart annotations may not stick. Delete pods to
# remount tekton-results-tls and pick up the konflux-issuer leaf.
if kubectl get deployment tekton-results-api -n tekton-pipelines &>/dev/null; then
	echo "Recycling tekton-results-api pods to load the new certificate..." >&2
	kubectl delete pods -n tekton-pipelines -l app.kubernetes.io/name=tekton-results-api --wait=false 2>/dev/null || true
	# Label selectors vary by operator version; fall back to name match.
	while IFS= read -r pod; do
		[[ "${pod}" == pod/tekton-results-api-* ]] || continue
		kubectl delete -n tekton-pipelines "${pod}" --wait=false 2>/dev/null || true
	done < <(kubectl get pods -n tekton-pipelines -o name 2>/dev/null)
	kubectl rollout status deployment/tekton-results-api -n tekton-pipelines --timeout=180s
fi

echo "✓ Tekton Results TLS is issued by konflux-issuer" >&2
