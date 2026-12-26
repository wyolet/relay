#!/usr/bin/env bash
# Sends the notification of a fix-dev.yml run: what the run opened and, when Claude could not run, why.
#
# Called after a failed Claude, with REASON_FILE, it sends the text of that file and prints none of it. The
# step output `notified` then says that the notification is out. Called at the end of the run, without
# REASON_FILE, it writes the outcome to the log and the summary, and sends it unless NOTIFIED is true.
set -euo pipefail
: "${GITHUB_REPOSITORY:?}" "${GITHUB_OUTPUT:?}" "${GITHUB_STEP_SUMMARY:?}" "${SHA:?}" "${RUN_URL:?}"
short=${SHORT:-${SHA::12}}

send() {
  curl -fsS --connect-timeout 20 --max-time 60 "https://api.telegram.org/bot${TELEGRAM_TOKEN}/sendMessage" \
    --data-urlencode "chat_id=${TELEGRAM_CHAT}" \
    --data-urlencode "text=relay dev $short red: $1"$'\n'"$RUN_URL" >/dev/null
}

configured=false
[ -z "${TELEGRAM_TOKEN:-}" ] || [ -z "${TELEGRAM_CHAT:-}" ] || configured=true

if [ -n "${GUARD_OUTCOME:-}" ]; then
  outcome=$GUARD_OUTCOME
elif pr=$(gh pr list --repo "$GITHUB_REPOSITORY" --state open --head "fix/dev-$short" --json url --jq '.[0].url // empty') && [ -n "$pr" ]; then
  outcome="fix PR opened: $pr"
elif issue=$(gh issue list --repo "$GITHUB_REPOSITORY" --state open --label needs-decision --search "$short in:title" --json url --jq '.[0].url // empty') && [ -n "$issue" ]; then
  outcome="needs-decision issue opened: $issue"
else
  outcome="no PR or issue"
fi

if [ -n "${REASON_FILE:-}" ]; then
  [ "$configured" = true ] || exit 0
  if send "$outcome; the fixer could not run: $(<"$REASON_FILE")"; then
    echo "notified=true" >>"$GITHUB_OUTPUT"
  else
    echo "::warning::the notification with the reason could not be sent"
  fi
  exit 0
fi

if [ -n "${FAILED:-}" ]; then
  if [ "$configured" = true ] && [ "${NOTIFIED:-}" != true ]; then
    outcome+="; the fixer could not run; the notification with the reason could not be sent"
  else
    outcome+="; $FAILED"
  fi
elif [ -z "${GUARD_OUTCOME:-}" ] && [ "${FIX_RESULT:-}" != success ]; then
  outcome+="; the fixer itself failed: see the run"
fi
echo "$outcome" | tee -a "$GITHUB_STEP_SUMMARY"
if [ "$configured" = true ] && [ "${NOTIFIED:-}" != true ]; then
  send "$outcome"
fi
