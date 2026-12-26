#!/usr/bin/env bash
# Masks the plugin's repository in the job's log and writes it as the step output `repository`. The name
# comes from GitHub's answer to the deploy key: a step prints its inputs before it can mask them, and of
# those only a secret is hidden.
#
#   GH_TOKEN=<token> CI_PLUGIN_KEY=<private key> scripts/mask-plugin-repository.sh
set -euo pipefail
: "${CI_PLUGIN_KEY:?}" "${GITHUB_OUTPUT:?}"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
(umask 077 && printf '%s\n' "$CI_PLUGIN_KEY" >"$tmp/key")
gh api meta --jq '.ssh_keys[] | "github.com " + .' >"$tmp/known_hosts"

# GitHub greets a deploy key as "Hi <owner>/<name>!" and ends the session with status 1.
greeting=$(ssh -F none -T -i "$tmp/key" -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=10 \
  -o ConnectionAttempts=3 -o UserKnownHostsFile="$tmp/known_hosts" git@github.com 2>&1) || true
if ! [[ $greeting =~ Hi\ ([A-Za-z0-9-]+)/([A-Za-z0-9._-]+)! ]]; then
  echo "::error::GitHub did not name the repository of CI_PLUGIN_KEY"
  exit 1
fi
owner=${BASH_REMATCH[1]}
name=${BASH_REMATCH[2]}

printf '::add-mask::%s\n' "$owner/$name" "$owner" "$name"
echo "repository=$owner/$name" >>"$GITHUB_OUTPUT"
