# Go toolchain upgrade — reference

Paths are in **external** repos unless noted. Grep current image tags before editing.

## Dependency overview

```
konflux-ci/konflux-ci (no root go.mod)
  ├─► operator/go.mod, test/go-tests/go.mod, operator/docs/go.mod
  ├─► GitHub Actions — operator-test, operator-lint, operator-test-e2e (test/go-tests)
  ├─► deploy-konflux-on-ocp.sh → cd operator && make install (Prow; not all GA jobs)
  ├─► test/e2e/run-e2e.sh → test/go-tests
  └─► openshift/release — konflux-ci build_root, install-operator/e2e (from: src)
```

**Cluster version ≠ builder version:** `__ocp420` configs test OCP 4.20 but may use
`rhel-9-release-golang-1.26-openshift-5.0` for `build_root`.

## openshift/release — konflux-ci/konflux-ci

| Area | Update |
|------|--------|
| `ci-operator/config/konflux-ci/konflux-ci/konflux-ci-konflux-ci-main*.yaml` | `build_root` |
| `ci-operator/step-registry/konflux-ci/install-operator/`, `e2e-tests/` | `from: src` (uses `build_root`) |
| `ci-operator/config/konflux-ci/community-catalog/` | separate catalog jobs |

Jobs: `konflux-e2e-v420`, `konflux-e2e-v420-optional`, `konflux-e2e-v420-arm64-optional`.

No `golang-1.26-openshift-4.21` tag may exist—use a newer stream (e.g. `1.26-openshift-5.0`)
while keeping `releases.*.version: "4.20"`.

```bash
cd openshift/release
make ci-operator-prowgen WHAT='--config-dir ci-operator/config/konflux-ci/konflux-ci'
```

## PR template (significant only)

```markdown
## Go toolchain impact
**New minimum Go:**
### konflux-ci/konflux-ci
- Modules touched:
### openshift/release
- [ ] build_root / golang tags:
- [ ] Rehearse e2e:
### Merge order
```

## Grep helpers

Use **`rg`** ([ripgrep](https://github.com/BurntSushi/ripgrep)) or `grep -r` from the repo root.

```bash
# openshift/release
rg 'golang-1\.' ci-operator/config/konflux-ci/
rg 'build_root' ci-operator/config/konflux-ci/konflux-ci/
rg 'from: src' ci-operator/step-registry/konflux-ci/

# konflux-ci/konflux-ci
rg '^go 1\.' operator/go.mod test/go-tests/go.mod operator/docs/go.mod
rg 'GOTOOLCHAIN|golang|go version' deploy-konflux-on-ocp.sh test/e2e/run-e2e.sh .github .tekton
```

## CI log signatures

| Log | Likely cause |
|-----|----------------|
| `go.mod requires go >= 1.26` / `running go 1.25` | Stale Prow `build_root` |
| `GOTOOLCHAIN=auto` but env is `local` | RHEL builder; bump image |
