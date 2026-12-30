---
name: konflux-pr-review
description: >-
  Use when reviewing a pull request in konflux-ci/konflux-ci, including
  agent-authored PRs. A pass that only summarizes the diff is not this review.
---

# PR Code Review

Review a pull request in konflux-ci/konflux-ci. Run the review from the full
pull-request-head clone. In a Fullsend run,
`scripts/konflux-review-preflight.sh` clones the repository at the PR head into
`$FULLSEND_OUTPUT_DIR/pr-head`; do not create a second checkout. Outside
Fullsend, a worktree is acceptable and preferred when the current checkout is
not the pull-request head; keep the main workspace on its current branch.

## Preflight

In a Fullsend run, run `bash scripts/konflux-review-preflight.sh` before this
skill. It fetches PR metadata from the GitHub API, clones the repository at the
PR head to `$FULLSEND_OUTPUT_DIR/pr-head`, and verifies that the diff is
non-empty. If it exits non-zero, stop and report `missing-context`; do not
review from a changed-files-only tree.

Outside Fullsend, create or enter a worktree at the pull-request head when
needed, then apply the same checks: verify that the full pull-request-head tree
is available, verify that `git rev-parse HEAD` equals the pull request's
`headRefOid`, and verify that the diff against the resolved base is non-empty.
If any check fails, stop and report `missing-context`.

Every review includes the CWE security subagent below. The structured
review is incomplete until that subagent has returned.

