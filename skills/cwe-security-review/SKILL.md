---
name: cwe-security-review
description: >-
  CWE-699 security pass for the fullsend review agent. Use when that
  agent reviews a pull request in konflux-ci/konflux-ci, including
  documentation, small diffs, and changes that look safe.
---

# CWE Security Review

Apply this when you are producing the fullsend review result
(`$FULLSEND_OUTPUT_DIR` is set, or you are writing `agent-result.json`
for a pull request review). Otherwise do not apply it.

Required on every review this skill applies to. Do not skip it because
the change looks safe, is documentation, is small, or because the review
request did not say "security".

Skip it only when [pr-review](../pr-review/SKILL.md) says to skip the
review: lock-file-only PRs, and companion-eligible MintMaker/Renovate
parents.

Do this pass in the review, before the verdict. This agent has no
separate CWE reviewer. Do not launch a sub-agent for it, and do not
hand-write a persona prompt. The security persona's findings do not
replace this pass.

## What to judge

Review only the changes in this diff. Judge them against CWE-699
Software Development and its descendant weaknesses
(https://cwe.mitre.org/data/definitions/699.html).

Report a weakness only when this change introduces it or surfaces it.

- **Introduced:** the weakness is new in this diff.
- **Surfaced:** the weakness already existed, and this diff makes it
  reachable, removes or weakens a control, moves a trust boundary, or
  feeds untrusted data into an existing sink.

Omit weaknesses in code this change does not affect. Omit anything you
cannot map to a specific CWE-699 weakness. Omit test-quality notes,
style notes, and general quality notes.

Report a CWE weakness in executable test code and test helpers. CI runs
conformance tests with a GitHub token and Kubernetes administrator
access.

Do not invent a weakness. Do not report a CWE ID you cannot justify from
the diff.

## What to emit

The review body cannot carry a freeform security section. Put each
weakness in `findings`. Do not add a Security (CWE) heading, a table, or
a "no weaknesses" sentence to the body. When this pass finds nothing,
add no finding for it.

Each weakness is one finding:

- `severity` is `high`, `medium`, or `low`.
- `category` is an existing review-result category. Prefer a security
  category that matches the weakness. Do not invent a category; an
  unknown category is rejected and the review does not post.
- `file` and `line` are required. They name a line in the diff hunk
  that introduces or surfaces the weakness. When the sink already
  existed, use the changed line that makes it reachable. When the
  change deletes a control, use the deleted line when a review comment
  can attach there, and otherwise the nearest line in that hunk.
- `description` starts with the CWE ID and name, then `Introduced` or
  `Surfaced`, then how this change causes it.
- `remediation` says what to change so the weakness is not introduced
  or surfaced.
- `actionable` is `true` for `high` and `medium`, with a non-empty
  `remediation`. It is `false` for `low`.
- Omit `dimension`. This finding is not a persona result.

If a security-persona finding is the same weakness at the same place,
keep one finding and make its description start with the CWE ID and
`Introduced` or `Surfaced`. Do not file a second copy.

Example description:

```text
CWE-78 Improper Neutralization of Special Elements used in an OS Command ('OS Command Injection'). Introduced. The new shell step interpolates the PR title into a command.
```

If the diff cannot be read, do not invent weaknesses. Fail the review
for missing context instead of adding CWE rows.

If the diff is readable and this pass still cannot be finished, add one
finding and no weakness rows:

- `severity`: `high`
- `category`: `sub-agent-failure`
- `file`: `N/A`
- `actionable`: `false`
- omit `dimension`
- `description`: `CWE security review failed: <short error>`

A high finding keeps the unfinished pass visible. Do not approve while
that finding is present.

## Red flags

Finish the CWE review before you choose approve, request-changes, or comment. Any of the following means it is not finished:

- Skipping because the diff looks harmless
- Treating the security persona's output as this pass
- A description that does not start with the CWE ID and `Introduced` or
  `Surfaced`
- A weakness in code this diff does not change
- A CWE ID that is not a CWE-699 weakness or a descendant of one
