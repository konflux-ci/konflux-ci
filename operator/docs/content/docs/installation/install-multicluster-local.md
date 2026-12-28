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

{{% alert color="warning" %}}
**Existing single-cluster Kind named `konflux` is deleted.** Hub+spoke needs the
same host ports (UI `9443`, registry `5001`, and related mappings) that
`deploy-local.sh` binds on `konflux`. Kind cannot rename clusters, so when
`HUB_CLUSTER` is the default `konflux-hub` (or any name other than `konflux`),
the script removes the leftover `konflux` cluster and continues with the
hub+spoke layout. Data and add-ons on that single-cluster Kind are lost.
Export anything you need first, or tear down Multicluster later and re-run
`deploy-local.sh` if you want the single-cluster setup again.
{{% /alert %}}

## What it does

1. **Cleanup** — if Kind cluster `konflux` exists and `HUB_CLUSTER` is not
   `konflux`, deletes it in favor of the hub+spoke configuration (frees host
   ports for the hub).
2. **Hub** — runs unmodified `scripts/deploy-local.sh` with `KIND_CLUSTER=konflux-hub`
   (standard Konflux, UI on the hub).
3. **Spokes** — for each spoke, runs `scripts/deploy-spoke-local.sh`
   (`installationType: spoke`: Kind + cert-manager + operator + spoke CR; no Tekton/Kueue yet).