When `$FULLSEND_OUTPUT_DIR` is set, do not post to GitHub and do not wait
for a person. Write the result in [Expected output](#expected-output).
When a person is driving the review, present the structured review and do
not post until they explicitly say to post.

Skip companion-eligible MintMaker/Renovate parents. A companion pull
request follows [companion-pr-review](../companion-pr-review/SKILL.md)
instead of the review below. Keep the CWE skip sentence that skill and
the agent prompt require.

## Lock-file-only PRs

Skip review for PRs that only update lock files (`package-lock.json`,
`yarn.lock`). Approve without sub-agents and apply `ready-for-merge` if CI
passes. If the diff also touches non-lock files, fall through to normal review.

## 1. Fetch PR metadata and the authoritative diff

Always fetch metadata and the diff from the GitHub API first. These are
the source of truth for which lines changed. The review itself is the
tree at the pull request head. Read the changed files there. Do not
review from `gh pr diff` alone.

When `~/.cursor/skills/address-pr-review-comments/gh-api-read.sh` exists,
use that read-only shim instead of `gh api` for API calls. Otherwise use
`gh` for GET requests.

- `gh pr view <number>` with JSON fields: title, author, body, state, headRefOid, base/head branches, file list, stats.
- `repos/{owner}/{repo}/pulls/<number>/files` for the per-file patches (use `--paginate` for large PRs). This is the exact diff GitHub shows.

## 2. Resolve the base ref and run the CWE subagent

Use the pull-request-head clone for every remaining step. In Fullsend, stay in
`$FULLSEND_OUTPUT_DIR/pr-head`. Outside Fullsend, stay in the checkout or
worktree selected for this review; do not modify the main workspace branch.

### Resolve the base ref

The comparison point is the pull request's base from step 1: `baseRefName` and `baseRefOid`. Do not assume `upstream/main` or `upstream/development`. A fullsend checkout has `origin`, and a pull request may target a branch other than `main`.

1. If `git cat-file -e <baseRefOid>^{commit}` succeeds, BASE_REF is that commit.
2. Otherwise, if `git rev-parse --verify origin/<baseRefName>` succeeds, BASE_REF is that ref.
3. Otherwise, if `git rev-parse --verify upstream/<baseRefName>` succeeds, BASE_REF is that ref.
4. If none of those exist, the local base is unavailable. Review from the per-file patches fetched in step 1. Do not diff against a different branch.

Use `$BASE_REF` for local diffs when it was resolved (for example `git diff $BASE_REF...HEAD`).

### CWE security subagent

Required on every review that is not skipped, after `BASE_REF` is resolved and before the structured review is written. Launch one fresh security subagent and wait for it.

This skill is the request for that security review. Do not skip it because the change looks safe, is documentation, is small, or because the user did not say "security" again.

- `subagent_type`: `security-review`
- `description`: `Security Review`
- `run_in_background`: false
- Omit `model`. The subagent then uses the same model as the parent. Do not pass a different model slug.
- Do not resume a previous security-review agent
- `Full Repository Path`: absolute path of the full pull-request-head clone,
  not the read-only default-branch checkout or a changed-files-only tree
- `Diff`: `branch changes`
- `Base Branch`: the resolved `BASE_REF`, or `baseRefName` when the local base is unavailable

Use this prompt exactly:

```text
Full Repository Path: <clone absolute path>
Diff: branch changes
Base Branch: <BASE_REF, or baseRefName when the local base is unavailable>
Head SHA: <headRefOid from step 1>
Custom Instructions:
Review only the changes in this diff. Judge them against CWE-699 Software Development and its descendant weaknesses (https://cwe.mitre.org/data/definitions/699.html).

Before reviewing, verify that the full repository path exists and is non-empty, that `git -C <full repository path> rev-parse HEAD` equals the Head SHA above, and that the diff against the base branch is non-empty. If any check fails, reply with only "CWE security review missing context: <reason>" where <reason> is "full repository path is unavailable", "HEAD does not match pull-request head", or "diff is empty or unreadable".

Report a weakness only when this change introduces it or surfaces it.
- Introduced: the weakness is new in this diff.
- Surfaced: the weakness already existed, and this diff makes it reachable, removes or weakens a control, moves a trust boundary, or feeds untrusted data into an existing sink.
Omit weaknesses in code this change does not affect. Omit anything you cannot map to a specific CWE-699 weakness. Omit test-quality notes, style notes, and general quality notes. Report a CWE weakness in executable test code and test helpers. CI runs those files with a GitHub token and Kubernetes administrator access.

Reply with only a markdown table (highest severity first), the single sentence "No CWE-699 weaknesses introduced or surfaced.", or "CWE security review missing context: <reason>" when the diff cannot be reviewed.

| Severity | CWE | Effect | Location | Weakness |
| High, Medium, or Low | CWE-NNN name | Introduced or Surfaced | file:line | How this change causes it |
```

If the call fails because the prompt or path was wrong, correct it and retry once. On any other failure, retry once with the same prompt. If `Base Branch` is the only problem, retry once with `baseRefName`. If it still fails, do not invent findings.

**Red flags — stop and launch the subagent:**

- Doing the CWE pass yourself instead of launching the subagent
- Passing `model` or choosing a different model than the parent
- Writing the structured review before the subagent returns
- Pointing `Full Repository Path` at a different checkout
- Skipping because the diff looks harmless

The Security (CWE) section is one of these, and nothing else:

1. The subagent's table, unchanged
2. `No CWE-699 weaknesses introduced or surfaced.`
3. `CWE security review missing context: <reason>` — treat this as a review failure for missing context, not a clean result
4. `CWE security subagent failed: <short error>`

If the subagent returns findings in another shape, paste that output. Do not assign CWE IDs yourself.

On a fullsend run, also follow [cwe-security-review](../cwe-security-review/SKILL.md) for how each weakness becomes a finding. The Security (CWE) section stays the subagent result.

## 3. Understand context

When the diff changes a controller, reconciler, synchronizer, Kubernetes object
copy/mirroring logic, or the RBAC used by one of those components, read and
apply [references/reconciler-lifecycle-review.md](references/reconciler-lifecycle-review.md).
Complete its lifecycle and authorization checks before deciding the verdict.

- Read existing files being modified to understand codebase patterns, conventions, and architecture.
- Trace symbols back to definitions and usages. Do not review a hunk in isolation.
- In the function that now calls new code, read every return, including returns this diff did not edit. An early return that skips the new work on a path a running cluster actually hits is a finding. Say which reconcile, secret, or flag takes that return.
- A new condition or error is not finished when it is set. Find who copies it: parent status, aggregated Ready, `HandleApplyError`, or the same helper. A False condition on the default or disabled path that a parent copies onto an otherwise healthy object is a finding. An expected wait (finalizer, NotFound, object still Terminating) reported as an apply failure is a finding. Name the condition reason and the message string the object will show.
- Understand reconciliation, ownership, and watch patterns if it is a controller change. Include who owns the object, what a conflict does, and what happens when a watch was not registered because a CRD was missing at process start.
- Check completeness: are all relevant files updated? Are there files that should have been changed but were not?
- **Design review**: Does the approach fit the problem? Are there simpler or more idiomatic alternatives? Are responsibilities cleanly separated, or are concerns conflated? (for example polling vs event-driven, tight coupling vs loose coupling, shared mutable state vs message passing.)
- **Deployment and configuration**: Review scripts, config files, and defaults that changed. Check whether default behavior shifts affect existing environments (local dev, CI, production). Flag test-only resources that leak into non-test paths.

## 4. Analyze test coverage

Before writing the review, systematically assess whether the PR has sufficient test coverage:

- **Inventory what changed**: list every new or modified function, method, type, conditional branch, and error path from the diff.
- **Find existing tests**: for each item in the inventory, search for tests that exercise it. Check `*_test.go` files in the same package, integration test directories, and E2E test suites.
- **Identify gaps**: any changed code path without a corresponding test is a gap. Prioritize gaps in:
  - New public API surface (exported functions, new CRD fields, new CLI flags)
  - Error handling and validation logic
  - Conditional branches (especially newly added else/default/fallback cases)
  - State transitions and reconciliation logic
  - Security-sensitive paths (authz checks, input sanitization)
- **Evaluate existing tests against the change**: do pre-existing tests still validate the modified behavior, or have they become stale after the change?
- **Check for test-only changes without corresponding code changes** (and the reverse): a PR that changes behavior but does not update tests, or updates tests without corresponding code changes, is suspicious.
- **Tests that do not run the change**: for each new behavior, name the test and the assertion. A test that still passes if that behavior is deleted is a finding. Say which script, API call, or branch the test must execute. Creating the object the script would create is not that test.

Record all findings. They feed into the "Test Coverage Gaps" section of the structured review.

## 5. Check for regressions

Before writing the review, actively look for ways the PR could break existing functionality:

- **Diff the upstream base**: run `git diff $BASE_REF...HEAD` to identify all removed or changed lines relative to the upstream branch. For each deletion or modification, verify the old behavior is either preserved, intentionally replaced, or no longer needed.
- **Trace callers of changed functions and scripts**: search the codebase for every call site, pipeline reference, or parameter usage of modified symbols. Confirm callers still work with the new signatures, defaults, and semantics. A caller broken by the change is a finding.
- **Check parameter and result changes**: if a task, pipeline, or function changes its parameters, defaults, output format, or exit codes, verify that all consumers handle the new contract. Look for hard-coded assumptions that would silently break.
- **Review removed or renamed code paths**: when code is deleted or renamed, search for references that still point to the old name or path. Flag any orphaned references.
- **Examine conditional logic changes**: if conditionals (`if`/`else`, `when` expressions, shell `[[ ]]` tests) are modified, enumerate the cases that the old logic handled and verify none are dropped.
- **Verify backward compatibility**: if the change is in a shared or reusable component (step action, shared task, library script), check whether other pipelines or tasks that depend on it still function.
- **Test coverage for regressions**: check whether existing tests still cover the modified behavior, and whether new tests are needed to guard against the specific regressions identified above.

For each behavior the pull request claims, name its implementation. A missing implementation, one that contradicts the claim, or an ignored error treated as success is a finding. For behavior the description never mentions, judge it by what a person using the change would expect. Do not drop a hit because the description never claimed it, because the line the bug depends on was not edited, or because a neighbor uses the same timeout.

## 6. Provide a structured review

When a person is driving the review, stop here. Present the review and wait for explicit approval before posting.

The user may:

- Ask follow-up questions about specific suggestions
- Challenge assumptions or provide additional context
- Ask you to drop, rephrase, or add review comments
- Decide some points are not worth raising

Do not post comments until the user explicitly tells you to. There is no implicit approval. The user must say something like "post it", "go ahead", "submit the review", or similar.

When `$FULLSEND_OUTPUT_DIR` is set, do not wait. The same text is the `body` in [Expected output](#expected-output).

### Summary

One paragraph: what the PR does and why.

### What looks good

Positive aspects: clean patterns, correct coverage, good tests, and so on.

### Security (CWE)

Required. Paste the security subagent result defined in step 2. Do not rewrite it, summarize it away, or replace it with your own security notes.

### Suggestions / Concerns

Actionable suggestions with code examples. For each:

- Explain the issue clearly
- Always show both a concrete current-code snippet and a concrete suggested-code
  snippet. Keep each snippet minimal, but make it directly copyable and tied to
  the PR-head tree. When the exact fix is not a Go/code replacement, show the
  current and suggested configuration, command, or test snippet instead.
- Rate severity (minor nit, suggestion, concern)

### Regression Risks

Specific ways the PR could break existing functionality. For each risk:

- Identify the existing behavior that could regress
- Explain the mechanism (removed code path, changed default, new parameter, and so on)
- Assess likelihood and blast radius (which pipelines, tasks, or consumers are affected)
- Suggest mitigation if applicable (add a test, keep backward compatibility, add a default)

### Test Coverage Gaps

Actively search for missing test coverage. Do not just note whether tests exist. Identify specific gaps:

- **Map every new or changed code path to a test**: for each new function, method, branch, or error path introduced by the PR, verify there is a test that exercises it. List any code paths that lack coverage.
- **Check boundary and edge cases**: are nil or empty inputs, maximum values, concurrent access, and error returns tested? For each untested edge case, describe the scenario and why it matters.
- **Verify negative tests exist**: does the PR test what should not happen? (for example invalid input is rejected, unauthorized access is denied, duplicate operations are idempotent.) Flag missing negative tests.
- **Trace conditional branches**: for every `if`/`else`, `switch`/`case`, or early return added or modified, confirm each branch has a corresponding test case. Call out untested branches explicitly.
- **Check integration points**: if the PR adds interactions between components (API calls, event emissions, reconciler watches), verify there are integration or E2E tests that cover the full interaction, not just unit tests of each side in isolation.
- **Assess test quality, not just presence**: a test that always passes regardless of implementation is worse than no test. Look for tests that assert on incidental details rather than the actual behavior under test. Flag tests that would still pass if the feature were reverted.
- **Identify regression test gaps**: for each regression risk identified in section 5, check whether there is a test that would catch the regression. If not, recommend a specific test.

Present findings as a concrete list: for each gap, specify the file, function or line, the untested scenario, and suggest what a test should assert.

### Test Strategy

Observations about the testing approach:

- Are the tests testing what the feature claims to do? Could the feature be broken while tests still pass?
- Is the test infrastructure unnecessarily complex or fragile? (for example runtime deserialization of test data that the compiler could validate, duplicated test helpers across packages.)
- Do E2E or integration tests validate the full feature flow, or do they test a side channel that would pass even if the feature were broken?

### Potential Issues

Anything that could cause bugs or operational problems. CWE weaknesses belong in Security (CWE).

### Overall Assessment

Brief verdict on PR quality and readiness.

## Expected output

The structured review above is the review. It is not a scratchpad.

### Editor

Present those sections and stop. After the user explicitly says to post, add inline comments as in the next section. The review comment body is that same structured review.

### Fullsend

When `$FULLSEND_OUTPUT_DIR` is set, write
`$FULLSEND_OUTPUT_DIR/agent-result.json` and run
`fullsend-check-output` on it. Do not post. The post-script posts `body`
as the review comment and posts each finding that has a file and a
new-side diff line as an inline comment.

`body` is the comment a person sees. It is the same structured review an
editor session presents, with the same headings, in this order: Summary,
What looks good, Security (CWE), Suggestions / Concerns, Regression
Risks, Test Coverage Gaps, Test Strategy, Potential Issues, Overall
Assessment. Start `body` with the hidden head line the agent prompt
requires, then that review. Do not replace the review with
`Looks good to me` or a short `## Review`. The hidden line is an HTML
comment, so the visible comment matches the editor review.

Each suggestion, regression risk, test gap, potential issue, and CWE
weakness is also a finding. A finding still belongs in the body section
it came from when its line cannot be attached as an inline comment.

Grade the action from the effect on a person using the change:

- `request-changes` when they get the wrong result: the change contradicts its claim, a caller breaks, an old name is still referenced, an early return skips the new work, or a status condition reports the wrong reason. `severity` is `high` or `medium`, `actionable` is true, and `remediation` is the change to make.
- `comment` when the result is easy to miss, a branch has no test, or a test would still pass if the behavior were removed. `severity` is `low` or `info`. Leave `actionable` false so an advisory note does not block.
- `approve` only when those checks found nothing that requires a change. The body is still the full structured review.

`category` must already be allowed by the review-result schema. Use `logic-error` or `edge-case` for a behavior bug, `missing-test` or `test-inadequate` for a gap, `api-contract` or `breaking-config` for a broken caller, and a security category such as `injection-vuln` or `data-exposure` for a CWE weakness. Set `file` to the file under review. Set `line` to a line on the new side of the diff. When the bug is an unchanged line, use the new line that calls it or depends on it. Omit `dimension`.

A style nit stays a `comment`. Do not drop a behavioral finding because it is outside the hunk.

After the findings and the action are chosen, set `risk_assessment` from this review. Do not run `pr-risk-assessment`, and do not score diff size, git history, or the linked issue. The score is the highest severity among the findings:

| Highest finding | `score` | `level` |
|-----------------|---------|---------|
| none, or only `info` | 1 | `low` |
| `low` | 2 | `moderate` |
| `medium` | 3 | `elevated` |
| `high` | 4 | `high` |
| `critical` | 5 | `critical` |

`rationale` is one sentence naming that finding and the file. When there is no finding, say the review found nothing that changes the result for a person using the change. Omit `tier1_signals`, `tier2_signals`, `tier3_signals`, and `degraded`. A lock-file-only approval uses score 1 and level `low`, with a rationale that the diff is only lock files. A skipped companion or pending-upstream parent was not reviewed, so leave `risk_assessment` off.

## 7. Post inline comments on the PR (only after explicit user approval)

This section applies when a person is driving the review. When `$FULLSEND_OUTPUT_DIR` is set, skip it. The post-script posts the body and the inline comments from the result file.

**NEVER post comments without explicit user approval.** Wait until the user explicitly says to post (for example "post it", "go ahead", "submit the review", "comment on the PR"). Do not interpret silence, a lack of objections, or a general "looks good" about the PR itself as approval to post. If in doubt, ask.

When the user has approved, post the structured review as the review body, and post each suggestion, regression, test gap, and CWE finding the user did not drop as an **inline review comment** on a specific line. This makes the feedback actionable and easy for the PR author to address.

Start a CWE comment with the CWE ID and `Introduced` or `Surfaced`.

Use the GitHub API to create a review with per-line comments:

1. Write a temporary JSON file (for example `.pr-review-body.json`) with the review payload. `body` is the structured review from section 6.

```json
{
  "commit_id": "<HEAD commit SHA>",
  "event": "COMMENT",
  "body": "<the structured review>",
  "comments": [
    {
      "path": "path/to/file.sh",
      "line": 42,
      "side": "RIGHT",
      "body": "**Suggestion**: explanation and code example..."
    }
  ]
}
```

2. Post it: `gh api repos/{owner}/{repo}/pulls/{number}/reviews --input .pr-review-body.json`

3. **Clean up**: delete the temporary JSON file after posting.

Each comment's `line` must be a line number that appears in the diff (an added or modified line on the RIGHT side). Do not sign the review with a person's name.

To reply to an existing comment thread:

```bash
gh api repos/{owner}/{repo}/pulls/{number}/comments/{comment_id}/replies -f body="..."
```

## Review principles

- **Edge cases**: error paths, nil or empty inputs, race conditions
- **Consistency**: follows existing codebase patterns, all similar call sites updated
- **Completeness**: tests, RBAC, error handling
- **Test coverage**: every new code path deserves a test. Actively search for gaps rather than assuming coverage exists
- **Performance (code)**: unnecessary allocations, missing filtering or predicates, N+1 queries
- **Performance (infra/runtime)**: how often does an operation run vs how often does it need to? Consider the impact of periodic operations (reloads, reconciliation loops, polling) on a high-traffic or large-scale cluster, not just single-instance dev environments.
- **Import cycles**: trace the dependency graph for new cross-package imports
- **Security**: CWE introduction and surfacing belong to the security subagent. Still flag RBAC least-privilege, input validation, and cascade deletion in the design review when they matter.
- **Regressions**: trace every deletion and modification back to its callers. Assume nothing is unused until proven otherwise
- **Be specific**: reference exact line numbers and file paths, show concrete code suggestions
- **Be balanced**: acknowledge what is done well, not just problems
- **Design patterns**: evaluate whether the chosen approach fits the problem. Question the mechanism itself when a simpler or more idiomatic alternative exists
- **Cross-cutting concerns**: look for patterns that span code, config, tests, and deployment (test fixtures in production paths, duplicated abstractions across packages, gaps between stated feature intent and what tests actually validate)

## Upstream / downstream hygiene

This repo is upstream. Diffs must not name specific downstream consumers.

When BASE_REF was resolved, search the local diff. When it was not, search the added lines in the step 1 patches instead.

```bash
git diff "$BASE_REF"...HEAD -- . ':!AGENTS.md' ':!skills/konflux-pr-review/**' \
  | rg -n '^\+.*infra-deployments'
```

If that prints matches, request changes. Replace the name with generic phrasing ("in some environments", "by external policies", "legacy / external consumers"). Do not accept "based on" or "copied from" comments that link a named downstream repo.

Also flag other named consumer repos or internal deployment URLs introduced without a clear upstream need.

## Test framework consistency

When a PR touches test files, verify framework and assertion consistency with the target file and its neighbors. The repo intentionally uses mixed styles (Ginkgo/Gomega, `testing.T`+Gomega, testify, plain `testing.T`) across different packages. See AGENTS.md for the locality rule. Do not request framework conversion unless the PR itself introduces an inconsistent mix within a package that has no precedent for that style.

Apply [ginkgo-testing](../ginkgo-testing/SKILL.md) patterns only to tests that use Ginkgo/Gomega.

## Also apply when relevant

| Diff touches | Skill / rule |
|--------------|--------------|
| `go.mod` / Go pins | [go-toolchain-upgrade](../go-toolchain-upgrade/SKILL.md) |
| MintMaker/Renovate companion flow | [companion-pr-review](../companion-pr-review/SKILL.md) |
| Ginkgo tests | [ginkgo-testing](../ginkgo-testing/SKILL.md) (applies only when Ginkgo/Gomega is the established style) |
| `operator/upstream-kustomizations/` | Rebuild manifests; [update-upstream-deps](../update-upstream-deps/SKILL.md) |
