#!/usr/bin/env bash
# Chooses what gate.yml runs on a pull request: prints the plan job's outputs, `spec` and `reviewers`.
#
#   PR=<n> BRANCH=<head branch> GITHUB_REPOSITORY=<owner/name> scripts/gate-plan.sh
#
# SPEC and REVIEWERS are the inputs of a run started by hand. RECHECK=true is a round started by the
# label: what the reviewers already reported on is not run again, except by the bug-reviewer.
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
  grep -q "^### $1" <<<"$reported"
}

case $BRANCH in
  epic/*)
    spec=${SPEC:-true}
    usual='["bug-reviewer", "test-reviewer", "perf-reviewer", "cleanup-reviewer"]'
    if has_report 'Bug reviewer'; then
      spec=false
      usual='["bug-reviewer"]'
    fi
    ;;
  batch/*)
    spec=false
    usual='["test-reviewer", "cleanup-reviewer"]'
    if has_report 'Test reviewer' && has_report 'Cleanup reviewer'; then
      usual='[]'
    fi
    ;;
  *)
    echo "::error::The gate is for epic/ and batch/ branches, not $BRANCH" >&2
    exit 1
    ;;
esac
if [ "${DOCS_ONLY:-}" = true ]; then
  spec=false
  usual='[]'
fi
reviewers=$(jq -c . <<<"${REVIEWERS:-$usual}")
echo "spec=$spec"
echo "reviewers=$reviewers"
