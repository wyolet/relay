#!/usr/bin/env bash
# Enforce the load-bearing canonical-protocol codebase rules via grep.
# Source of truth: CLAUDE.md "Codebase rules".
# CLAUDE.md: "The grep tests for rules 1, 2, 4, 10 must hold on every commit."
#
# These are import-graph checks — the unambiguous, automatable core of the
# rules. (Rule 4's broader "no vendor *names* in app/" also covers error
# strings / catalog data, which is a human-review grep, not pass/fail; here
# we enforce the clean part: nothing outside the composition root imports a
# concrete vendor adapter.)
set -uo pipefail
cd "$(dirname "$0")/.."

fail=0
note() { printf '  \033[31m✗\033[0m %s\n' "$1"; fail=1; }
ok()   { printf '  \033[32m✓\033[0m %s\n' "$1"; }

vendors="openai anthropic gemini"

echo "Rule 1 & 10 — SDK purity (sdk/ imports nothing from app/ or internal/):"
hits=$(grep -rnE 'wyolet/relay/(app|internal)' sdk/ --include='*.go' || true)
if [ -n "$hits" ]; then note "sdk/ imports server-only code:"; echo "$hits"; else ok "clean"; fi

echo "Rule 2 — vendor adapters never import each other:"
r2=0
for v in $vendors; do
  others=$(echo "$vendors" | tr ' ' '\n' | grep -v "^$v$" | paste -sd'|' -)
  hits=$(grep -rnE "wyolet/relay/sdk/adapters/($others)" "sdk/adapters/$v/" --include='*.go' | grep -v '_test.go' || true)
  if [ -n "$hits" ]; then note "$v imports another vendor:"; echo "$hits"; r2=1; fi
done
[ $r2 -eq 0 ] && ok "clean"

echo "Rule 4 & 5 — only the composition root (cmd/relay, internal/adapterspecs) imports a vendor adapter, tests included:"
# Tests take real translators from the specs internal/adapterspecs builds.
hits=$(grep -rnE '"github\.com/wyolet/relay/sdk/adapters/[^"]+"' app/ pkg/ internal/ cmd/ integration/ --include='*.go' | grep -vE '^(cmd/relay|internal/adapterspecs)/' || true)
if [ -n "$hits" ]; then note "a vendor adapter imported outside the composition root (get it from internal/adapterspecs):"; echo "$hits"; else ok "clean"; fi

echo "jobq purity — the jobq module imports nothing from app/, internal/, or sdk/:"
hits=$(grep -rnE 'wyolet/relay/(app|internal|sdk)/' jobq/ --include='*.go' || true)
if [ -n "$hits" ]; then note "jobq imports relay server code (must stay standalone):"; echo "$hits"; else ok "clean"; fi

echo "auth purity — the auth module imports nothing from relay's root module, app/, internal/, pkg/, sdk/, or jobq/:"
hits=$(grep -rnE '"github\.com/wyolet/relay[/"]' auth/ --include='*.go' | grep -vE '"github\.com/wyolet/relay/auth[/"]' || true)
if [ -n "$hits" ]; then note "auth imports relay code (must stay standalone):"; echo "$hits"; else ok "clean"; fi

echo "secret purity — the secret module imports nothing from relay's root module, app/, internal/, pkg/, sdk/, jobq/, or auth/:"
hits=$(grep -rnE '"github\.com/wyolet/relay[/"]' secret/ --include='*.go' | grep -vE '"github\.com/wyolet/relay/secret[/"]' || true)
if [ -n "$hits" ]; then note "secret imports relay code (must stay standalone):"; echo "$hits"; else ok "clean"; fi

echo "secret consumers — auth/, sdk/ and jobq/ import nothing from the secret module:"
hits=$(grep -rnE '"github\.com/wyolet/relay/secret[/"]' auth/ sdk/ jobq/ --include='*.go' || true)
if [ -n "$hits" ]; then note "a standalone module imports the secret module (only relay depends on it):"; echo "$hits"; else ok "clean"; fi

echo "license boundary — app/ never imports the verifier (it receives app/license.Checker):"
hits=$(grep -rn 'wyolet/relay/internal/license' app/ --include='*.go' || true)
if [ -n "$hits" ]; then note "app/ imports internal/license (the gate seam is app/license):"; echo "$hits"; else ok "clean"; fi

