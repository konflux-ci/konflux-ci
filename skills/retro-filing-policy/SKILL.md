---
name: retro-filing-policy
description: >-
  Filing rules for the fullsend retro agent. Use when writing retro
  output after a PR closes or on /fs-retro.
---

# Retro Filing Policy

Keep the retrospective on the originating PR.

## Review-agent learning exception

For a retro on a pull request, check whether review feedback authored by
`yftacherzog`, `gbenhaim`, or `avi-biton` can be compared with a Fullsend review
of the same revision. When it can, invoke
[improve-review-agent](../improve-review-agent/SKILL.md) in Fullsend retro mode.

Create one proposal for `konflux-ci/konflux-ci` when that analysis identifies
at least one independently verified finding that Fullsend missed and a generic
lesson suitable for `konflux-pr-review`. Group findings with the same reasoning
failure into the same proposal. This exception applies to automatic PR-close
retros and `/fs-retro`; it does not require the human comment to ask for an
issue.

The proposal title must describe the reusable review capability, not the
originating bug. Its proposed change and acceptance criteria must include the
issue-ready recommendation from `improve-review-agent`, including exact source
links, lesson abstraction, intended skill location, and required blind tests.
Follow `retro-analysis` duplicate-search and `related_issues` requirements so
the post-script can create the GitHub issue.

Do not create the proposal when the trusted finding was already caught, cannot
be verified at the reviewed revision, is only a preferred remediation, is not
generalizable, duplicates existing guidance without an enforcement gap, or
cannot be matched to the Fullsend review's revision. Explain the skip in the
retro summary.

## Default filing rule

Except for the review-agent learning proposal above, required
`agent-result.json` for an automatic PR-closed retro, and for `/fs-retro`
unless the human comment explicitly says to file issues:

- `proposals` must be `[]`
- Do not add proposal objects for this repository or any `target_repo`
- Put findings only in `summary`

When a `/fs-retro` comment explicitly says to file issues, add proposal
objects only for what that comment asks to file, plus any qualifying
review-agent learning proposal described above.

An empty `proposals` array is a valid retro result.
