#!/usr/bin/env bash
# Tells whether the bug-reviewer's approval of an epic or a batch stands after a push:
# prints the step output `stands`, true when only documentation changed since the approved commit.
#
#   PR=<n> HEAD=<head commit> GITHUB_REPOSITORY=<owner/name> scripts/approval-stands.sh
set -euo pipefail
: "${PR:?}" "${HEAD:?}" "${GITHUB_REPOSITORY:?}"

approved=$(gh api --paginate "repos/$GITHUB_REPOSITORY/pulls/$PR/reviews" \
  --jq '.[] | select(.state == "APPROVED" and .user.type == "Bot" and (.body | startswith("### Bug reviewer"))) | .commit_id' |
  tail -n 1) || approved=

stands=false
if [ -n "$approved" ] && git fetch --quiet --depth=1 origin "$approved" "$HEAD" \
  && "$(dirname "$0")/docs-only.sh" "$approved" "$HEAD"; then
  echo "Only documentation changed since $approved, which was approved." >&2
  stands=true
fi
echo "stands=$stands"
