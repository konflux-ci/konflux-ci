---
name: konflux-pr-review
description: >-
  Use when reviewing pull requests in konflux-ci/konflux-ci. Review the
  claimed behavior, callers, tests, and design, then apply the repo-wide
  checks.
---

# PR Review

Review the change, then apply the repo checks below. This includes pull
requests opened by agents. Skip companion-eligible MintMaker/Renovate
parents. A companion pull request follows the companion checklist instead
of the review section below. See
[companion-pr-review](../companion-pr-review/SKILL.md).

## Lock-file-only PRs

Skip review for PRs that only update lock files (`package-lock.json`,
`yarn.lock`). Approve without sub-agents and apply `ready-for-merge` if CI
passes. If the diff also touches non-lock files, fall through to normal review.

## CWE security pass

When the fullsend review agent is producing the review result, follow
[cwe-security-review](../cwe-security-review/SKILL.md) on every review
that is not skipped. Same skips as this skill: lock-file-only PRs and
companion-eligible MintMaker/Renovate parents. Keep that skill's
sentence in the posted review body when the pass runs, including when
it finds nothing, and when the pass is skipped. A skip says that the
skill did not run and why.

## Review the change

Skip this section for a companion pull request. Use the companion skill's mechanical-diff and CI checklist. Keep the CWE pass. An unexpected structural change is escalated as that skill says.

For each behavior the pull request claims, name its implementation. That is a code path or a changed value. A missing implementation, one that contradicts the claim, or an ignored error treated as success is `request-changes`. Code that matches itself while the claim is only unclear uses `comment`.

For behavior the description never mentions, judge it by what a person using the change would expect. An unstated case that does the wrong thing is a finding. Grade it by the effect on that person.

Trace each changed symbol to its callers, and check a new or changed default for which environments pick it up. A caller broken by the change is `request-changes`.

For every deleted or changed line, check that the old behavior is preserved, replaced on purpose, or unused. A name that is still referenced after it is removed is `request-changes`.

For each new branch, error return, and state transition, name the test that exercises it. The test must assert the behavior. A new branch with no test, or a test that still passes if the change is reverted, is `comment`.

A style note or a nit is `comment`. Each finding names the file and line, why it matters, and how to fix it. Approve only after these checks were done on the diff.

## Upstream / downstream hygiene

This repo is upstream. Diffs must not name specific downstream consumers.

```bash
# Flag only occurrences introduced by this PR (covers .github/, .tekton/, etc.).
# Allow AGENTS.md and this skill (they document the ban by example).
git diff origin/main...HEAD -- . ':!AGENTS.md' ':!skills/konflux-pr-review/**' \
  | rg -n '^\+.*infra-deployments'
```

If that prints matches:

- **Request changes** — replace with generic phrasing ("in some environments",
  "by external policies", "legacy / external consumers") that still flags
  possible downstream impact without naming a consumer.
- Do **not** accept "based on" / "copied from" comments that link a named
  downstream repo.

Also flag other named consumer repos or internal deployment URLs introduced
without a clear upstream need.

## Test framework consistency

When a PR touches test files, verify framework and assertion consistency with the
target file and its neighbors. The repo intentionally uses mixed styles
(Ginkgo/Gomega, `testing.T`+Gomega, testify, plain `testing.T`) across different
packages — see AGENTS.md § Code Style for the locality rule. Do not request
framework conversion unless the PR itself introduces an inconsistent mix
**within** a package that has no precedent for that style.

Apply [ginkgo-testing](../ginkgo-testing/SKILL.md) patterns only to tests that
use Ginkgo/Gomega.

## Also apply when relevant

| Diff touches | Skill / rule |
|--------------|--------------|
| `go.mod` / Go pins | [go-toolchain-upgrade](../go-toolchain-upgrade/SKILL.md) |
| MintMaker/Renovate companion flow | [companion-pr-review](../companion-pr-review/SKILL.md) |
| Ginkgo tests | [ginkgo-testing](../ginkgo-testing/SKILL.md) (applies only when Ginkgo/Gomega is the established style) |
| `operator/upstream-kustomizations/` | Rebuild manifests; [update-upstream-deps](../update-upstream-deps/SKILL.md) |
