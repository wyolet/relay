#!/usr/bin/env bash
# Builds, lints and unit-tests the packages the working tree's changes reach: those with a file
# changed since the branch left CHANGED_FROM (default origin/dev), and every package of the
# workspace that depends on one of them. `make test-changed` runs it.
set -euo pipefail
cd "$(dirname "$0")/.."
: "${GO_TEST:?run make test-changed}" "${GOLANGCI_LINT:?run make test-changed}"

base=${CHANGED_FROM-origin/dev}
git rev-parse --verify --quiet "$base^{commit}" >/dev/null \
  || { echo "test-changed: CHANGED_FROM names no commit: '$base'" >&2; exit 2; }
fork=$(git merge-base "$base" HEAD) \
  || { echo "test-changed: HEAD shares no history with '$base'" >&2; exit 2; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

{ git diff -z --name-only --no-renames "$fork"; git ls-files -z --others --exclude-standard; } \
  | tr '\0' '\n' | sort -u >"$tmp/files"
[ -s "$tmp/files" ] || { echo "Nothing changed since $base."; exit 0; }

dependents=1
if grep -qE '(^|/)go\.(mod|sum)$|^go\.work(\.sum)?$|^Makefile$|^build\.env$' "$tmp/files"; then
  echo "Module files, the Makefile or build.env changed, which reaches every package: the whole run"
  echo "belongs to CI. Only the packages with changed Go files run here."
  dependents=0
  sed -n '/\.go$/p' "$tmp/files" >"$tmp/go-files"
  mv "$tmp/go-files" "$tmp/files"
fi

# Prints "<module dir> <package dir> <number of non-test files>" for each package the changed files
# reach, with the given go list flags. A file belongs to the nearest package at or above it, so
# embedded files and test data count. A package's dependencies include those of its tests. One with
# an import that does not resolve is always reached: the change may have deleted what it imports.
reached() {
  go list "$@" -e -test -f '{{.Dir}}|{{.Module.Dir}}|{{.ImportPath}}|{{len .GoFiles}}|{{.Incomplete}}|{{join .Deps " "}}' work >"$tmp/packages"
  awk -F'|' -v root="$PWD" -v dependents="$dependents" '
    function relative(dir) { return dir == root ? "." : "./" substr(dir, length(root) + 2) }
    FILENAME == ARGV[1] { files["./" $0]; next }
    # "<package> [<owner>.test]" is a package rebuilt for the tests of owner. Only this row tells
    # that an import in one of those tests does not resolve.
    $3 ~ / \[/ {
      owner = $3
      sub(/^.* \[/, "", owner)
      sub(/\.test\]$/, "", owner)
      if ($5 == "true") unresolved[owner]
      next
    }
    {
      path = $3
      if (sub(/\.test$/, "", path) == 0) {
        dir = relative($1)
        packages[dir] = path
        modules[dir] = relative($2)
        sources[dir] = $4
      }
      if ($5 == "true") unresolved[path]
      deps[path] = deps[path] " " $6
    }
    END {
      for (dir in files)
        while (sub(/\/[^\/]*$/, "", dir))
          if (dir in packages) { changed[packages[dir]]; break }
      for (dir in packages) {
        path = packages[dir]
        hit = path in changed || (dependents && path in unresolved)
        n = dependents ? split(deps[path], names, " ") : 0
        for (i = 1; i <= n && !hit; i++) hit = names[i] in changed
        if (hit) print modules[dir], dir, sources[dir]
      }
    }' "$tmp/files" "$tmp/packages" | sort
}

status=0

bash scripts/check-codebase-rules.sh || status=1

unformatted=$(sed -n '/\.go$/p' "$tmp/files" | while IFS= read -r f; do [ ! -f "$f" ] || gofmt -l "$f"; done) || status=1
[ -z "$unformatted" ] || { echo "These files need gofmt:"; echo "$unformatted"; status=1; }

reached >"$tmp/tested"
# golangci-lint loads the integration-tagged files too (.golangci.yml).
reached -tags=integration >"$tmp/linted"

if [ -s "$tmp/tested" ]; then
  echo "Packages:"
  awk '{ print "  " $2 }' "$tmp/tested"
  awk '$3 > 0 { print $2 }' "$tmp/tested" >"$tmp/built"
  [ ! -s "$tmp/built" ] || xargs go build -o /dev/null <"$tmp/built" || status=1
else
  echo "No package with unit tests or code to build depends on the changed files."
fi

awk '{ print $1 }' "$tmp/linted" | sort -u >"$tmp/modules"
while IFS= read -r module; do
  awk -v m="$module" '$1 == m { print ($2 == m ? "." : "./" substr($2, length(m) + 2)) }' "$tmp/linted" >"$tmp/module"
  (cd "$module" && xargs "$GOLANGCI_LINT" run <"$tmp/module") || status=1
done <"$tmp/modules"

if [ -s "$tmp/tested" ]; then
  # GO_TEST is a command line, not one word.
  # shellcheck disable=SC2086
  awk '{ print $2 }' "$tmp/tested" | xargs $GO_TEST || status=1
fi

exit "$status"
