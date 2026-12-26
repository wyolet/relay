#!/usr/bin/env bash
# Tells a pull request's run whether its checks and its reviewer are due: prints the step output `due`.
#
#   GITHUB_REPOSITORY=<owner/name> scripts/checks-due.sh
#
# They are not when the pull request changes only documentation, or when a push changed only
# documentation since the commit whose run of this workflow passed. A run started again by hand
# has them due, and so does every answer that cannot be read. HEAD is the pull request's merge commit.
set -euo pipefail
: "${GITHUB_REPOSITORY:?}" "${GITHUB_EVENT_PATH:?}" "${GITHUB_WORKFLOW_REF:?}" "${GITHUB_RUN_ID:?}" "${GITHUB_RUN_ATTEMPT:?}"
docs_only=$(dirname "$0")/docs-only.sh

event() {
  jq -r "$1" "$GITHUB_EVENT_PATH"
}

# Prints the commit of this workflow's newest finished run on the pull request when that run passed.
# A pass from before the pull request got its base was for another difference, and does not count.
passed_commit() {
  local workflow rebased SINCE HEAD_REPO
  workflow=$(basename "${GITHUB_WORKFLOW_REF%%@*}")
  rebased=$(gh api --paginate "repos/$GITHUB_REPOSITORY/issues/$(event .number)/events" \
    --jq '.[] | select(.event == "base_ref_changed" or .event == "automatic_base_change_succeeded") | .created_at') || return
  SINCE=$({ event .pull_request.created_at; echo "$rebased"; } | sort | tail -n 1)
  HEAD_REPO=$(event .pull_request.head.repo.full_name)
  export SINCE HEAD_REPO
  gh api --method GET "repos/$GITHUB_REPOSITORY/actions/workflows/$workflow/runs" \
    -f branch="$(event .pull_request.head.ref)" -f event=pull_request -f per_page=100 \
    --jq '[.workflow_runs[]
      | select((.id | tostring) != env.GITHUB_RUN_ID and .head_repository.full_name == env.HEAD_REPO and .created_at > env.SINCE)
      | select(.conclusion != null and .conclusion != "cancelled" and .conclusion != "skipped")]
      | first // empty | select(.conclusion == "success") | .head_sha'
}

docs_only_since_pass() {
  local head passed
  [ "$(event .action)" = synchronize ] && [ "$GITHUB_RUN_ATTEMPT" = 1 ] || return
  passed=$(passed_commit) && [ -n "$passed" ] || return
  head=$(event .pull_request.head.sha)
  git fetch --quiet --depth=1 origin "$passed" "$head" && "$docs_only" "$passed" "$head" || return
  echo "Only documentation changed since $passed, which passed." >&2
}

due=true
if "$docs_only" HEAD^1 HEAD; then
  echo "The pull request changes only documentation." >&2
  due=false
elif docs_only_since_pass; then
  due=false
fi
echo "due=$due"
