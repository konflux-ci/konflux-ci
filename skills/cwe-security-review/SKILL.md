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

Skip it only when [konflux-pr-review](../konflux-pr-review/SKILL.md) says to skip the
review: lock-file-only PRs, and companion-eligible MintMaker/Renovate
parents. A skip is still written into the GitHub review. The body must
say that this skill did not run and why. See "What to emit".

Do this pass in the review, before the verdict.
[konflux-pr-review](../konflux-pr-review/SKILL.md) launches one
security-review sub-agent for it. That sub-agent's reply is this pass.
Do not run a second pass, and do not hand-write a persona prompt. The
security persona's findings do not replace this pass.

## What to judge

The security-review sub-agent applies these rules. File a finding only
for a weakness that sub-agent reported. Do not add CWE IDs it did not.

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

Put each weakness in `findings`, so the post-script also attaches it
as an inline comment. When this pass finds nothing, add no finding for
it.

On a review that runs, the posted `body` is the structured review from
konflux-pr-review. Its Security (CWE) section is this pass, pasted
unchanged: the sub-agent's table, the sentence `No CWE-699 weaknesses introduced or surfaced.`, or `CWE security subagent failed: <short error>`. Do not add a second sentence in front of that review, and do not
replace the section with a summary.

On a skipped review, the body uses one sentence and nothing more for
this pass: `Did not use the cwe-security-review skill. Skipped: <reason>.` For the two allowed skips, `<reason>` is `lock-file-only PR` or `companion-eligible MintMaker/Renovate parent`. Any other decision not to run this pass still uses that sentence, with a short reason. Do not add a finding for a skip.

The Security section does not replace a weakness finding. A weakness
is still one finding, as below, and it is also visible in that section.

Each weakness is one finding:

- `severity` is `high`, `medium`, or `low`.
- `category` is an existing review-result category. Prefer a security
  category that matches the weakness. Do not invent a category; an
  unknown category is rejected and the review does not post.
- `file` and `line` are required. They are the line the inline
  comment attaches to: the line that introduces or surfaces the
  weakness. Fullsend posts that comment on the diff only when `line`
  is a line number on the new side of a hunk (an added line, or a
  context line in the hunk). A line that exists only on the old side
  does not become a line comment.
  - Introduced: `line` is the added line that contains the weakness.
  - Surfaced by new code: `line` is the added line that makes the
    existing weakness reachable.
  - Surfaced by a deleted control: `line` is the nearest new-side
    line in that same hunk. The description names the deleted
    control. Do not set `line` to the old-file line number.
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

If the diff is empty, unreadable, or not associated with the pull-request head,
reply with only `CWE security review missing context: <reason>`. Do not report
“No CWE-699 weaknesses introduced or surfaced” in that case, and do not add
CWE rows. That failure has no acknowledgment sentence.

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
- A posted review whose Security (CWE) section is missing, rewritten,
  or replaced by a one-line summary, or a skipped review whose body
  does not say that this pass was skipped and why
- Treating the security persona's output as this pass
- A description that does not start with the CWE ID and `Introduced` or
  `Surfaced`
- A weakness that is not also a finding, or whose `line` is not the
  new-side line that introduced or surfaced it
- A weakness in code this diff does not change
- A CWE ID that is not a CWE-699 weakness or a descendant of one
