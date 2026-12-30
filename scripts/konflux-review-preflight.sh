#!/usr/bin/env bash
#
# Verify the checkout and diff before a Konflux PR review starts.
#
# Usage:
#   PR_NUMBER=<number> REPO_FULL_NAME=<owner/repo> \
#     bash scripts/konflux-review-preflight.sh
#
# Or:
#   bash scripts/konflux-review-preflight.sh <number> <owner/repo>
#
# Exits 0 when HEAD matches the PR head and the diff is non-empty.

set -euo pipefail

pr_number="${1:-${PR_NUMBER:-}}"
repo="${2:-${REPO_FULL_NAME:-}}"

if test -z "$pr_number" || test -z "$repo"; then
  echo "PR_NUMBER and REPO_FULL_NAME are required" >&2
  exit 1
fi

metadata="$(
  gh pr view "$pr_number" --repo "$repo" \
    --json headRefOid,baseRefOid,baseRefName \
    --jq '[.headRefOid, .baseRefOid, .baseRefName] | @tsv'
)" || {
  echo "Unable to fetch PR metadata" >&2
  exit 1
}

IFS=$'\t' read -r head_oid base_oid base_name <<< "$metadata"

if test -z "$head_oid" || test -z "$base_oid" || test -z "$base_name"; then
  echo "PR metadata is incomplete" >&2
  exit 1
fi

local_head="$(git rev-parse HEAD)"
if test "$local_head" != "$head_oid"; then
  echo "HEAD ${local_head} does not match PR head ${head_oid}" >&2
  exit 1
fi

if git cat-file -e "${base_oid}^{commit}" >/dev/null 2>&1; then
  base_ref="$base_oid"
elif git rev-parse --verify "origin/${base_name}" >/dev/null 2>&1; then
  base_ref="origin/${base_name}"
elif git rev-parse --verify "upstream/${base_name}" >/dev/null 2>&1; then
  base_ref="upstream/${base_name}"
else
  echo "Unable to resolve PR base ${base_oid} (${base_name})" >&2
  exit 1
fi

diff_status=0
git diff --quiet "${base_ref}...HEAD" >/dev/null 2>&1 || diff_status=$?

if test "$diff_status" -eq 0; then
  echo "Diff between ${base_ref} and HEAD is empty" >&2
  exit 1
elif test "$diff_status" -gt 1; then
  echo "Unable to compare ${base_ref} with HEAD" >&2
  exit 1
fi

echo "Preflight passed."
