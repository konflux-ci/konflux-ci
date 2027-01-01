# UI

## Overview

This component deploys the Konflux UI, which includes a static SPA, a
Caddy-based reverse proxy, oauth2-proxy for authentication, and Dex as
the identity broker.

## Dependencies

Dex is required for oauth2-proxy to be deployed.

---

# Proxy Architecture

The proxy is a Caddy-based reverse proxy that sits in front of the
Kubernetes API, backend services (Tekton Results, KubeArchive), and the
static SPA. It handles TLS termination, authentication (via oauth2-proxy),
user/group impersonation, and dynamic token management.

## Architecture

```mermaid
flowchart LR
  browser["Browser"]

  subgraph pod ["Proxy Pod"]
    direction LR
    oauth2["oauth2-proxy :6000"]
    caddy["Caddy :9443 / loopback :9444"]

    caddy -- forward_auth --> oauth2
  end

  browser -- HTTPS --> caddy

  subgraph upstreams [" "]
    kubeAPI["Kube API"]
    nsLister["Namespace Lister"]
    tekton["Tekton Results"]
    dex["Dex"]
  end

  caddy -- reverse_proxy --> upstreams
```

## Pod Structure

The proxy runs as a Kubernetes `Deployment` with three containers and two
init containers:

| Container | Type | Image | Purpose |
|-----------|------|-------|---------|
| `copy-static-content` | Init | `konflux-ui` | Copies SPA assets to emptyDir |
| `generate-proxy-config` | Init | `konflux-ui` | Resolves backends, generates TLS config |
| `reverse-proxy` | Main | `reverse-proxy` | Custom Caddy build on :9443 (HTTPS), :2112 (metrics), and loopback :9444 (JWKS relay) |
| `oauth2-proxy` | Main | `oauth2-proxy` | OIDC authentication on :6000 |
| `oauth2-proxy-metrics` | Main | `oauth2-proxy` | Service-account token authentication on loopback :6001 |

## Request Flow

Every authenticated request follows this path:

```
Browser ──HTTPS──▶ Caddy (:9443)
                     │
                     ├─ Strip Impersonate-*/X-User/X-Group headers (prevent spoofing)
                     │
                     ├─ /api/*, /wss/*, or /oauth2/sign_out with Sec-Fetch-Site
                     │     same-site or cross-site? ──▶ 403
                     │     (kubectl omits the header and is unchanged)
                     │
                     ├─ Match route (handle_path / handle / @matcher)
                     │
                     ├─ forward_auth ──▶ oauth2-proxy (:6000)
                     │                    │
                     │                    ├─ Authorization present, JWT not verified by Dex?
                     │                    │     ──▶ 403 (cookie is not used as a fallback)
                     │                    ├─ Verified Dex JWT, or session cookie and no Authorization?
                     │                    │     ──▶ 200 + X-Auth-Request-Email (+ Groups in session only)
                     │                    └─ No cookie and no bearer? ──▶ 401 (Caddy returns login redirect)
                     │
                     ├─ impersonate: Impersonate-User + Impersonate-Group system:authenticated
                     │
                     └─ reverse_proxy ──▶ upstream (Kube API / Tekton Results / etc.)
```

## Authentication Flow

Users authenticate via OIDC. The proxy never sees credentials directly —
authentication is fully delegated to oauth2-proxy and Dex.

```mermaid
sequenceDiagram
    participant B as Browser
    participant C as Caddy
    participant O as oauth2-proxy
    participant D as Dex
    participant IdP as Identity Provider
    participant K as Kube API

    B->>C: GET /api/k8s/... (no cookie)
    C->>O: forward_auth /oauth2/auth
    O-->>C: 401
    C-->>B: redirect to /oauth2/start

    B->>O: /oauth2/start
    O-->>B: redirect to Dex
    B->>D: /idp/auth
    D-->>B: redirect to IdP
    B->>IdP: authenticate
    IdP-->>B: redirect to Dex callback
    B->>D: /idp/callback
    D-->>B: redirect to oauth2-proxy callback
    B->>O: /oauth2/callback (code)
    O->>D: exchange code for token
    D-->>O: ID token (email, groups)
    O-->>B: set session cookie, redirect to original URL

    B->>C: GET /api/k8s/... (with cookie)
    C->>O: forward_auth /oauth2/auth
    O-->>C: 200 + X-Auth-Request-Email
    Note over C: Copy email only; set Impersonate-Group system:authenticated
    C->>K: GET /... + Authorization (SA token) + Impersonate-User + Impersonate-Group system:authenticated
    K-->>C: response
    C-->>B: response
```

### Step by step

