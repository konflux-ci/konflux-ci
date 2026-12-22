# shellcheck shell=bash
# Shared Kind / OpenShift helpers for konflux-issuer TLS wiring.
# Sourced by ensure-*.sh scripts; do not execute directly.
#
# Conventions match dependencies/tekton-results/certificate.yaml and the
# Kind echo Certificates in test/go-tests/echo_konflux_tls.go.

# konflux_pki_is_openshift: 0 if route.openshift.io is present, 1 otherwise.
# Fail closed on probe errors so an empty/erroring probe never looks like Kind.
konflux_pki_is_openshift() {
	local api_resources_out=""
	if ! api_resources_out="$(kubectl api-resources --api-group=route.openshift.io -o name 2>/dev/null)"; then
		echo "ERROR: failed to probe route.openshift.io" >&2
		return 2
	fi
	if grep -q 'routes.route.openshift.io' <<<"${api_resources_out}"; then
		return 0
	fi
	return 1
}

# konflux_pki_wait_for_issuer: wait for ClusterIssuer/konflux-issuer and
# Secret/konflux-ca-secret in cert-manager. Prints to stderr; returns 1 on timeout.
konflux_pki_wait_for_issuer() {
	local _i
	echo "Waiting for konflux-issuer (operator-managed cluster PKI)..." >&2
	for ((_i = 1; _i <= 60; _i++)); do
		if kubectl get clusterissuer konflux-issuer &>/dev/null &&
			kubectl get secret konflux-ca-secret -n cert-manager &>/dev/null; then
			return 0
		fi
		sleep 2
	done
	if ! kubectl get clusterissuer konflux-issuer &>/dev/null; then
		echo "ERROR: clusterissuer/konflux-issuer not found after waiting" >&2
		echo "       Ensure Konflux createClusterIssuer has reconciled." >&2
		return 1
	fi
	if ! kubectl get secret konflux-ca-secret -n cert-manager &>/dev/null; then
		echo "ERROR: secret/konflux-ca-secret in cert-manager not found after waiting" >&2
		return 1
	fi
	return 0
}
