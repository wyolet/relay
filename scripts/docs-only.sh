#!/usr/bin/env bash
# Succeeds when two commits differ in nothing but documentation.
#
#   scripts/docs-only.sh <from> <to>
set -euo pipefail
: "${2:?usage: docs-only.sh FROM TO}"

documentation=('docs/**')

code=$(git diff --name-only --no-renames "$1" "$2" -- ':(top)' "${documentation[@]/#/:(top,glob,exclude)}")
[ -z "$code" ]
