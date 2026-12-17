---
title: "Authentication and OIDC Configuration"
linkTitle: "Authentication and OIDC Configuration"
weight: 4
description: "Configuring login providers for Konflux using Dex connectors - GitHub, OpenShift, OIDC, LDAP, and static passwords."
---

Konflux uses [Dex](https://dexidp.io/) as a federated identity broker and
[oauth2-proxy](https://github.com/oauth2-proxy/oauth2-proxy) to authenticate users
against one or more third-party identity providers. The operator manages both components
and exposes their configuration through the Konflux CR.

All authentication settings live under `spec.ui.spec.dex` in the `Konflux` CR.

## Overview

Authentication in Konflux works as follows:

1. The user's browser is redirected to Dex.
2. Dex presents the configured connectors (GitHub, OpenShift, OIDC, LDAP, etc.) as
   login options.
3. After the user authenticates with an upstream provider, Dex issues a token to
   oauth2-proxy.
4. oauth2-proxy validates the token and grants access to the Konflux UI.

The `spec.ui.spec.dex.config` section controls which identity providers are available
and how Dex is configured.

## CLI and kubectl login

The operator registers a public Dex OAuth client with id `cli` (no client secret)
and configures oauth2-proxy to accept ID tokens with that audience. kubectl,
kubelogin, and other OIDC CLIs can use this client.

Point kubectl at the **UI proxy** Kubernetes API prefix, not the cluster API
server:

```
https://<konflux-host>/api/k8s
```

The proxy validates the Dex ID token and impersonates that user (email) with
the `system:authenticated` group only — identity-provider groups are not
forwarded onto Kubernetes API or backend requests. You only see resources
that identity can access. `kubectl oidc-login setup` also prints
kube-apiserver `--oidc-*` flags and a `clusterrolebinding`; **ignore those**.
They assume the API server is the OIDC client. Konflux authenticates at the
proxy instead. `setup` only prints kubeconfig snippets — you still need to run
`kubectl config set-credentials` / `set-cluster` yourself.

Configure kubectl with [kubelogin](https://github.com/int128/kubelogin)
(`kubectl oidc-login`) as an exec credential plugin. `set-credentials` does
not log in; it records that kubectl should run `oidc-login get-token` when it
needs a token. Login happens on the first `kubectl` call (or when the cached
token expires).

```bash
kubectl config set-credentials oidc \
  --exec-api-version=client.authentication.k8s.io/v1beta1 \
  --exec-command=kubectl \
  --exec-arg=oidc-login \
  --exec-arg=get-token \
  --exec-arg=--oidc-issuer-url=https://<konflux-host>/idp/ \
  --exec-arg=--oidc-client-id=cli \
  --exec-arg=--oidc-extra-scope=email \
  --exec-arg=--oidc-extra-scope=profile \
  --exec-arg=--oidc-extra-scope=groups \
  --exec-arg=--oidc-extra-scope=offline_access
# The groups scope is requested for future use; group-based RoleBindings are
# not enforced through the proxy today (proxied auth uses the user plus
# system:authenticated only).

kubectl config set-cluster konflux-ui \
  --server=https://<konflux-host>/api/k8s

kubectl config set-context konflux-ui --cluster=konflux-ui --user=oidc
kubectl --context=konflux-ui get ns
```

kubectl sends the Dex **ID token** as `Authorization: Bearer`. Opaque access
tokens are not accepted by oauth2-proxy.

To test Dex without kubeconfig, you can run `kubectl oidc-login get-token` with
the same issuer, client id, and scopes; that is the command the exec plugin
invokes.

**Browser (default):** auth-code + PKCE. kubelogin opens a local browser and
listens on ports 8000 or 18000 (`http://localhost` and `http://127.0.0.1`, with
or without a trailing slash). Use this when kubectl and a browser run on the
same machine.

**Headless:** add `--exec-arg=--grant-type=device-code` to `set-credentials`.
kubectl prints a URL; complete login on another device that has a browser.
Requires [kubelogin v1.26 or later](https://github.com/int128/kubelogin/releases).
The `cli` client already registers Dex's device callback (`/device/callback`).

{{< alert color="warning" >}}
The static-password configuration in the Kind sample CRs
(<code>konflux_v1alpha1_konflux.yaml</code>, <code>konflux-e2e.yaml</code>) is intended
for <strong>development and CI only</strong>. Those demo users have a password that is
published in this repository. Never apply those samples to a cluster reachable from the
internet. On OpenShift use <code>konflux-openshift.yaml</code> (or
<code>konflux-openshift-e2e.yaml</code> in Prow), which have no demo users;
elsewhere, remove <code>staticPasswords</code>, set
<code>enablePasswordDB: false</code>, and configure an OIDC connector.
{{< /alert >}}

## GitHub OAuth

GitHub OAuth is the a common connector for Konflux deployments.

### Creating a GitHub OAuth App

Create a GitHub OAuth App following the
[GitHub documentation](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/creating-an-oauth-app).

When registering the app, set the **Authorization callback URL** to:

```
https://<your-konflux-hostname>/idp/callback
```

Dex is not exposed at a separate hostname — it runs behind the Konflux proxy at the `/idp/`
path of your Konflux UI URL. The operator derives this URL automatically from `ingress.fqdn`
(or `ingress.hostname` composed with the OpenShift ingress domain, or the OpenShift
default ingress naming if neither is set).

Once created, note the **Client ID** and generate a **Client Secret** — you will need both in the next step.

### Creating the Secret

Store the credentials in the `konflux-ui` namespace where Dex runs:

```bash
kubectl create secret generic github-client \
  --namespace konflux-ui \
  --from-literal=clientID="<your-client-id>" \
  --from-literal=clientSecret="<your-client-secret>"
```

### Configuring the Connector

Reference the secret via environment variables in the `dex` container and add a
`github` connector to the Dex configuration:

```yaml
apiVersion: konflux.konflux-ci.dev/v1alpha1
kind: Konflux
metadata:
  name: konflux
spec:
  ui:
    spec:
      ingress:
        enabled: true
      dex:
        dex:
          env:
            - name: GITHUB_CLIENT_ID
              valueFrom:
                secretKeyRef:
                  name: github-client
                  key: clientID
            - name: GITHUB_CLIENT_SECRET
              valueFrom:
                secretKeyRef:
                  name: github-client
                  key: clientSecret
        config:
          connectors:
            - type: github
              id: github
              name: GitHub
              config:
                clientID: $GITHUB_CLIENT_ID
                clientSecret: $GITHUB_CLIENT_SECRET
```

### Restricting Access to Specific Organisations

To allow only members of certain GitHub organisations (and optionally specific teams)
to log in, add an `orgs` block to the connector `config`:

```yaml
        config:
          connectors:
            - type: github
              id: github
              name: GitHub
              config:
                clientID: $GITHUB_CLIENT_ID
                clientSecret: $GITHUB_CLIENT_SECRET
                orgs:
                  - name: my-org
                    teams:
                      - developers
                      - admins
                  - name: another-org
```

Refer to the [Dex GitHub connector documentation](https://dexidp.io/docs/connectors/github/)
for the full list of available options, including org and team restrictions.

## Login with OpenShift

When Konflux is deployed on an OpenShift cluster, the operator can automatically
configure a Dex connector that delegates authentication to the cluster's built-in
OAuth server. Users can then log in with any identity provider already configured
in OpenShift (LDAP, HTPasswd, GitHub, etc.).

The behaviour is controlled by `configureLoginWithOpenShift` in `spec.ui.spec.dex.config`:

| Value | Behaviour |
|-------|-----------|
| `true` | OpenShift connector is added when running on OpenShift |
| `false` | OpenShift connector is never added, even on OpenShift |
| *(unset)* | OpenShift connector is added automatically when running on OpenShift |

To explicitly enable OpenShift login:

```yaml
apiVersion: konflux.konflux-ci.dev/v1alpha1
kind: Konflux
metadata:
  name: konflux
spec:
  ui:
    spec:
      dex:
        config:
          configureLoginWithOpenShift: true
```

When the operator detects OpenShift and this value is unset or `true`, it annotates the
dex `ServiceAccount` for redirection in the `konflux-ui` namespace and registers the
cluster's OAuth server as a Dex connector automatically - no additional secrets or
connector configuration is required.

To disable OpenShift login on an OpenShift cluster:

```yaml
        config:
          configureLoginWithOpenShift: false
```

## Generic OIDC Connector

Any OIDC-compliant identity provider (Google, Keycloak, Azure AD, Okta, etc.) can be
added using the `oidc` connector type.

### Example: Google

```yaml
        config:
          connectors:
            - type: oidc
              id: google
              name: Google
              config:
                clientID: $GOOGLE_CLIENT_ID
                clientSecret: $GOOGLE_CLIENT_SECRET
                issuer: https://accounts.google.com
```

Refer to the [Dex OIDC connector documentation](https://dexidp.io/docs/connectors/oidc/)
for the full list of available options.

## LDAP Connector

Konflux supports authenticating users against an LDAP or Active Directory server
through Dex's built-in LDAP connector.

```yaml
        config:
          connectors:
            - type: ldap
              id: ldap
              name: LDAP
              config:
                host: ldap.example.com:636
                bindDN: cn=admin,dc=example,dc=com
                bindPW: $LDAP_BIND_PASSWORD
                userSearch:
                  baseDN: ou=Users,dc=example,dc=com
                  filter: "(objectClass=person)"
                  username: uid
                  idAttr: uid
                  emailAttr: mail
                  nameAttr: cn
                groupSearch:
                  baseDN: ou=Groups,dc=example,dc=com
                  filter: "(objectClass=groupOfNames)"
                  nameAttr: cn
                  userMatchers:
                    - userAttr: DN
                      groupAttr: member
```

Store the bind password in a secret and expose it to the Dex container via an
environment variable:

```bash
kubectl create secret generic ldap-bind \
  --namespace konflux-ui \
  --from-literal=bindPassword="<your-bind-password>"
```

```yaml
      dex:
        dex:
          env:
            - name: LDAP_BIND_PASSWORD
              valueFrom:
                secretKeyRef:
                  name: ldap-bind
                  key: bindPassword
        config:
          connectors:
            - type: ldap
              # ...
```

Refer to the [Dex LDAP connector documentation](https://dexidp.io/docs/connectors/ldap/)
for the complete reference.

## Group Support

Identity providers can return group memberships, and Dex still includes them
in the ID token when the `groups` scope is requested. The Konflux proxy does
**not** forward those groups onto Kubernetes API or backend requests.
Proxied authorization uses the authenticated user plus `system:authenticated`
only. That group ceiling is a blast-radius control on the proxy service
account. It is independent of
[constrained impersonation](https://kubernetes.io/docs/reference/access-authn-authz/user-impersonation/#constrained-impersonation),
which limits which actions an impersonator may perform while impersonating a
given identity and does not put identity-provider groups on proxy traffic.

RoleBindings whose subject is an identity-provider Group therefore do not
grant access through the UI, kubectl-via-proxy, WebSocket, namespace-lister,
or in-cluster backends. Bind individual Users for access that must work
through the proxy.

### How It Works

1. The identity provider (GitHub orgs/teams, LDAP groups, OIDC groups claim, etc.)
   returns the user's group memberships to Dex.
2. Dex includes the groups in the ID token when the `groups` scope is requested.
3. oauth2-proxy may expose groups on `X-Auth-Request-Groups` during
   `forward_auth`; the proxy does not copy that header onto upstream requests.
4. The proxy sets `Impersonate-User` from the email and
   `Impersonate-Group: system:authenticated` only (or `X-User` /
   `X-Group: system:authenticated` for namespace-lister).

### Enabling Groups

The proxy still requests the `groups` scope from Dex so group claims remain
available in the ID token if a future change starts applying them under a
tighter impersonation model. For most connectors (GitHub, LDAP, OIDC),
groups are returned as long as the connector is configured to fetch them.

For **GitHub**, teams within configured orgs are returned as groups automatically
when `orgs` are specified in the connector config.

For **LDAP**, configure a `groupSearch` section in the connector (see the
[LDAP Connector](#ldap-connector) section above).

For **OIDC**, ensure your identity provider includes a `groups` claim in the
ID token and that Dex is configured to request it (most OIDC connectors do this
by default).

For **static passwords** (local development), groups can be set directly on
each user entry (requires Dex v2.45.0+):

```yaml
        config:
          staticPasswords:
            - email: user1@konflux.dev
              hash: "..."
              username: user1
              userID: "..."
              groups:
                - team-alpha
                - team-beta
```

### Limitations

- **Identity-provider groups are not applied on proxy requests.** Proxied
  requests are authorized as the user plus `system:authenticated` only.
  Bind Users — not IdP Groups — for access through the proxy.
- **Group claims in the ID token do not affect proxied RBAC.** Memberships
  stay in the token until the next login, but the proxy does not forward
  them onto Kubernetes API or backend requests, so a re-login refreshes
  the token without changing proxied authorization.

## Static Passwords (Local Development Only)

For local development and CI testing, Dex supports a built-in password database. Enable
it with `enablePasswordDB: true` and define users in `staticPasswords`:

```yaml
        config:
          enablePasswordDB: true
          passwordConnector: local
          staticPasswords:
            - email: user1@konflux.dev
              # Generate a bcrypt hash: echo password | htpasswd -BinC 10 admin | cut -d: -f2
              hash: "$2a$10$2b2cU8CPhOTaGrs1HRQuAueS7JTT5ZHsHSzYiFPm1leZck7Mc8T4W" # notsecret
              username: user1
              userID: "7138d2fe-724e-4e86-af8a-db7c4b080e20"
```

{{< alert color="warning" >}}
Static passwords are stored as bcrypt hashes in the Konflux CR, but the CR itself is
visible to anyone with read access to the cluster. <strong>Never use this configuration
in production.</strong> Use an OIDC connector instead. The hash shown above is the one
used by the Kind samples and corresponds to a password published in this repository, so
it grants access to anyone who finds the cluster.
{{< /alert >}}

### Keeping the hash out of the CR

Each entry takes exactly one of `hash` or `hashFromEnv`. `hashFromEnv` is the name of
an environment variable in the Dex container that holds the bcrypt hash, so the hash
does not have to be committed with the CR. Source the variable from a Secret through
the Dex container `env`:

```yaml
      dex:
        dex:
          env:
            - name: USER1_PASSWORD_HASH
              valueFrom:
                secretKeyRef:
                  name: dex-user-passwords
                  key: user1
        config:
          enablePasswordDB: true
          passwordConnector: local
          staticPasswords:
            - email: user1@konflux.dev
              hashFromEnv: USER1_PASSWORD_HASH
              username: user1
              userID: "7138d2fe-724e-4e86-af8a-db7c4b080e20"
```

The Secret must exist in the Dex namespace (`konflux-ui`) before the Dex pod can start.
The value of the chosen field must be non-empty.

Dex reads the variable only at startup. After changing the Secret, restart Dex so it
picks up the new hash: `kubectl -n konflux-ui rollout restart deployment/dex`
(or change the Konflux CR so the Deployment is updated).

Static passwords only take effect while the password database is enabled. If
`enablePasswordDB` is `false`, or it is unset and at least one connector is configured,
the operator omits `staticPasswords` from the rendered Dex configuration entirely.

## Combining Multiple Connectors

Multiple connectors can be configured simultaneously. Dex presents all of them on its
login page and allows users to choose. The following example enables GitHub, Google, and
OpenShift login together:

```yaml
apiVersion: konflux.konflux-ci.dev/v1alpha1
kind: Konflux
metadata:
  name: konflux
spec:
  ui:
    spec:
      ingress:
        enabled: true
      dex:
        dex:
          env:
            - name: GITHUB_CLIENT_ID
              valueFrom:
                secretKeyRef:
                  name: github-client
                  key: clientID
            - name: GITHUB_CLIENT_SECRET
              valueFrom:
                secretKeyRef:
                  name: github-client
                  key: clientSecret
            - name: GOOGLE_CLIENT_ID
              valueFrom:
                secretKeyRef:
                  name: google-client
                  key: clientID
            - name: GOOGLE_CLIENT_SECRET
              valueFrom:
                secretKeyRef:
                  name: google-client
                  key: clientSecret
        config:
          configureLoginWithOpenShift: true
          connectors:
            - type: github
              id: github
              name: GitHub
              config:
                clientID: $GITHUB_CLIENT_ID
                clientSecret: $GITHUB_CLIENT_SECRET
            - type: oidc
              id: google
              name: Google
              config:
                clientID: $GOOGLE_CLIENT_ID
                clientSecret: $GOOGLE_CLIENT_SECRET
                issuer: https://accounts.google.com
```

## Additional Connectors

Dex supports many more upstream providers including Bitbucket Cloud, GitLab, SAML 2.0,
LinkedIn, Microsoft, and more. For the full list of available connectors and their
configuration options, refer to the
[Dex connectors documentation](https://dexidp.io/docs/connectors/).
