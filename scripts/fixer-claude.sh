#!/usr/bin/env bash
# Runs the Claude of fix-dev.yml on a prompt and leaves its transcript, as JSON lines without credentials,
# in OUT. When Claude ends with an error or without a result, writes the reason to REASON_FILE only, and one
# line without it to the log, the run's summary and the step output `failed`, and fails. HAS_NOTIFICATION=true
# says that a notification with the reason follows.
#
# RELAY_API_KEY signs in to the relay at ANTHROPIC_BASE_URL. With CLAUDE_CODE_OAUTH_TOKEN Claude Code signs
# in with that token, which the relay passes on, and the key only names the caller.
#
#   MODEL=<model> OUT=<file> REASON_FILE=<file> scripts/fixer-claude.sh PROMPT.md
set -euo pipefail
: "${ANTHROPIC_BASE_URL:?}" "${RELAY_API_KEY:?}" "${MODEL:?}" "${OUT:?}" "${REASON_FILE:?}" "${RUNNER_TEMP:?}" "${GITHUB_OUTPUT:?}" "${GITHUB_STEP_SUMMARY:?}"
prompt=$(<"$1")
limit=30m
stdout=$RUNNER_TEMP/claude.stdout stderr=$RUNNER_TEMP/claude.stderr

key=$RELAY_API_KEY token=${CLAUDE_CODE_OAUTH_TOKEN:-}
unset RELAY_API_KEY CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN ANTHROPIC_CUSTOM_HEADERS
# Bare mode never reads the token. Safe mode does, and also leaves out hooks, plugins, skills, MCP servers
# and AGENTS.md of the checked-out branch.
if [ -n "$token" ]; then
  export CLAUDE_CODE_OAUTH_TOKEN=$token
  export ANTHROPIC_CUSTOM_HEADERS="X-WR-API-Key: $key"$'\n'"X-WR-Proxy-Mode: Proxy"
  mode=--safe-mode
else
  export ANTHROPIC_API_KEY=$key
  mode=--bare
fi

redact() {
  local secret rules='s/sk-ant-[A-Za-z0-9_-]*/***/g'
  for secret in "$key" "$token" "${GH_TOKEN:-}"; do
    [ -z "$secret" ] || rules+=$'\n'"s/$(sed 's/[][\.*^$/]/\\&/g' <<<"$secret")/***/g"
  done
  sed -f <(printf '%s\n' "$rules") "$1"
}

one_line() { LC_ALL=C tr -s '[:space:]' ' ' | LC_ALL=C tr -d '[:cntrl:]' | sed 's/^ //; s/ $//'; }

status=0
timeout --signal=TERM --kill-after=1m "$limit" claude -p "$prompt" \
  "$mode" --setting-sources user \
  --settings "{\"availableModels\":[\"$MODEL\"],\"enforceAvailableModels\":true,\"attribution\":{\"commit\":\"\",\"pr\":\"\"}}" \
  --model "$MODEL" \
  --tools "Bash,Read,Edit" \
  --allowedTools Bash Read Edit \
  --disallowedTools Agent TaskStop WebFetch WebSearch "mcp__*" \
    "Edit(.github/**)" "Edit(.claude/**)" "Edit(.agents/**)" "Edit(AGENTS.md)" \
    "Bash(gh pr merge *)" "Bash(gh workflow *)" "Bash(git push *--force*)" "Bash(git push * -f*)" \
  --strict-mcp-config --permission-mode dontAsk --permission-prompts none \
  --max-turns 80 --max-budget-usd 5 \
  --output-format stream-json --verbose --no-session-persistence \
  </dev/null >"$stdout" 2>"$stderr" || status=$?

redact "$stdout" | jq -Rc 'fromjson? | objects' >"$OUT"
result=$(jq -c 'select(.type == "result")' "$OUT" | tail -n 1)
good=false
[ -z "$result" ] || good=$(jq '.subtype == "success" and .is_error == false' <<<"$result")
[ "$status" != 0 ] || [ "$good" != true ] || exit 0

text=
if [ -n "$result" ] && [ "$good" != true ]; then
  text=$(jq -r '([.errors[]?, .result] | map(strings) | join("; "))
    + (if .api_error_status then " (API status \(.api_error_status))" else "" end)' <<<"$result" | one_line)
fi
[ -n "$text" ] || text=$(redact "$stderr" | tail -n 20 | one_line)
[ -n "$text" ] || text=$(redact "$stdout" | jq -Rr 'select((fromjson? | objects) // false | not)' | tail -n 20 | one_line)
[ -n "$text" ] || text="no result and no error text"

case $status in
  124 | 137) reason="claude was stopped after $limit: ${text:0:600}" ;;
  *) reason="claude exited $status: ${text:0:600}" ;;
esac

printf '%s\n' "$reason" >"$REASON_FILE"

line="the fixer could not run; no notification is configured"
[ "${HAS_NOTIFICATION:-}" != true ] || line="the fixer could not run; the reason is in the notification"
echo "::error::$line"
echo "$line" >>"$GITHUB_STEP_SUMMARY"
echo "failed=$line" >>"$GITHUB_OUTPUT"
exit 1
