#!/usr/bin/env bash
# Selects, for docker buildx, the BuildKit that the ci-build runners name in CI_BUILDKIT_ENDPOINT.
# Its build steps reach the internet only through CI_BUILD_PROXY, which buildx reads from Docker's
# client configuration and passes on with every build.
set -euo pipefail
: "${CI_BUILDKIT_ENDPOINT:?}" "${CI_BUILD_PROXY:?}"

dir=${DOCKER_CONFIG:-$HOME/.docker}
mkdir -p "$dir"
jq -n --arg proxy "$CI_BUILD_PROXY" \
  '{proxies: {default: {httpProxy: $proxy, httpsProxy: $proxy, noProxy: "localhost,127.0.0.1"}}}' >"$dir/config.json"
docker buildx create --name ci-build --driver remote --use "$CI_BUILDKIT_ENDPOINT"
docker buildx inspect --bootstrap