4. **Wire** — installs Kueue, enables TektonConfig kueue Hub/Spoke with CEL
   placement (release PipelineRuns stay on the hub; others go to spokes via
   MultiKueue), applies the same CI MutatingAdmissionPolicy bundle as the hub
   (`dependencies/admission-policies/policy`) on each spoke so build TaskRun
   pods created there have their CPU and memory requests reduced, copies the
   hub Tekton Chains signing key (`signing-secrets` +
   `public-key` in `tekton-pipelines`) to every spoke (fingerprint checked per
   spoke during sync), checks that the hub release public key matches it,
   registers `MultiKueueCluster` + AdmissionCheck, waits until Active,
   optionally verifies hub→spoke API auth, then deploys
   [syncer-service](https://github.com/openshift-pipelines/syncer-service) on
   the hub (Kind fallback: Tekton Operator creates a `SyncerService` CR for Hub
   but the Kubernetes operator does not reconcile it; skips manual apply if
   that CR is already Ready).
5. **Tenant sync** (default on; **experimental**) — creates spoke kubeconfig
   Secrets in `tenant-sync` (scoped `tenant-sync-sa` token + Kind DNS rewrite),
   enables `multiKueueTenantSync` on the hub Konflux CR, then waits for the
   `KonfluxMultiKueueTenantSync` child CR Ready and verifies the CronJob image
   matches the operator. The CronJob syncs claimed tenant Namespaces,
   LocalQueues, and Image Controller registry Secrets referenced by
   `ImageRepository.status.credentials.push-secret` (plus
   `components-namespace-pull` when any ImageRepository exists), so spoke
   builds can push with the same Secret names as the hub (#10842).
   Independent of `SKIP_SECRETS`. Set `ENABLE_MULTIKUEUE_TENANT_SYNC=0` to
   skip.
   This feature and its API are experimental; spec shape and behavior may change
   in non-backward-compatible ways.
   Disabling `multiKueueTenantSync` later deletes the owned `tenant-sync`
   Namespace (and those Secrets) with the child CR — same pattern as other
   optional components that own their Namespace (e.g. telemetry /
   segment-bridge). Re-enable only after recreating the Secrets (re-run this
   wiring, or let external secret tooling refill them). See
   [#10785](https://github.com/konflux-ci/konflux-ci/issues/10785).
   <!-- TODO(#10785): expand optional-component disable / Secret-loss docs beyond
        this Kind path (peers that own their Namespace). -->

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
| `HUB_CLUSTER` | `konflux-hub` | Hub Kind cluster name. If a Kind cluster named `konflux` already exists and this value is not `konflux`, that cluster is deleted automatically (see warning above) |
| `SPOKE_CLUSTER_PREFIX` | `konflux-spoke` | Spokes named `{prefix}-1` … `{prefix}-N` |
| `OPERATOR_INSTALL_METHOD` | `checkout` | `checkout` (Quay:SHA) or `build` (local image) |
| `OPERATOR_IMAGE` | *(unset for checkout)* | Explicit image; for `build`, defaults to `localhost/konflux-operator:local` |
| `OPERATOR_GIT_SHA` | `HEAD` | SHA tag used with `checkout` when `OPERATOR_IMAGE` is unset |
| `KIND_MEMORY_GB` | `6` | Memory per Kind cluster (passed to hub `deploy-local`) |
| `SKIP_SECRETS` | `true` | Passed to hub `deploy-local` |
| `VERIFY_HUB_SPOKE_API` | `1` | Run authenticated hub→spoke API check (`0` to skip) |
| `ENABLE_MULTIKUEUE_TENANT_SYNC` | `1` | Enable hub→spoke tenant Namespace, LocalQueue, pipeline ServiceAccount/RoleBinding, and registry-Secret sync CronJob (`0` to skip). Not related to `SKIP_SECRETS` |
| `FORCE_HUB_REINSTALL` | `0` | Re-run hub `deploy-local` even if Konflux is already Ready |
| `WORK_DIR` | temp under `/tmp` | Parent for a private mode-`700` subdirectory that holds kubeconfigs and MultiKueue tokens (always created via `mktemp` + replace, not symlink-follow; CWE-59). Never written into the parent itself. Deploy also writes a merged `kubeconfig` there for smoke/`kubectl --context` |
| `CONTAINER_TOOL` | auto | `docker` or `podman` |
| `KIND_EXPERIMENTAL_PROVIDER` | *(unset)* | Set to `podman` when using Podman with Kind |
| `ENABLE_REGISTRY_PORT` | `1` (same as `deploy-local`) | Hub registry host-port mapping; auto-set to `0` if the registry host port is still busy after cleanup |
| `REGISTRY_HOST_PORT` | `5001` | Host port for the hub registry when `ENABLE_REGISTRY_PORT=1` |

## Placement: release on hub, builds on spokes

Hub tekton-kueue uses CEL `multiKueue()` (not `multiKueueOverride`) so placement
depends on PipelineRun labels:

| Label | Queue | Where TaskRuns run |
|-------|-------|--------------------|
| `appstudio.openshift.io/service=release` | `hub-pipelines-queue` (no MultiKueue AdmissionCheck) | **Hub** |
| Anything else (typical builds) | `pipelines-queue` via `multiKueue()` | **One spoke** |

`pipelines-queue` (MultiKueue) is applied on the hub in `multikueue-smoke` only
at bootstrap. `default-tenant` / managed tenants opt in via
`Konflux.spec.defaultTenant.localQueue` (or the managed-tenant equivalent);
tenant sync then copies labeled tenant LocalQueues to spokes. Do not bootstrap
an unmanaged `pipelines-queue` into those tenants — that breaks opt-out
cleanup. `hub-pipelines-queue` is still applied in `multikueue-smoke` and, when
those namespaces already exist, also in `default-managed-tenant` and
`default-tenant` so managed/tenant release PipelineRuns can admit on the hub.
Release pipelines need the hub Kubernetes API (Release / Snapshot / related
CRs); builds stay MultiKueue-dispatched (#10711).

Wiring applies `dependencies/multicluster-local/tekton-kueue-config.yaml` after
TektonConfig so `multiKueueOverride` stays `false`. The Hub Tekton operand can
otherwise inject `true` into that ConfigMap, which would force every PipelineRun
onto MultiKueue before CEL runs.

## Smoke: spoke build + hub release

### Go smoke (same as CI)

After a successful deploy, run the MultiKueue Kind assertions
(KFLUXVNGD-1596 / #10711 / #10720). The suite discovers spokes from hub
`MultiKueueCluster` objects, checks Active/Ready on each, asserts tenant-sync
CronJob image co-location and scheduled Namespace/LocalQueue/RoleBinding/
registry-Secret sync (when enabled), asserts hub `syncer-service` is Ready, then:

1. Creates a non-release smoke PipelineRun annotated with
   `pipelinesascode.tekton.dev/git-auth-secret` and asserts the named Secret is
   copied to the executing spoke (Kind stand-in for PaC; no GitHub App required).
2. Creates a non-release smoke PipelineRun and asserts TaskRun pods on exactly
   one spoke (none on the hub).
3. Creates a release-labeled smoke PipelineRun
   (`appstudio.openshift.io/service=release`) and asserts TaskRun pods on the
   hub (none on spokes).

Default sleep is 30s (`MULTIKUEUE_SLEEP_SECONDS`). On exit the suite best-effort
deletes those smoke PipelineRuns and hub smoke tenant Namespace/LocalQueue
objects; Kind clusters and `multikueue-smoke` stay up. Bounded waits print the
run name, spoke contexts, and last Workload/PipelineRun state on failure.

Deploy keeps Kind contexts in private per-cluster files under the work dir
(CWE-59) and prints a merged `kubeconfig` path — point `KUBECONFIG` at that
merged file (CI does the same). Spoke worker RBAC stays least-privilege
(CWE-250): MultiKueue uses cluster-wide discovery watches only (including
TaskRun reads so hub `proxy-aae` can list spoke TaskRuns), with
Job/PipelineRun/Workload/Secret writes RoleBound to `multikueue-smoke` at
bootstrap and to each tenant-sync-managed spoke tenant namespace
(`default-tenant` / `default-managed-tenant` when present).
Secret mutate there is tenant-scoped via that RoleBinding but not name-scoped
(`resourceNames` cannot pin dynamic PaC git-auth Secret names); MultiKueue and
syncer-service share the worker kubeconfig by design (#10720).
Tenant-sync uses a separate spoke ServiceAccount (`tenant-sync-sa`). That
account syncs Namespaces and LocalQueues (plus ClusterQueue `get` for replace
preflight), binds the MultiKueue worker ClusterRole, copies pipeline
ServiceAccounts and runner RoleBindings, and copies Image Controller registry
Secrets. A hub RoleBinding to Role `integration-runner-jobs` is copied with its
roleRef rewritten to ClusterRole `konflux-integration-runner-jobs`. The account
can bind only ClusterRoles `multikueue-sa-workload`,
`appstudio-pipelines-runner`, `konflux-integration-runner`, and
`konflux-integration-runner-jobs`. It cannot create Jobs, delete Pods, or read
pod logs. Spoke bootstrap applies those ClusterRoles with the admin kubeconfig;
the CronJob does not copy them or Roles. Registry Secrets are selected from
`ImageRepository` push-secret status (and `components-namespace-pull` when
needed for SA refs); each copy must still be an Image Controller–labeled
dockerconfig. PaC git-auth, unreferenced pull Secrets, and other tenant Secrets
are not copied. Copies show up on the next successful CronJob minute — a
PipelineRun dispatched before that cannot resolve its ServiceAccount. Not the
Kind admin kubeconfig.

CI runs with one spoke (`SPOKE_COUNT=1`). Exercise both one and two spokes
locally (same `go test` command discovers whatever MultiKueue registered):

```bash
# One spoke (matches CI). Run from the repository root.
./scripts/deploy-multicluster-local.sh
export KUBECONFIG=<merged kubeconfig printed by deploy>
( cd test/go-tests && go test ./multikueuekind/ -v -timeout 60m --ginkgo.v )

# Two spokes (local AC coverage). Also from the repository root
# (subshell keeps cwd at root so this block works after the one above).
SPOKE_COUNT=2 ./scripts/deploy-multicluster-local.sh
export KUBECONFIG=<merged kubeconfig printed by deploy>
( cd test/go-tests && go test ./multikueuekind/ -v -timeout 60m --ginkgo.v )
```

Tenant-sync Kind smoke covers create plus #10709 GC/leave-alone paths (managed
LocalQueue/Namespace delete, unmanaged LocalQueue preserve, unmanaged Namespace
non-adoption and label-removal). Clearing ownership markers on a spoke Namespace
to keep it also leaves managed LocalQueues and the MultiKueue worker RoleBinding
in that Namespace alone (child GC only visits hub-owned Namespaces). The
`pipeline identities` spec copies per-component build ServiceAccounts, the
integration runner, and their runner RoleBindings (the jobs binding references
ClusterRole `konflux-integration-runner-jobs` rather than a copied Role), then
dispatches a build (including a per-task ServiceAccount) and an integration
PipelineRun that creates a Job and reads its pod log. Tenant-sync also binds
ClusterRole `multikueue-sa-workload` in its managed spoke tenant namespaces
(#10720).
Those Its wait on the scheduled CronJob, so prefer a 60m `go test` timeout
when exercising them. Focused filters:

```bash
export KUBECONFIG=<merged kubeconfig printed by deploy>
( cd test/go-tests && go test ./multikueuekind/ -v -timeout 60m --ginkgo.v \
  --ginkgo.focus='GCs managed LocalQueues|unmanaged spoke Namespace' )
```

### Manual long PipelineRun

Apply a long-running PipelineRun **on the hub** (YAML default sleep is 300s).
The kustomizations pin the step image digest (MintMaker-tracked):

```bash
# Non-release → spoke
kustomize build dependencies/multicluster-local/smoke \
  | kubectl --context kind-konflux-hub create -f -

# Release label → hub
kustomize build dependencies/multicluster-local/smoke-release \
  | kubectl --context kind-konflux-hub create -f -
```

Watch assignment on the hub:

```bash
kubectl --context kind-konflux-hub -n multikueue-smoke get pipelineruns,workloads -w
```

Confirm placement (non-release → spoke; release → hub):

```bash
# Non-release: TaskRun pods on a spoke, none on the hub
kubectl --context kind-konflux-spoke-1 -n multikueue-smoke get pods,pipelineruns
# if SPOKE_COUNT=2:
kubectl --context kind-konflux-spoke-2 -n multikueue-smoke get pods,pipelineruns
kubectl --context kind-konflux-hub -n multikueue-smoke get pods

# Release (service=release): TaskRun pods on the hub, none on spokes
kubectl --context kind-konflux-hub -n multikueue-smoke get pods,pipelineruns
kubectl --context kind-konflux-spoke-1 -n multikueue-smoke get pods
```

The samples sleep ~5 minutes (`sleep-seconds` param) so you have time to inspect
which cluster owns the pod. See comments in the smoke / smoke-release fixtures.
Re-apply after deleting any existing smoke PipelineRun in that namespace.

## Teardown

```bash
kind delete cluster --name konflux-hub
kind delete cluster --name konflux-spoke-1
# kind delete cluster --name konflux-spoke-2   # if SPOKE_COUNT=2
```

Also remove the printed work directory when finished (it holds spoke kubeconfigs /
SA tokens). Prefer deleting it especially on shared CI hosts. If you set
`WORK_DIR`, the script creates a private subdirectory under it and prints that
path — remove the subdirectory (or the whole parent if you no longer need it).

## Troubleshooting

| Symptom | Likely cause | What to try |
|---------|--------------|-------------|
| Pods stuck `ContainerCreating`; `disk quota exceeded` / session keyring | Kernel keyring quota | Raise `kernel.keys.maxkeys` / `maxbytes` (see [Linux host limits](#linux-host-limits-important)) |
| `TektonConfig` Ready timeout on spoke | Often keyring/disk pressure, or image pull | Check `kubectl describe pod` on the spoke; fix host limits; re-run |
| Hub `deploy-local` hangs on TektonConfig Ready | Leftover Hub kueue / `proxy-aae` | Script patches kueue off before reinstall; or `FORCE_HUB_REINSTALL=1` after cleanup |
| Hub→spoke verify fails | Inter-container DNS / Podman networking | Prefer Docker, or fix Podman DNS; see script header notes |
| External tool cannot find the Kind cluster | Tool assumes single-cluster name `konflux` (that cluster is deleted by multicluster bootstrap) | Point it at the hub: `KIND_CLUSTER=konflux-hub` |
| Unexpected deletion of Kind `konflux` | Multicluster frees hub host ports | Expected when `HUB_CLUSTER` ≠ `konflux`; see warning at top of this page |
| `checkout` image not found | No Quay image for this SHA | Push/use a SHA that has an image, or `OPERATOR_INSTALL_METHOD=build` |

## CI note

PRs that touch the multicluster scripts, related dependencies, the Go smoke
package, conformance/e2e paths, or the operator may run
`.github/workflows/operator-multikueue-kind-smoke.yaml` (name kept for now),
which bootstraps hub+1 spoke via `deploy-multicluster-local.sh`, writes a
merged Kind kubeconfig for later steps (private per-cluster files alone are
not on the default load path), then runs `go test ./multikueuekind/`
(Active/Ready on every spoke, scheduled tenant Namespace/LocalQueue sync,
pipeline ServiceAccount and runner RoleBinding sync, and a short PipelineRun
with TaskRun pods on exactly one spoke).

On **same-repo** PRs and merge queue, that job also deploys with GitHub/Quay
secrets (`SKIP_SECRETS=false`, `konflux-e2e` CR) and runs full conformance
(`test/e2e/run-e2e.sh`) against the hub context so Multicluster TaskRun
`TEST_OUTPUT` checks (hub `proxy-aae` reading spoke TaskRuns) are exercised
in CI. Local Multicluster still defaults `SKIP_SECRETS=true`. **Fork** PRs
keep smoke-only without secrets (fork workflows cannot use repo secrets).

## Chains signing key (hub → spokes)

Local MultiKueue uses **one** Tekton Chains cosign key pair for the whole
environment (see issue
[#10715](https://github.com/konflux-ci/konflux-ci/issues/10715)).

On this Kind path Chains runs in `tekton-pipelines`, and each spoke receives
that namespace’s `signing-secrets` and `public-key`. The default release
policy verifies `k8s://openshift-pipelines/public-key`. The Kind signing Job
publishes that second public key from the same pair. Wiring refuses to
continue when the two hub public keys differ. Spokes are not given an
`openshift-pipelines` namespace.

OpenShift installs are separate. There Chains and its public key live only in
`openshift-pipelines`, and this local wiring script does not run.

- The hub key comes from the usual `deploy-deps` `tekton-chains-signing-secret`
  Job (`tekton-pipelines/signing-secrets` + `public-key`, plus
  `openshift-pipelines/public-key`).
- Wiring requires non-empty Cosign keys on the hub and each spoke
  (`cosign.key`, `cosign.password`, `cosign.pub` in `signing-secrets`, and
  `cosign.pub` in `public-key`), and copies **only** those keys (whitelist) so
  unexpected Secret entries are not propagated.
- Re-running bootstrap or adding a spoke reuses the hub key. A different
  public fingerprint, or a different `cosign.key` / `cosign.password`, is
  replaced from the hub before MultiKueue registration finishes. A missing
  key is not treated as present.
- Fingerprints use a **canonical** form (`openssl pkey -pubin -outform DER |
  sha256sum`), not raw PEM bytes. The signing Job creates `public-key` via
  shell command substitution, which strips a trailing newline that
  `signing-secrets/cosign.pub` may still carry; raw hashes can disagree even
  when the key material is the same (see [#10753](https://github.com/konflux-ci/konflux-ci/pull/10753)
  review discussion).
- This path does **not** cryptographically prove that `cosign.key` derives
  `cosign.pub` (Cosign keys are password-protected). Kind bootstrap trusts the
  hub Job that minted the pair. It checks that the required keys exist, that
  `cosign.key` and `cosign.password` match the hub, and that the public-key
  fingerprints match.
- Check fingerprints (public material only; safe to log). The hub release
  namespace and the Chains namespace must print the same digest, and every
  spoke Chains namespace must match:

```bash
# Same DER SHA-256 means the public keys match.
# pipefail + set -e: missing/invalid keys fail the loop (do not hash empty input).
# digest: sha256sum on Linux, shasum -a 256 on macOS. Decode via openssl (already
# required below) so Linux/macOS base64 -d vs -D differences do not matter.
set -euo pipefail
digest() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum; else shasum -a 256; fi \
    | cut -d' ' -f1
}
while read -r ctx ns; do
  echo -n "${ctx} ${ns}: "
  kubectl --context "${ctx}" get secret public-key -n "${ns}" \
    -o go-template='{{with index .data "cosign.pub"}}{{.}}{{end}}' \
    | openssl base64 -d -A \
    | openssl pkey -pubin -outform DER | digest
done <<'EOF'
kind-konflux-hub openshift-pipelines
kind-konflux-hub tekton-pipelines
kind-konflux-spoke-1 tekton-pipelines
EOF
```

Spoke provenance verification with the hub public key is tracked under
[#10712](https://github.com/konflux-ci/konflux-ci/issues/10712). Production
MultiKueue should prefer KMS or Sigstore keyless signing instead of copying a
long-lived private key.

## Local bootstrap security notes

These Kind-only mitigations stay in force; do not widen them when fixing
MultiKueue wiring:

| Finding | Mitigation |
|---------|------------|
| CWE-250 (least privilege) | Spoke `multikueue-sa`: cluster-wide discovery is `get`/`list`/`watch` only (namespaces, ClusterQueues, Workloads, Jobs, PipelineRuns, TaskRuns). TaskRun reads are required so hub `proxy-aae` can list spoke TaskRuns in any tenant namespace. Create/update/delete for Jobs/PipelineRuns/Workloads is RoleBound to `multikueue-smoke` (bootstrap) and to each tenant-sync-managed spoke tenant namespace (`multikueue-sa-workload` RoleBinding); Secrets are RoleBound there with `get`/`create`/`update` only (syncer-service; no list/watch/patch/delete) — tenant-scoped, not `resourceNames`-pinned (dynamic PaC git-auth names; shared MultiKueue+syncer worker kubeconfig). Hub `tenant-sync` CronJob SA: cluster-wide Secret `get` only (no `list`) for named ImageRepository push credentials — `resourceNames` cannot scope dynamic names (#10842). Spoke `tenant-sync-sa`: Namespace and LocalQueue management, ClusterQueue `get`, ServiceAccount and RoleBinding management for MultiKueue and pipeline identity sync, `get`+`bind` only on ClusterRoles `multikueue-sa-workload`, `appstudio-pipelines-runner`, `konflux-integration-runner`, and `konflux-integration-runner-jobs`, and Secret `get`/`list`/`create`/`patch`/`delete` for Image Controller registry credential copies (no Job/Pod/pod-log verbs, no Role `bind`, no unscoped `escalate`). Cluster-wide Namespace/LocalQueue/RoleBinding/Secret mutate is required for sync + orphan GC; sync ownership checks do not constrain a stolen hub `tenant-sync-<spoke>` kubeconfig — treat that Secret as blast-radius for those kinds (see `dependencies/multicluster-local/rbac/tenant-sync-sa.yaml`). |
| CWE-59 (symlink / link following) | Kind kubeconfigs and MultiKueue identity files are written under a mode-`700` `mktemp` work dir via temp file + `mv -f` (replace, do not follow a pre-planted symlink). Chains sync uses `mktemp -d` + `umask 077` for temporary key files, then deletes the directory. |
| CWE-214 (sensitive data on argv) | `mc_render` substitutes SA tokens with Bash parameter expansion so secret values never appear on a child-process argv. |
| CWE-22 (path traversal) | Chains secret key names with `/` or `..` are refused before writing extract files. |
| Unexpected Secret keys | Chains sync whitelists Cosign keys only (`cosign.key` / `cosign.password` / `cosign.pub`). |

## Related

- [Local Deployment (Kind)]({{< relref "install-local" >}}) — single-cluster Kind
- [Kueue Integration]({{< relref "../guides/kueue-integration" >}}) — how Tekton + Kueue interact
- [Kueue MultiKueue](https://kueue.sigs.k8s.io/docs/concepts/multikueue/)