echo "client profiles — no client names in app/ outside the composition root:"
hits=$(grep -rniE 'claude-code|claude_code|claudecode|codex|opencode' app/ --include='*.go' | grep -v '_test.go' || true)
if [ -n "$hits" ]; then note "app/ names a client (profiles live in pkg/clientprofile, registered in cmd/relay/main.go):"; echo "$hits"; else ok "clean"; fi

echo "catalogview isolation — the hot path never imports the UX read-model:"
hits=$(grep -rn 'wyolet/relay/app/catalogview' app/plan/ app/pipeline/ app/keypool/ --include='*.go' || true)
if [ -n "$hits" ]; then note "plan/pipeline/keypool imports app/catalogview (UX views must stay off the hot path):"; echo "$hits"; else ok "clean"; fi

# Import graphs, not greps: a transitive import through another pkg/ package
# counts too. A go list failure fails the check rather than passing it empty.
server_pkgs='^github\.com/wyolet/relay/(app|internal)/'

echo "catalog kinds — pkg/catalogkind/ links nothing from app/ or internal/, tests included:"
if ! deps=$(go list -deps -test ./pkg/catalogkind/... 2>&1); then
  note "go list failed:"; echo "$deps"
else
  hits=$(echo "$deps" | grep -E "$server_pkgs" | sort -u || true)
  if [ -n "$hits" ]; then note "pkg/catalogkind/ depends on server code:"; echo "$hits"; else ok "clean"; fi
fi

echo "catalog tools — catalog-server and catalog-embed link no app/ or internal/ package but app/catalogserver:"
if ! deps=$(go list -deps ./cmd/catalog-server ./cmd/catalog-embed 2>&1); then
  note "go list failed:"; echo "$deps"
else
  hits=$(echo "$deps" | grep -E "$server_pkgs" | grep -vx 'github.com/wyolet/relay/app/catalogserver' || true)
  if [ -n "$hits" ]; then note "a catalog tool depends on server code (share it through pkg/catalogkind/):"; echo "$hits"; else ok "clean"; fi
fi

echo "Rule 4b — no vendor names in Go identifier declarations (app/, pkg/, internal/):"
# Vendor names (openai/anthropic/gemini, case-insensitive) must not appear in
# declared Go identifiers: types, functions, methods, variables, constants.
# They may appear in string literals, comments, json/yaml struct tags, URL paths,
# and error messages.
#
# Test files are excluded: integration test helpers, fixture constants, and test
# function names legitimately reference specific vendors (e.g. TestGeminiIntegration_*,
# anthropicStreamHead) — these are about vendor wire formats, not shared infrastructure.
#
# Allowlist (explicit, justified):
#   pkg/adapters/name.go           — OpenAI/Anthropic/Gemini/OpenAIResponses/OpenAIEmbeddings
#                                    are the adapter-vocabulary Name constants; vendor names
#                                    here are the deliberate public identity of each wire protocol.
#   pkg/clientprofile/claudecode.go — anthropicModel/anthropicModelList implement the Anthropic
#                                    model-list wire shape for the Claude Code client profile;
#                                    vendor-specific by design.
vendor_id_hits=$(
  grep -rniE \
    '^\s*(type\s+\w*(openai|anthropic|gemini)|func\s+(\([^)]*\)\s*)?\w*(openai|anthropic|gemini)|(var|const)\s+\w*(openai|anthropic|gemini))\w*' \
    app/ pkg/ internal/ --include='*.go' \
  | grep -v '_test\.go:' \
  | grep -v 'pkg/adapters/name\.go:' \
  | grep -v 'pkg/clientprofile/claudecode\.go:' \
  || true
)
if [ -n "$vendor_id_hits" ]; then
  note "vendor name in Go identifier declaration (see allowlist in this script):"
  echo "$vendor_id_hits"
else
  ok "clean"
fi

echo "Post-flight work must participate in shutdown:"
hits=$(grep -nE '^[[:space:]]*go[[:space:]]' app/{pipeline,proxy}/*.go app/httpapi/inference/lifecycle.go | grep -v '_test.go:' || true)
if [ -n "$hits" ]; then
  note "Use Registry.PostFlight for detached request work:"
  echo "$hits"
else
  ok "clean"
fi

if [ $fail -ne 0 ]; then
  echo
  echo "Codebase-rule check FAILED — see CLAUDE.md \"Codebase rules\"."
  exit 1
fi
echo
echo "All codebase-rule checks passed."
