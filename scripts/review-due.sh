#!/usr/bin/env bash
# Tells whether a ticket's pull request gets the bug-reviewer: prints the step output `review`.
#
#   PR=<n> BASE=<base branch> GITHUB_REPOSITORY=<owner/name> scripts/review-due.sh
#
# Into a batch it does not, unless it changes more than 1,000 lines or has the label `review`: the
# batch is reviewed as a whole. An answer that cannot be read has the review due.
set -euo pipefail
: "${PR:?}" "${BASE:?}" "${GITHUB_REPOSITORY:?}"

review=true
if [[ $BASE == batch/* ]]; then
  review=$(gh api "repos/$GITHUB_REPOSITORY/pulls/$PR" \
    --jq 'any(.labels[]; .name == "review") or .additions + .deletions > 1000') || review=true
fi
echo "review=$review"
