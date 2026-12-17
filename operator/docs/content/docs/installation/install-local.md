---
title: "Local Deployment (Kind)"
linkTitle: "Local Deployment (Kind)"
weight: 1
description: "Deploying Konflux locally on macOS or Linux using Kind."
---

This guide walks you through deploying Konflux locally on macOS or Linux using
[Kind](https://kind.sigs.k8s.io/). The automated `deploy-local.sh` script handles
cluster creation, operator deployment, and GitHub integration in a single step.

It relies on sourcing `deploy-local.env` file which provides it with environment
variables. The following steps guide you through setting up the env file and running
the script.

It is also possible to install Konflux Locally
[without configuring any integration](#setup-without-integration).
This is useful for trying Konflux locally with zero effort or to test changes not related
to GitHub, like changes to some UI's pages or the Auth layer.

## Prerequisites

- Verify that the following tools are installed:

  | Tool | Minimum version |
  |------|----------------|
  | [Kind](https://kind.sigs.k8s.io/docs/user/quick-start/#installation) | v0.26.0 |
  | [podman](https://podman.io/docs/installation) or [docker](https://docs.docker.com/engine/install/) | podman v5.3.1 / docker v27.0.1 |
  | [kubectl](https://kubernetes.io/docs/tasks/tools/) | v1.31.4 |
  | [git](https://git-scm.com/) | v2.46 |
  | [openssl](https://www.openssl.org/) | v3.0.13 |

- Verify **Minimum host free resources:**
  - CPU: 4 cores
  - RAM: 8 GB

- Clone the repository and create a copy of the env file:
  ```bash
  git clone https://github.com/konflux-ci/konflux-ci.git
  cd konflux-ci
  cp scripts/deploy-local.env.template scripts/deploy-local.env
  ```

- A **GitHub Application**: Konflux uses it to receive webhook events from GitHub,
  trigger build pipelines on pull requests, and write pipeline status back to the PR.
  Create the App by following [GitHub Application Secrets]({{< relref "github-secrets" >}}).

## Setup

Once you cloned the repo, created your copy of the env file, created the GitHub app
and populated its secrets in the env file, refer to
[Configuration options](#configuration-options) for a full reference of all available variables.
macOS-specific configuration is handled automatically by the script.

Once the env file is set, deploy Konflux:

{{% alert color="info" %}}
If you have both Docker and Podman installed and prefer to use Podman, set the provider
explicitly before running the script:
```
export KIND_EXPERIMENTAL_PROVIDER=podman
```
{{% /alert %}}


```bash
./scripts/deploy-local.sh
```

The script performs all of the following automatically:

- Creates a Kind cluster with proper resource allocation
- Increases inotify and PID limits
- Deploys the Konflux operator (using the method set by `OPERATOR_INSTALL_METHOD`)
- Applies the Konflux CR configuration
- Sets up GitHub App integration and smee webhook proxy
- Provides a local OCI registry at `localhost:5001`

### Setup Without Integration

To skip the setup of all the integrations you just set
`SKIP_SECRETS=true` when executing the `deploy-local.sh` script:

```bash
SKIP_SECRETS=true ./scripts/deploy-local.sh
```

It's not required to create the GitHub App and
to populate the `scripts/deploy-local.env` file.

## Verify the installation

Once the script completes, open **https://localhost:9443** in your browser and log in
with the demo credentials:

- **Username:** `user1@konflux.dev`
- **Password:** `password`

{{< alert color="info" >}}
<strong>Remote machine?</strong> If Kind is running on a remote host, open an SSH tunnel
to access the UI from your local browser:
<pre><code>ssh -L 9443:localhost:9443 $USER@$VM_IP</code></pre>
{{< /alert >}}

{{< alert color="warning" >}}
The demo users use static passwords and are intended for <strong>local development only</strong>.
Never use this configuration in a production environment. For production, configure
an OIDC connector instead.
{{< /alert >}}

## What gets deployed

The script always sets up the base infrastructure, regardless of the install method chosen.
The Konflux operator and its managed components are only installed when `OPERATOR_INSTALL_METHOD`
is not `none`.

### All methods

| Component | Details |
|-----------|---------|
| Kind cluster | Single-node cluster with ingress on port 9443 |
| cert-manager | TLS certificate lifecycle management |
| trust-manager | CA bundle distribution across namespaces |
| Tekton + Pipelines as Code | Pipeline execution engine and GitHub-triggered pipeline automation |
| MutatingAdmissionPolicies | CI/local: reduce Tekton TaskRun pod requests (requires Kubernetes 1.36+) |
| smee client | Webhook proxy relay for GitHub events |

### `checkout`, `release` and `build` methods

| Component | Details |
|-----------|---------|
| Konflux Operator | Deploys and manages all Konflux components lifecycles |


When using `none`, the script stops after setting up the base infrastructure and secrets.
You then install and run the operator manually - see the `none` method workflow under
[Install method values](#install-method-values) below, and
[Building and Installing from Source]({{< relref "install-from-source" >}}).

## Configuration options

All options are set in `scripts/deploy-local.env` (copied from
`scripts/deploy-local.env.template`). They can also be passed as environment variables
directly:

```bash
OPERATOR_INSTALL_METHOD=build ./scripts/deploy-local.sh
```

### Operator configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `OPERATOR_INSTALL_METHOD` | `checkout` | How the operator is installed. See [install method values](#install-method-values) below |
| `OPERATOR_GIT_SHA` | current `HEAD` | Git SHA used to resolve the Quay image for `checkout` |
| `OPERATOR_RELEASE` | `latest` | GitHub release tag for `release` (`install.yaml` + `samples.tar.gz`) |
| `OPERATOR_IMAGE` | *(method-specific)* | Optional image override for `checkout` / `build` |
| `KONFLUX_CR` | *(auto-selected)* | Path to the Konflux CR file to apply. For `release`, defaults come from that release's samples unless overridden. Can also be passed as a positional argument to the script |

#### Install method values

| Value | Description | When to use |
|-------|-------------|-------------|
| `checkout` | Deploys manifests/CRDs from your checkout with `quay.io/konflux-ci/konflux-operator:<sha>` (verified via docker/podman) | Default — SHA on main (or any SHA) that already has a Quay image |
| `release` | Installs released `install.yaml` and applies a sample CR from the same release | Released stack only (no main/release skew) |
| `build` | Builds the operator image locally before deploying | Local/unpushed commits that are not on Quay yet |
| `none` | Sets up Kind + dependencies + secrets, then exits without installing the operator | Running the operator manually - see [Building and Installing from Source]({{< relref "install-from-source" >}}) |

Examples:

```bash
# Latest GitHub release (install.yaml + samples from that release)
OPERATOR_INSTALL_METHOD=release ./scripts/deploy-local.sh

# Pin a specific release tag
OPERATOR_INSTALL_METHOD=release OPERATOR_RELEASE=v0.1.13 ./scripts/deploy-local.sh
```

{{< alert color="info" >}}
<code>checkout</code> fails early if the Quay image for the git SHA does not exist, and
suggests <code>OPERATOR_INSTALL_METHOD=build</code>. The legacy value
<code>local</code> is accepted as an alias for <code>checkout</code>.
{{< /alert >}}

The default CR does **not** enable image-controller. If you set `QUAY_TOKEN` and
`QUAY_ORGANIZATION`, you must also use a CR that enables it (e.g. `konflux-e2e.yaml`):

```bash
KONFLUX_CR=operator/config/samples/konflux-e2e.yaml ./scripts/deploy-local.sh
```

If `QUAY_TOKEN` and `QUAY_ORGANIZATION` are both set and no CR is specified, the script
automatically selects `konflux-e2e.yaml`.

### Infrastructure configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `KIND_MEMORY_GB` | `8` | Memory allocated to the Kind cluster (GB). Minimum: 8, recommended: 16 for full stack |
| `REGISTRY_HOST_PORT` | `5001` | Host port for the internal OCI registry. Port 5000 is often taken by macOS AirPlay Receiver |
| `ENABLE_REGISTRY_PORT` | `1` | Expose the registry on the host (`0` to restrict to in-cluster access only) |
| `INCREASE_PODMAN_PIDS_LIMIT` | `1` | Increase Podman PID limits for Tekton pipeline performance (`0` to disable) |
| `PODMAN_MACHINE_NAME` | *(default machine)* | macOS only - name of the Podman machine to use when multiple machines exist |
| `ENABLE_IMAGE_CACHE` | `0` | Persist containerd image cache across cluster recreations (`1` to enable) |

### Secrets

| Variable | Required | Description |
|----------|----------|-------------|
| `GITHUB_APP_ID` | Yes | Numeric ID of your GitHub App (found in the App settings page) |
| `GITHUB_PRIVATE_KEY` | Yes¹ | Literal PEM private key content (multi-line, quoted) |
| `GITHUB_PRIVATE_KEY_PATH` | Yes¹ | Path to `.pem` file - takes precedence over `GITHUB_PRIVATE_KEY` |
| `WEBHOOK_SECRET` | Yes | Webhook secret for GitHub webhooks. Must match the secret configured in the GitHub App |
| `QUAY_TOKEN` | No² | Quay OAuth token for image-controller auto-provisioning. See [Registry Configuration]({{< relref "registry-configuration#step-1-create-a-quay-organization-and-oauth-token" >}}) for instructions. |
| `QUAY_ORGANIZATION` | No² | Quay organization where component images will be stored. See [Registry Configuration]({{< relref "registry-configuration#step-1-create-a-quay-organization-and-oauth-token" >}}) for instructions. |
| `SMEE_CHANNEL` | No³ | Full Smee channel URL (`https://smee.io/<channel-id>`). Required only when using smee for webhook relay (cluster not reachable); must match the GitHub App webhook URL. Generate the channel ID with `head -c 30 /dev/random | base64 | tr -dc 'a-zA-Z0-9'` and use it as the URL path, or create a channel at [smee.io](https://smee.io/). |

¹ Provide either `GITHUB_PRIVATE_KEY` or `GITHUB_PRIVATE_KEY_PATH`.

² `QUAY_TOKEN` and `QUAY_ORGANIZATION` have no effect unless you also set `KONFLUX_CR` to
a sample that enables image-controller (e.g. `operator/config/samples/konflux-e2e.yaml`).

³ Required when the cluster is not reachable and you use smee as the webhook proxy. Set `SMEE_CHANNEL` to the same URL you use as the GitHub App webhook URL (e.g. generate a channel ID with `head -c 30 /dev/random | base64 | tr -dc 'a-zA-Z0-9'` and use `https://smee.io/<that-id>`). If unset, the script generates a random channel ID at deploy time, but you would then need to set this variable and update the GitHub App webhook URL to match. Omit when your cluster has a publicly reachable webhook URL.

The GitHub App must have the following permissions: `checks:write`, `contents:write`,
`issues:write`, `pull_requests:write`.

## What's next

- [Local MultiKueue (Kind)]({{< relref "install-multicluster-local" >}}) - Kind hub + N spokes with MultiKueue for PipelineRun scheduling
- [Onboard a new Application]({{< relref "onboard" >}}) - onboard an application, run builds, tests, and releases
- [GitHub Application Secrets]({{< relref "github-secrets" >}}) - full GitHub App and webhook proxy reference
- [Registry Configuration]({{< relref "registry-configuration" >}}) - configure an external container registry for build and release pipelines
- [API Reference]({{< relref "../reference/konflux.v1alpha1" >}}) - full CR field reference
- [Troubleshooting]({{< relref "troubleshooting" >}}) - solutions to common installation issues
- [Examples]({{< relref "../examples" >}}) - sample Konflux CR configurations
