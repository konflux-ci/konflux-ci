#!/usr/bin/env bash
# Issue tekton-results-tls from konflux-issuer so Kind can verify Results TLS via
# proxy.tektonResults.caBundleSecretRef (konflux-e2e.yaml).
#
# No-op unless the live Konflux CR sets proxy.tektonResults.caBundleSecretRef
# (verified Results TLS). Requires konflux/konflux (call AFTER Ready); missing
# CR fails the script. Kind-only leaf replace: on OpenShift this script no-ops
# so infra/Pipelines keep owning Results TLS (when no dedicated CA is configured
# the proxy trusts the service CA).
#
# Usage: ensure-tekton-results-tls.sh [REPO_ROOT]
set -euo pipefail

REPO_ROOT="$(cd "${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}" && pwd)"
# shellcheck source=scripts/helpers/konflux-pki.sh
source "${REPO_ROOT}/scripts/helpers/konflux-pki.sh"

# Only replace Results TLS when the applied CR asked the proxy to verify it.
# Konflux must already exist (call after Ready); a missing CR is a hard error.
ca_bundle_name="$(kubectl get konflux konflux \
	-o jsonpath='{.spec.ui.spec.proxy.tektonResults.caBundleSecretRef.name}')"
if [[ -z "${ca_bundle_name}" ]]; then
	echo "Skipping Tekton Results TLS replace (proxy.tektonResults.caBundleSecretRef unset)" >&2
	exit 0
fi

# OpenShift: leave Results TLS to infra/Pipelines (not this Kind helper).
openshift_rc=0
konflux_pki_is_openshift || openshift_rc=$?
if [[ "${openshift_rc}" -eq 2 ]]; then
	echo "ERROR: refusing to modify tekton-results-tls" >&2
	exit 1
fi
if [[ "${openshift_rc}" -eq 0 ]]; then
	echo "Skipping Tekton Results TLS replace (OpenShift; leaf owned outside this script)" >&2
	exit 0
fi

if ! kubectl get namespace tekton-pipelines &>/dev/null; then
	echo "Skipping Tekton Results TLS replace (tekton-pipelines namespace not found)" >&2
	exit 0
fi

konflux_pki_wait_for_issuer || exit 1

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
for ((attempt = 1; attempt <= replace_attempts; attempt++)); do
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
#
# Do not use `kubectl rollout status` after delete: that waits for a Deployment
# rollout, not a pod recycle, and can return while old pods still terminate.
# Use the Deployment's own selector (fail loud if nothing matches — no name
# fallback that would mask a selector/label regression).
if kubectl get deployment tekton-results-api -n tekton-pipelines &>/dev/null; then
	selector="$(kubectl get deployment tekton-results-api -n tekton-pipelines \
		-o go-template="{{range \$k, \$v := .spec.selector.matchLabels}}{{\$k}}={{\$v}},{{end}}")"
	selector="${selector%,}"
	if [[ -z "${selector}" ]]; then
		echo "ERROR: deployment/tekton-results-api has an empty pod selector" >&2
		exit 1
	fi

	old_uids="$(kubectl get pods -n tekton-pipelines -l "${selector}" \
		-o jsonpath='{range .items[*]}{.metadata.uid}{"\n"}{end}')"
	if [[ -z "${old_uids}" ]]; then
		echo "ERROR: no pods matched deployment/tekton-results-api selector (${selector})" >&2
		exit 1
	fi

	echo "Recycling tekton-results-api pods to load the new certificate..." >&2
	kubectl delete pods -n tekton-pipelines -l "${selector}" --wait=false

	desired="$(kubectl get deployment tekton-results-api -n tekton-pipelines \
		-o jsonpath='{.spec.replicas}')"
	desired="${desired:-1}"
	recycled=0
	for ((_i = 1; _i <= 90; _i++)); do
		current_uids="$(kubectl get pods -n tekton-pipelines -l "${selector}" \
			-o jsonpath='{range .items[*]}{.metadata.uid}{"\n"}{end}')"
		old_still_present=0
		while IFS= read -r uid; do
			[[ -z "${uid}" ]] && continue
			if grep -qxF "${uid}" <<<"${current_uids}"; then
				old_still_present=1
				break
			fi
		done <<<"${old_uids}"

		ready="$(kubectl get deployment tekton-results-api -n tekton-pipelines \
			-o jsonpath='{.status.readyReplicas}')"
		ready="${ready:-0}"
		if [[ "${old_still_present}" -eq 0 && "${ready}" -ge "${desired}" ]]; then
			recycled=1
			break
		fi
		sleep 2
	done
	if [[ "${recycled}" -ne 1 ]]; then
		echo "ERROR: tekton-results-api pods did not recycle with the new certificate" >&2
		kubectl get pods -n tekton-pipelines -l "${selector}" -o wide >&2 || true
		exit 1
	fi
fi

echo "✓ Tekton Results TLS is issued by konflux-issuer" >&2
