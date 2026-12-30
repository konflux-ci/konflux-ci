#!/usr/bin/env bash
#
# Materialize and validate a full PR-head Git clone for a Konflux PR review.
#
# Usage:
#   PR_NUMBER=<number> REPO_FULL_NAME=<owner/repo> \
#     FULLSEND_OUTPUT_DIR=<directory> bash scripts/konflux-review-preflight.sh
#
# Or:
#   bash scripts/konflux-review-preflight.sh <number> <owner/repo> <directory>
#
# Exits 0 when GitHub reports a non-empty diff and a clone at the PR head is
# available at <directory>/pr-head.

set -euo pipefail

pr_number="${1:-${PR_NUMBER:-}}"
repo="${2:-${REPO_FULL_NAME:-}}"
output_dir="${3:-${FULLSEND_OUTPUT_DIR:-}}"

if test -z "$pr_number" || test -z "$repo" || test -z "$output_dir"; then
  echo "PR_NUMBER, REPO_FULL_NAME, and FULLSEND_OUTPUT_DIR are required" >&2
  exit 1
fi

metadata="$(
  gh pr view "$pr_number" --repo "$repo" \
    --json headRefOid,baseRefOid,baseRefName,changedFiles \
    --jq '[.headRefOid, .baseRefOid, .baseRefName, (.changedFiles | tostring)] | @tsv'
)" || {
  echo "Unable to fetch PR metadata" >&2
  exit 1
}

IFS=$'\t' read -r head_oid base_oid base_name changed_files <<< "$metadata"

if test -z "$head_oid" || test -z "$base_oid" || test -z "$base_name" ||
   test -z "$changed_files"; then
  echo "PR metadata is incomplete" >&2
  exit 1
fi

if test "$changed_files" -le 0; then
  echo "Diff for PR head ${head_oid} is empty" >&2
  exit 1
fi

mkdir -p "$output_dir"
root="$output_dir/pr-head"
if test -e "$root"; then
  echo "PR-head tree already exists at ${root}" >&2
  exit 1
fi

tmp_root="$(mktemp -d "${output_dir}/pr-head.XXXXXX")"
trap 'rm -rf "$tmp_root"' EXIT

if ! git clone --quiet --no-checkout "https://github.com/${repo}.git" "$tmp_root"; then
  echo "Unable to clone ${repo}" >&2
  exit 1
fi

if ! git -C "$tmp_root" fetch --quiet --no-tags origin \
  "+refs/pull/${pr_number}/head:refs/remotes/origin/pull/${pr_number}/head"; then
  echo "Unable to fetch the head of pull request ${pr_number}" >&2
  exit 1
fi

fetched_head="$(
  git -C "$tmp_root" rev-parse "refs/remotes/origin/pull/${pr_number}/head"
)"
if test "$fetched_head" != "$head_oid"; then
  echo "Fetched head ${fetched_head} does not match PR head ${head_oid}" >&2
  exit 1
fi

if ! git -C "$tmp_root" checkout --quiet --detach "$head_oid"; then
  echo "Unable to check out PR head ${head_oid}" >&2
  exit 1
fi

if ! git -C "$tmp_root" fetch --quiet --no-tags origin "$base_oid"; then
  if ! git -C "$tmp_root" fetch --quiet --no-tags origin \
    "+refs/heads/${base_name}:refs/remotes/origin/${base_name}"; then
    echo "Unable to fetch PR base ${base_oid} (${base_name})" >&2
    exit 1
  fi
fi

if ! git -C "$tmp_root" cat-file -e "${base_oid}^{commit}" >/dev/null 2>&1; then
  echo "PR base ${base_oid} is unavailable in the cloned repository" >&2
  exit 1
fi

local_head="$(git -C "$tmp_root" rev-parse HEAD)"
if test "$local_head" != "$head_oid"; then
  echo "Checked-out head ${local_head} does not match PR head ${head_oid}" >&2
  exit 1
fi

diff_status=0
git -C "$tmp_root" diff --quiet "${base_oid}...HEAD" >/dev/null 2>&1 || diff_status=$?

if test "$diff_status" -eq 0; then
  echo "Diff between ${base_oid} and PR head ${head_oid} is empty" >&2
  exit 1
elif test "$diff_status" -gt 1; then
  echo "Unable to compare ${base_oid} with PR head ${head_oid}" >&2
  exit 1
fi

printf '%s\n' "$head_oid" > "$output_dir/pr-head.sha"
printf '%s\n' "$base_oid" > "$output_dir/pr-base.sha"
printf '%s\n' "$root" > "$output_dir/pr-head-path"
mv "$tmp_root" "$root"
trap - EXIT

echo "Preflight passed."
