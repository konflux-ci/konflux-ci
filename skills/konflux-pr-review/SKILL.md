---
name: konflux-pr-review
description: >-
  Use when reviewing a pull request in konflux-ci/konflux-ci, including
  agent-authored PRs. A pass that only summarizes the diff is not this review.
---

# PR Review

Review the change, then apply the repo checks below. This includes pull
requests opened by agents. Skip companion-eligible MintMaker/Renovate
parents. A companion pull request follows the companion checklist instead
of the review section below. See
[companion-pr-review](../companion-pr-review/SKILL.md).

The patch is the list of edits. The review is the tree at the PR head.
Check out that commit and read the changed files. Do not review from
`gh pr diff` alone.

When `$FULLSEND_OUTPUT_DIR` is set, write the result file. Do not post it
yourself, and do not launch a sub-agent for this review or for the CWE
pass. When a person asked for the review in an editor, present the record
below and do not post to GitHub until they explicitly say to post.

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

In an editor session that has a security-review sub-agent, that sub-agent
is this pass. Paste its table, or the sentence `No CWE-699 weaknesses introduced or surfaced.` Do not assign CWE IDs yourself. Do not launch that sub-agent from the fullsend review agent.

## Review the change

Skip this section for a companion pull request. Use the companion skill's mechanical-diff and CI checklist. Keep the CWE pass. An unexpected structural change is escalated as that skill says.

For each behavior the pull request claims, name its implementation. That is a code path or a changed value. A missing implementation, one that contradicts the claim, or an ignored error treated as success is `request-changes`. Code that matches itself while the claim is only unclear uses `comment`.

For behavior the description never mentions, judge it by what a person using the change would expect. An unstated case that does the wrong thing is a finding. Grade it by the effect on that person.

### Outside the hunk

Do these before the verdict. Each hit is a finding. `request-changes` when a person using the change gets the wrong result. `comment` when the result is easy to miss, or when the test does not prove the claim. A style note stays a `comment`. Do not drop a hit because the description never claimed it, because the line the bug depends on was not edited, or because a neighbor uses the same timeout.

Put the finding on a line that appears on the new side of the diff. When the bug is an unchanged line, use the new line that calls it or depends on it.

1. **Control flow around a new call.** In the function that now calls the new code, read every return, including returns this diff did not edit. An early return that skips the new work on a path a running cluster actually hits is a finding. Say which reconcile, secret, or flag takes that return.

2. **Status leaves the file.** A new condition or error is not done when it is set. Find who copies it: parent status, aggregated Ready, `HandleApplyError`, or the same helper. File a finding when the default or disabled path publishes a False condition that a parent copies onto an otherwise healthy object, or when an expected wait (finalizer, NotFound, object still Terminating) is reported as an apply failure. Name the condition reason and the message string the object will show.

3. **Tests that do not run the change.** For each new behavior, name the test and the assertion. A test that still passes if that behavior is deleted is a `comment`. Say which script, API call, or branch the test must execute. Creating the object the script would create is not that test.

### Callers, deletions, and branches

Trace each changed symbol to its callers, and check a new or changed default for which environments pick it up. A caller broken by the change is `request-changes`.

For every deleted or changed line, check that the old behavior is preserved, replaced on purpose, or unused. A name that is still referenced after it is removed is `request-changes`.

For each new branch, error return, and state transition, name the test that exercises it. The test must assert the behavior. A new branch with no test is `comment`.

Read the code the new code calls, and the code that calls it, far enough to see ownership, watches, and cleanup. A controller change includes who owns the object, what a conflict does, and what happens when a watch was not registered because a CRD was missing at process start.

Check scripts, defaults, and RBAC the diff changes. A new default that existing environments pick up is a finding when it changes their behavior.

### Record

Approve only after the outside-the-hunk checks and the branch-to-test naming are done. An empty findings list means those checks found nothing.

In an editor session, present these sections and stop. Do not post.

- **Summary** — what the PR does
- **What looks good**
- **Security (CWE)** — the pass result from the CWE section, unchanged
- **Suggestions / Concerns** — file, line, current behavior, the change to make, and severity (`minor nit`, `suggestion`, or `concern`)
- **Regression Risks** — old behavior, how this diff breaks it, who hits it
- **Test Coverage Gaps** — file, function, the untested case, and what a test should assert
- **Test Strategy** — whether a green suite can hide a broken feature
- **Potential Issues** — operational failures that are not CWE findings
- **Overall Assessment**

When `$FULLSEND_OUTPUT_DIR` is set, do not use those headings as the review body. Each suggestion, regression, test gap, and potential issue is a finding with `file`, `line`, and a description that includes why it matters and the change to make. The body stays the hidden SHA comment, the CWE sentence, and either `Looks good to me` or `## Review`.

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
