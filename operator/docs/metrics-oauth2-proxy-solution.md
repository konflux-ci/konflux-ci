# Metrics oauth2-proxy sidecar solution

## Goal

Run a dedicated `oauth2-proxy` instance for UI metrics authorization without
changing the existing Dex-backed UI login flow or exposing another Service
port.

## Changes

1. **Add the sidecar to the upstream proxy Deployment.**
   In `upstream-kustomizations/ui/core/proxy/proxy.yaml`, add a container named
   `oauth2-proxy-metrics` using the pinned
   `registry.access.redhat.com/hi/oauth2-proxy` image. Configure it to listen
   only on `127.0.0.1:6001`. Do not add a `hostPort`, a Service port, or a new
   externally reachable listener.

2. **Configure the metrics container independently.**
   Add a `buildMetricsOAuth2ProxyOptions` helper in `pkg/oauth2proxy` and apply
   its options to `oauth2-proxy-metrics` in the UI proxy overlay. Keep the
   existing `spec.proxy.oauth2Proxy` customization attached only to the
   `oauth2-proxy` (Dex login) container. The metrics configuration should use
   its own OIDC settings, client ID, loopback listener, subject allowlist, and
   secret references; it must not inherit user overrides intended for UI login.

3. **Reconcile the metrics credentials.**
   Extend `ensureUISecrets` to create and track these secrets while preserving
   existing values:

   | Secret | Key |
   | --- | --- |
   | `oauth2-proxy-metrics-client-secret` | `client-secret` |
   | `oauth2-proxy-metrics-cookie-secret` | `cookie-secret` |

   Set the metrics container's client-secret and cookie-secret environment
   variables from those Secret keys. Propagate generation and reconciliation
   errors through the existing UI reconciliation error path.

4. **Render and mount the subject allowlist.**
   Have the UI reconciler apply a tracked ConfigMap containing the allowed
   subject file. Mount it into `oauth2-proxy-metrics` read-only at the path
   configured by `OAUTH2_PROXY_AUTHENTICATED_EMAILS_FILE`. Do not mount it into
   the Dex login container.

5. **Refresh embedded manifests.**
   After editing the upstream resources, run:

   ```sh
   bash operator/pkg/manifests/rebuild-upstream-manifests.sh .
   ```

   Include the generated update to
   `pkg/manifests/ui/manifests.yaml` so embedded manifests match the source.

## Verification

- Unit tests for `pkg/oauth2proxy` verify the metrics environment options and
  their isolation from the existing oauth2-proxy configuration.
- UI reconciler tests verify the second container, loopback-only listener,
  secret references, tracked allowlist ConfigMap, read-only mount, and that
  `spec.proxy.oauth2Proxy` overrides affect only `oauth2-proxy`.
- Confirm the proxy Service still has no port targeting `6001`.
- Rebuild the embedded manifests and verify the generated UI manifest includes
  the sidecar and its reconciled configuration.
