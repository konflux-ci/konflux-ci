---
title: "Local MultiKueue (Kind hub + spokes)"
linkTitle: "Local MultiKueue (Kind)"
weight: 2
description: "Deploy a Kind hub and N spoke clusters with MultiKueue wiring for local Tekton PipelineRun scheduling."
---

This guide covers `scripts/deploy-multicluster-local.sh`: a local Kind **hub** plus
**N spoke** clusters with [MultiKueue](https://kueue.sigs.k8s.io/docs/concepts/multikueue/)
wired so PipelineRuns created on the hub can run on spokes.

It is for **local development and CI bootstrap only**. Single-cluster Kind setup
remains [Local Deployment (Kind)]({{< relref "install-local" >}}) via `deploy-local.sh`.

## What it does

1. **Cleanup** — if a single-cluster Kind named `konflux` exists (from
   `deploy-local.sh`) and `HUB_CLUSTER` is not `konflux`, deletes it so the hub
   can bind the usual host ports. Multicluster replaces that local deploy.
2. **Hub** — runs unmodified `scripts/deploy-local.sh` with `KIND_CLUSTER=konflux-hub`
   (standard Konflux, UI on the hub).
3. **Spokes** — for each spoke, runs `scripts/deploy-spoke-local.sh`
   (`installationType: spoke`: Kind + cert-manager + operator + spoke CR; no Tekton/Kueue yet).
4. **Wire** — installs Kueue, enables TektonConfig kueue Hub/Spoke, registers
   `MultiKueueCluster` + AdmissionCheck, waits until Active, optionally verifies
   hub→spoke API auth.

Manifests live under `dependencies/multicluster-local/`. Shared shell helpers are in
`scripts/helpers/`.

## Prerequisites

Same tools as [Local Deployment (Kind)]({{< relref "install-local#prerequisites" >}}),
plus enough host capacity for multiple Kind nodes:

| | Recommendation |
|---|---|
| **CPU** | 8+ cores preferred for hub + 2 spokes |
| **RAM** | 16+ GB free (script defaults `KIND_MEMORY_GB=6` per cluster) |
| **Tools** | kind, kubectl, kustomize, make, openssl, podman or docker |

Copy `scripts/deploy-local.env` as for a normal local deploy. The multicluster
script loads it with the same precedence as `deploy-local.sh` (caller env >
env file > defaults) so hub and spokes share operator image / method settings.
Multicluster defaults `SKIP_SECRETS=true` so you can bootstrap without
GitHub/Quay secrets; set secrets in `deploy-local.env` if you need full hub
integrations.

### Linux host limits (important)

Multiple Kind clusters create many pods. Raise these **before** a long run if you
hit timeouts or pods stuck in `ContainerCreating`:

**inotify** (best-effort; the script also tries via sudo):

```bash
sudo sysctl fs.inotify.max_user_watches=524288
sudo sysctl fs.inotify.max_user_instances=512
```

**kernel keyrings** (common failure under Podman + several Kind clusters):

```bash
# Symptom: "unable to create session key: disk quota exceeded"
sudo sysctl -w kernel.keys.maxkeys=2000
sudo sysctl -w kernel.keys.maxbytes=2000000
```

Persist under `/etc/sysctl.d/` if you use this often.

Hub→spoke API uses Kind container DNS (`<spoke>-control-plane:6443`). That needs
working inter-container DNS (Docker, or Podman with equivalent networking).
`VERIFY_HUB_SPOKE_API` (default on) fails fast if resolution or auth does not work.

## Quick start

{{% alert color="info" %}}
If you use Podman with Kind (or have both Docker and Podman and prefer Podman),
set the provider explicitly before running the script — same as
[Local Deployment (Kind)]({{< relref "install-local" >}}):

```bash
export KIND_EXPERIMENTAL_PROVIDER=podman
```
{{% /alert %}}

```bash
# Hub + 1 spoke (default)
./scripts/deploy-multicluster-local.sh

# Hub + 2 spokes
SPOKE_COUNT=2 ./scripts/deploy-multicluster-local.sh
```

Default operator install method is **`checkout`** (Quay image for the current git
SHA), same as `deploy-local.sh`. For a local image:

```bash
OPERATOR_INSTALL_METHOD=build ./scripts/deploy-multicluster-local.sh
```

When finished, the script prints stage timings, the hub UI URL
(`https://localhost:9443`), and demo credentials.

### Useful environment variables

| Variable | Default | Description |
|----------|---------|-------------|
| `SPOKE_COUNT` | `1` | Number of spoke Kind clusters |
| `HUB_CLUSTER` | `konflux-hub` | Hub Kind cluster name (default differs from single-cluster `konflux`; leftover `konflux` is deleted automatically) |
| `SPOKE_CLUSTER_PREFIX` | `konflux-spoke` | Spokes named `{prefix}-1` … `{prefix}-N` |
| `OPERATOR_INSTALL_METHOD` | `checkout` | `checkout` (Quay:SHA) or `build` (local image) |
| `OPERATOR_IMAGE` | *(unset for checkout)* | Explicit image; for `build`, defaults to `localhost/konflux-operator:local` |
| `OPERATOR_GIT_SHA` | `HEAD` | SHA tag used with `checkout` when `OPERATOR_IMAGE` is unset |
| `KIND_MEMORY_GB` | `6` | Memory per Kind cluster (passed to hub `deploy-local`) |
| `SKIP_SECRETS` | `true` | Passed to hub `deploy-local` |
| `VERIFY_HUB_SPOKE_API` | `1` | Run authenticated hub→spoke API check (`0` to skip) |
| `FORCE_HUB_REINSTALL` | `0` | Re-run hub `deploy-local` even if Konflux is already Ready |
| `WORK_DIR` | temp under `/tmp` | Kubeconfigs and MultiKueue tokens (auto temp dir is mode `700`; caller-supplied paths are not chmod'd) |
| `CONTAINER_TOOL` | auto | `docker` or `podman` |
| `KIND_EXPERIMENTAL_PROVIDER` | *(unset)* | Set to `podman` when using Podman with Kind |
| `ENABLE_REGISTRY_PORT` | `1` (same as `deploy-local`) | Hub registry host-port mapping; auto-set to `0` if the registry host port is still busy after cleanup |
| `REGISTRY_HOST_PORT` | `5001` | Host port for the hub registry when `ENABLE_REGISTRY_PORT=1` |

## Smoke: schedule a PipelineRun onto a spoke

After a successful deploy, apply a long-running PipelineRun **on the hub**:

```bash
kubectl --context kind-konflux-hub create -f dependencies/multicluster-local/smoke-pipelinerun.yaml
```

Watch assignment on the hub:

```bash
kubectl --context kind-konflux-hub -n multikueue-smoke get pipelineruns,workloads -w
```

Confirm the task pod runs on a spoke (not the hub):

```bash
kubectl --context kind-konflux-spoke-1 -n multikueue-smoke get pods,pipelineruns
# if SPOKE_COUNT=2:
kubectl --context kind-konflux-spoke-2 -n multikueue-smoke get pods,pipelineruns
kubectl --context kind-konflux-hub -n multikueue-smoke get pods
```

The sample sleeps ~5 minutes (`sleep-seconds` param) so you have time to inspect
which cluster owns the pod. See comments in
`dependencies/multicluster-local/smoke-pipelinerun.yaml` for more commands.

## Teardown

```bash
kind delete cluster --name konflux-hub
kind delete cluster --name konflux-spoke-1
# kind delete cluster --name konflux-spoke-2   # if SPOKE_COUNT=2
```

Also remove `WORK_DIR` if the deploy printed a path under `/tmp` (contains spoke
kubeconfigs / SA tokens). Prefer deleting it when finished, especially on shared CI hosts.

## Troubleshooting

| Symptom | Likely cause | What to try |
|---------|--------------|-------------|
| Pods stuck `ContainerCreating`; `disk quota exceeded` / session keyring | Kernel keyring quota | Raise `kernel.keys.maxkeys` / `maxbytes` (see [Linux host limits](#linux-host-limits-important)) |
| `TektonConfig` Ready timeout on spoke | Often keyring/disk pressure, or image pull | Check `kubectl describe pod` on the spoke; fix host limits; re-run |
| Hub `deploy-local` hangs on TektonConfig Ready | Leftover Hub kueue / `proxy-aae` | Script patches kueue off before reinstall; or `FORCE_HUB_REINSTALL=1` after cleanup |
| Hub→spoke verify fails | Inter-container DNS / Podman networking | Prefer Docker, or fix Podman DNS; see script header notes |
| External tool cannot find the Kind cluster | Tool assumes single-cluster name `konflux` | Point it at the hub: `KIND_CLUSTER=konflux-hub` |
| `checkout` image not found | No Quay image for this SHA | Push/use a SHA that has an image, or `OPERATOR_INSTALL_METHOD=build` |

## CI note

PRs that touch the multicluster scripts, related dependencies, or the operator may
run `.github/workflows/operator-spoke-kind-smoke.yaml`, which currently bootstraps
hub+1 spoke via `deploy-multicluster-local.sh`, then creates a short
`smoke-pipelinerun.yaml` and asserts the TaskRun pod runs on the spoke (not the
hub). That CI job may later revert to spoke-only readiness.

## Related

- [Local Deployment (Kind)]({{< relref "install-local" >}}) — single-cluster Kind
- [Kueue Integration]({{< relref "../guides/kueue-integration" >}}) — how Tekton + Kueue interact
- [Kueue MultiKueue](https://kueue.sigs.k8s.io/docs/concepts/multikueue/)
