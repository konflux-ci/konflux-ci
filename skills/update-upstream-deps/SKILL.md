---
name: update-upstream-deps
description: Update upstream Konflux component versions. Use when bumping component versions, updating refs, or syncing to latest upstream.
---

# Update Upstream Dependencies

## How Versions Are Pinned

Each `operator/upstream-kustomizations/<component>/core/kustomization.yaml` pins:
- `?ref=<SHA>` — git commit
- `newTag: <SHA>` — image tag (must match)

## Component → Upstream Repo

| Component | Upstream |
|-----------|----------|
| build-service | `konflux-ci/build-service` |
| integration | `konflux-ci/integration-service` |
| release | `konflux-ci/release-service` |
| image-controller | `konflux-ci/image-controller` |
| application-api | `konflux-ci/application-api` |
| enterprise-contract | `conforma/crds` |

Other components (cli, ui, registry, namespace-lister, etc.) have local-only configs or different structures.

## Update Methods

### Automated

Renovate proposes ref/tag bumps via `renovate.json`. MintMaker/Renovate pin-only PRs may spawn a manifest companion PR — see [companion-pr-review](../companion-pr-review/SKILL.md) for review/skip rules (agents); see `CONTRIBUTING.md` for maintainer merge guidance.

### Manual

1. Get latest SHA from upstream repo
2. Edit `operator/upstream-kustomizations/<component>/core/kustomization.yaml`:
   - Update `?ref=<SHA>`
   - Update `newTag: <SHA>`
3. Rebuild:
   ```bash
   kustomize build operator/upstream-kustomizations/<component> > \
     operator/pkg/manifests/<component>/manifests.yaml
   ```

## Scripts

| Script | Purpose |
|--------|---------|
| `operator/pkg/manifests/rebuild-upstream-manifests.sh` | Rebuilds all embedded manifests and envtest CRDs |

## Regenerating Manifests After Source Changes

Files under `operator/upstream-kustomizations/<component>/` are **source inputs** to `kustomize build`. The rendered output lives at `operator/pkg/manifests/<component>/manifests.yaml`. After modifying any file in the `upstream-kustomizations/` tree (scripts, patches, `kustomization.yaml`, etc.) you **must** regenerate the corresponding rendered manifests before committing.

**Rebuild a single component** (same command as the Manual method above):

```bash
kustomize build operator/upstream-kustomizations/<component> \
  > operator/pkg/manifests/<component>/manifests.yaml
```

**Rebuild all components** (when changes span multiple components):

```bash
./operator/pkg/manifests/rebuild-upstream-manifests.sh "$(pwd)"
```

The CI check **`verify-manifests-in-sync`** will fail if rendered manifests are out of sync with their source kustomizations.

## Note: Pipeline Bundles

`build-pipeline-config.yaml` contains image digests (not git SHAs). Managed separately by Renovate.