1. **First request (no session):** The browser hits a Kube API route.
   Caddy's `forward_auth` sends a subrequest to oauth2-proxy, which
   returns 401 (no valid cookie). Caddy redirects the browser to start
   the OIDC flow.

2. **OIDC flow:** oauth2-proxy redirects the browser to Dex, which
   redirects to the configured identity provider (GitHub, LDAP, OIDC,
   etc.). After the user authenticates, the browser follows callbacks
   back through Dex to oauth2-proxy, which exchanges the authorization
   code for an ID token containing the user's email and group memberships.

3. **Session established:** oauth2-proxy sets an encrypted session cookie
   (`SameSite=Strict`) and redirects the browser back to the original URL.
   The short-lived login CSRF cookie is `SameSite=Lax` so the cross-site
   redirect from the identity provider still carries it. A `Strict` session
   cookie is not sent on that same redirect chain; the static UI does not
   need it, and the page's later same-origin API calls do.

4. **Subsequent requests (with session):** Caddy's `forward_auth` sends
   a subrequest to oauth2-proxy, which validates the cookie and returns
   200 with `X-Auth-Request-Email` (and `X-Auth-Request-Groups` in the
   auth response, which the proxy does not copy onto upstream requests).
   The `impersonate` handler sets `Impersonate-User` from the email and
   `Impersonate-Group: system:authenticated` only (see
   [Group Impersonation](#group-impersonation)). The request is then
   forwarded to the Kube API with the proxy's own service account token
   in the `Authorization` header.

5. **Kube API impersonation:** The API server authenticates the proxy's
   service account, verifies it has impersonation permissions, and then
   processes the request as if it came from the impersonated user with
   the `system:authenticated` group.

### CLI / kubectl (JWT Bearer)

CLIs do not use the session cookie. They obtain a Dex ID token from the
public `cli` OAuth client (`/idp/` issuer) and send
`Authorization: Bearer <id_token>` on `/api/k8s/` (and other authenticated
routes). Caddy forwards that header on `forward_auth`; oauth2-proxy
validates the JWT (`aud` must be `oauth2-proxy` or `cli`) and returns the
`X-Auth-Request-Email` as for a browser session. Impersonation then
proceeds as above (user identity plus `system:authenticated` only). The
client JWT is not forwarded to kube or other backends: after
`forward_auth`, Caddy deletes `Authorization` on the request
(`request_header -Authorization`) so `reverse_proxy` does not copy the
Dex token. Kube-style backends then set the proxy service account token.
Namespace-lister uses `X-User` / `X-Group` with the same group ceiling.
Do not pair `header_up -Authorization` with `header_up Authorization` in
the same `reverse_proxy` — Caddy can apply the delete after the set and
drop the replacement token.

See [Authentication and OIDC Configuration](../../docs/content/docs/guides/oidc-configuration.md)
for kubectl / kubelogin usage.

## Group Impersonation

The proxy service account may impersonate only the group
`system:authenticated`. That ceiling keeps the proxy from impersonating
arbitrary groups (for example `system:masters`) if a client or header
path tries to supply them. Identity-provider groups remain in the Dex ID
token and oauth2-proxy session, but are not copied onto upstream requests.

The proxy uses a custom Caddy build from
[konflux-ci/reverse-proxy](https://github.com/konflux-ci/reverse-proxy)
that includes the `impersonate` handler plugin. On each authenticated route
the plugin:

1. Reads `X-Auth-Request-Email` and sets `Impersonate-User` (or `X-User`
   for namespace-lister).
2. Splits any groups present on `X-Auth-Request-Groups` into individual
   target headers, then appends `system:authenticated` via
   `always_include` (as `Impersonate-Group`, or `X-Group` for
   namespace-lister). Authenticated routes do not copy
   `X-Auth-Request-Groups`, so the upstream request carries only
   `system:authenticated`.

The proxy ClusterRole grants unscoped `impersonate` on `users` and
`impersonate` on `groups` only for `resourceNames: [system:authenticated]`.
That `resourceNames` rule constrains `Impersonate-Group` on the Kubernetes
API. Namespace-lister authorizes from `X-Group` itself, so the ClusterRole
does not enforce the ceiling on the lister route — that route depends on
not copying `X-Auth-Request-Groups`.

[Constrained impersonation](https://kubernetes.io/docs/reference/access-authn-authz/user-impersonation/#constrained-impersonation)
can limit which actions an impersonator may perform while impersonating a
given identity. It is not required for this group ceiling, and enabling it
does not put identity-provider groups on proxy requests.

### Limitations

- RoleBindings whose subject is an identity-provider Group do not grant
  access on requests that go through the proxy (UI, kubectl-via-proxy,
  WebSocket, Tekton Results, Kite, KubeArchive, or namespace-lister).
  Bind individual Users for access that must work through the proxy.
- Group claims still appear in the ID token for future use; they are not
  applied to proxied authorization today.

## Token Management

Two projected service account tokens are mounted into the pod:

| Volume | Audience | Path | Purpose |
|--------|----------|------|---------|
| `kube-api-token` | *(default)* | `/var/run/secrets/konflux-ci.dev/serviceaccount/token` | Kube API impersonation |
| `backend-token` | `konflux-backend` | `/var/run/secrets/konflux-ci.dev/backend/token` | Backend services (TokenReview) |

The `backend-token` uses a dedicated audience to enforce the principle of
least privilege. The proxy's `kube-api-token` carries impersonation
permissions — if that same token were forwarded to a backend service and
the backend were compromised, an attacker could use it to impersonate any
user against the Kubernetes API. The `konflux-backend` audience token is
rejected by the Kube API for direct operations, limiting the blast radius
to TokenReview-based identity verification only.

The backend token infrastructure is in place but not yet active: Tekton
Results currently does not support custom audiences in its TokenReview
calls, so the proxy falls back to `kube_token` for now. We opened
[tektoncd/results#1331](https://github.com/tektoncd/results/issues/1331)
to request this capability upstream. Once supported, switching to the
backend token requires changing a single `header_up` line in the backend's
Caddy snippet (see the TODO in `tekton-results.caddy`).

### Dynamic File Rotation

All dynamic file content (tokens, certificates, CA bundles) is handled by
Caddy plugins from the
[reverse-proxy](https://github.com/konflux-ci/reverse-proxy) build — no
sidecar is needed.

| What changes | Frequency | Plugin | Reload? |
|---|---|---|---|
| Bearer tokens | Every 600s | `filewatcher` (`cache`) | No — atomic pointer swap |
| Serving TLS cert | Every 60–90 days | `certwatcher` (`get_certificate file`) | No — fsnotify |
| CA trust bundles | Rare (months/years) | `filewatcher` (`watch`) | Yes — SIGUSR1 seamless reload |

The `filewatcher` plugin caches token files in `atomic.Pointer[string]`
values — reads are a single pointer load with zero allocations and zero
syscalls per request. The `inject_cached_vars` middleware sets cached
values as `{http.vars.*}` placeholders for use in `header_up` directives.

The `certwatcher` plugin watches the serving certificate and key via
fsnotify and serves the latest version during TLS handshakes without a
Caddy reload.

CA bundle directories are watched by `filewatcher`; changes trigger
SIGUSR1, which causes Caddy to seamlessly re-provision its TLS config
(required because Go's `x509.CertPool` is immutable once created).

## Extensible Backends

Backend services (Tekton Results, KubeArchive, etc.) are added via
**Caddy snippet templates** and an **init container**:

1. Templates live in ConfigMaps mounted at `/mnt/caddy-templates/`
   (e.g. `tekton-results.caddy`). They use placeholders like
   `__TEKTON_RESULTS_HOSTNAME__`.

2. The `generate-proxy-config` init container resolves hostnames via DNS,
   substitutes placeholders, and writes rendered snippets to
   `/mnt/caddy-snippets/`.

3. The Caddyfile imports all rendered snippets via:
   ```
   import /mnt/caddy-snippets/*.caddy
   ```
   That import sits inside the `:9443` `route`, which runs the first matching
   handler in filename order (`a` before `k`). A longer path does not win.
   For example, `a-plugins.caddy` with `handle_path /api/k8s/plugins/*` is
   imported before `kite.caddy` (`/api/k8s/plugins/kite/*`), so a request to
   `/api/k8s/plugins/kite/...` never reaches kite. Keep snippet paths disjoint,
   and keep them above the `/api/k8s/*` catch-all.

4. If a backend is not available (DNS resolution fails), its snippet is
   simply not generated and Caddy starts without that route.

To add a new backend:

1. Create a template file (e.g. `kubearchive.caddy`) following the
   `tekton-results.caddy` pattern.
2. Add it to the `proxy-caddy-templates` ConfigMap in `kustomization.yaml`.
3. Add hostname resolution logic to `generate-proxy-config.sh`.

## TLS and Certificates

Each upstream uses a different trust anchor:

| Upstream | CA Source | Config |
|----------|-----------|--------|
| Kubernetes API | Mounted SA CA | `tls_trust_pool file /var/run/secrets/kubernetes.io/serviceaccount/ca.crt` |
| Dex | cert-manager Secret | `tls_trust_pool file /mnt/serving-cert/ca.crt` |
| Namespace-lister | cert-manager Secret (cluster root CA) | `tls_trust_pool file /mnt/cluster-ca/ca-bundle.crt` |
| KubeArchive | `caBundleSecretRef` when set; otherwise the service CA or verification disabled | `import /mnt/caddy-snippets/kubearchive-tls.conf` |
| Tekton Results | `caBundleSecretRef` when set; otherwise the service CA or verification disabled | `import /mnt/caddy-snippets/tekton-results-tls.conf` |
| Kite | `caBundleSecretRef` when set; otherwise the service CA or verification disabled | `import /mnt/caddy-snippets/kite-tls.conf` |

Backend TLS is determined at init time by `generate-proxy-config.sh`. Each
route resolves its own anchor, in this order:
- **`caBundleSecretRef` set**: the operator publishes that bundle and the route
  verifies against it. The init container fails if the published file is
  missing or empty, so a configured anchor is never silently skipped.
- **No dedicated CA, service CA present** (typical OpenShift): uses the service
  CA from the `openshift-service-ca.crt` ConfigMap.
- **Neither**: falls back to `tls_insecure_skip_verify` and logs a warning. To
  verify instead, set `caBundleSecretRef` for the route (and ensure the backend
  leaf chains to that CA).

KubeArchive can use a dedicated public CA from a Secret in another namespace.
Configure the source on the Konflux CR (or under `spec.proxy` on a KonfluxUI CR):

```yaml
spec:
  ui:
    spec:
      proxy:
        endpoints:
          kubearchive:
            enabled: true
            caBundleSecretRef:
              namespace: product-kubearchive
              name: kubearchive-ca
              key: ca.crt
```

Use the namespace and Secret name from the KubeArchive installation. The selected
key must contain PEM-encoded CA certificates; for a CA's own Secret this may be
`tls.crt` instead of `ca.crt`. Private keys and non-CA certificates are rejected.

The dedicated bundle takes precedence over the service CA. During an issuer
migration, select a bundle containing both the old and new CA certificates so
the proxy can verify the backend before and after its certificate changes. Keep
both issuers in the bundle until the backend and proxy rollouts have completed.

The UI controller copies only the selected public CA into
`konflux-ui/kubearchive-ca-bundle`, key `ca-bundle.crt`, and sets
`KUBEARCHIVE_CA_PATH` on the proxy init container to select the file from the
optional mount. It watches the source Secret and stamps a content hash on the
proxy pod template so CA changes trigger a rollout and regenerate the TLS
configuration. The init container fails if the selected file is missing or empty.
No manual copying or additional certificate distribution controller is required.
The destination ConfigMap is owned by the UI controller and should not be edited
by another controller.

When a configured source is missing or invalid, reconciliation reports an error
and preserves the last applied CA bundle and Deployment. Disabling the endpoint
or removing `caBundleSecretRef` clears `KUBEARCHIVE_CA_PATH` and removes the
owned ConfigMap. Without a reference, KubeArchive uses the service CA when
available, or the existing verification-disabled fallback otherwise.

## Metrics

Caddy exposes native Prometheus metrics on `:2112/metrics`. The proxy Deployment
also runs a separate `oauth2-proxy-metrics` sidecar bound to
`127.0.0.1:6001`; it validates UI scrape tokens with audience
`konflux-ui-proxy-metrics`. The UI reconciler maintains its client and cookie
secrets and a tracked `oauth2-proxy-metrics-allowed-subject` ConfigMap containing
the allowed subject, `system:serviceaccount:konflux-ui:metrics-scraper`. The
sidecar listener has no Service port.

Its issuer is taken from the API server's OIDC discovery document. For signing
keys, it uses the loopback-only Caddy relay at
`http://127.0.0.1:9444/openid/v1/jwks`. The relay accepts only
`GET /openid/v1/jwks`, uses the proxy pod's service-account token for the upstream
Kubernetes API request, and is not exposed by the proxy Service. Reconciliation
checks the JWKS endpoint with authenticated API credentials and reports an
actionable error if it is unavailable. The UI reconciler also verifies that
the minted scrape token has the discovered issuer.

Caddy's `:2112` handler uses `forward_auth` through this sidecar before serving
`/metrics`, so requests need a valid bearer token for the expected audience and
allowed service-account subject. The endpoint also uses TLS.

## File Reference

All proxy files live under `core/proxy/`:

| File | Purpose |
|------|---------|
| `Caddyfile` | Main server configuration |
| `tekton-results.caddy` | Template for Tekton Results backend route |
| `generate-proxy-config.sh` | Init container script: resolves backends, generates TLS config |
| `proxy.yaml` | Deployment and Service manifests |
| `rbac.yaml` | ServiceAccount and RBAC for the proxy |
| `kustomization.yaml` | Kustomize overlay tying everything together |
