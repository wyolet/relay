#!/usr/bin/env bash
# Tells an AI job whether its pull request has the label `skip-ai-review`: writes the step output `skip`,
# and a line to the run's summary when it is true. Fails when the label cannot be read.
#
#   PR=<n> GITHUB_REPOSITORY=<owner/name> scripts/skip-ai-review.sh
set -euo pipefail
: "${PR:?}" "${GITHUB_REPOSITORY:?}" "${GITHUB_OUTPUT:?}" "${GITHUB_STEP_SUMMARY:?}"

skip=$(gh api "repos/$GITHUB_REPOSITORY/pulls/$PR" --jq 'any(.labels[]; .name == "skip-ai-review")') || skip=
case $skip in
  true) echo "The AI jobs were skipped: the pull request has the label \`skip-ai-review\`." >>"$GITHUB_STEP_SUMMARY" ;;
  false) ;;
  *)
    echo "::error::The labels of pull request $PR could not be read" >&2
    exit 1
    ;;
esac
echo "skip=$skip" >>"$GITHUB_OUTPUT"
