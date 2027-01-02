#!/usr/bin/env bash
# Chooses what gate.yml runs on a pull request: prints the plan job's outputs, `spec` and `reviewers`.
#
#   PR=<n> BRANCH=<head branch> GITHUB_REPOSITORY=<owner/name> scripts/gate-plan.sh
#
# SPEC and REVIEWERS are the inputs of a run started by hand. RECHECK=true is a round started by the
# label: a reviewer that already reported does not run again, except the bug-reviewer.
# DOCS_ONLY=true is a pull request that changes only documentation: it gets no AI check.
set -euo pipefail
: "${PR:?}" "${BRANCH:?}" "${GITHUB_REPOSITORY:?}"

head=$(gh api "repos/$GITHUB_REPOSITORY/pulls/$PR" --jq '"\(.head.repo.full_name):\(.head.ref)"')
if [ "$head" != "$GITHUB_REPOSITORY:$BRANCH" ]; then
  echo "::error::Pull request $PR comes from $head, and this run is on $GITHUB_REPOSITORY:$BRANCH" >&2
  exit 1
fi

reported=
if [ "${RECHECK:-}" = true ]; then
  reported=$(gh api --paginate "repos/$GITHUB_REPOSITORY/pulls/$PR/reviews" \
    --jq '.[] | select(.user.type == "Bot") | .body | split("\n")[0]')
fi

has_report() {
  local heading=${1//-/ }
  grep -q "^### ${heading^}" <<<"$reported"
}

case $BRANCH in
  epic/*)
    case ${SPEC:-auto} in
      auto | true) spec=true ;;
      false) spec=false ;;
      *)
        echo "::error::spec is auto, true or false, not $SPEC" >&2
        exit 1
        ;;
    esac
    reviewers=(bug-reviewer test-reviewer perf-reviewer cleanup-reviewer)
    ;;
  batch/*)
    spec=false
    reviewers=(bug-reviewer test-reviewer cleanup-reviewer)
    ;;
  *)
    echo "::error::The gate is for epic/ and batch/ branches, not $BRANCH" >&2
    exit 1
    ;;
esac
if has_report bug-reviewer; then
  spec=false
fi
due=()
for reviewer in "${reviewers[@]}"; do
  if [ "$reviewer" = bug-reviewer ] || ! has_report "$reviewer"; then
    due+=("$reviewer")
  fi
done
usual=$(jq -nc '$ARGS.positional' --args "${due[@]}")
if [ "${DOCS_ONLY:-}" = true ]; then
  spec=false
  usual='[]'
fi
chosen=$(jq -c . <<<"${REVIEWERS:-$usual}")
echo "spec=$spec"
echo "reviewers=$chosen"
