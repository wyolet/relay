#!/usr/bin/env bash
# Records the wire rules and request bodies of the current code in
# sdk/wirerules/testdata, for every binding of the embedded catalog and of the
# relay-catalog release versions.env pins. That release's data tarball is
# fetched, and checked against CATALOG_SHA256, only when the recording holds
# the bindings of another one.
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=versions.env
. ./versions.env

args=(-update)
if [ "$(awk 'NR == 1 { print $3 }' sdk/wirerules/testdata/pinned.tsv)" != "$CATALOG_VERSION" ]; then
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  tarball="relay-catalog-data-${CATALOG_VERSION}.tar.gz"
  curl -fsSL -o "$work/$tarball" "https://github.com/wyolet/relay-catalog/releases/download/${CATALOG_VERSION}/$tarball" \
    || { echo "record-wire-bodies: relay-catalog release ${CATALOG_VERSION} has no ${tarball}" >&2; exit 1; }
  [ "$(shasum -a 256 "$work/$tarball" | cut -d' ' -f1)" = "$CATALOG_SHA256" ] \
    || { echo "record-wire-bodies: ${tarball} does not match CATALOG_SHA256 in versions.env" >&2; exit 1; }
  tar -xz -C "$work" -f "$work/$tarball" data
  go run ./cmd/catalog-embed -o "$work/catalog.json" -version "$CATALOG_VERSION" "$work/data"
  args+=(-pinned-catalog "$work/catalog.json")
fi

cd sdk
go test ./wirerules -count=1 -run '^TestRecorded' "${args[@]}"
