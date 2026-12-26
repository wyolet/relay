.PHONY: help dev dev-compose dev-redis dev-down down logs migrate seed seed-wipe seed-reset restart \
        image dev-push push-all local-image run-local image-assets-check \
        version release release-patch release-minor release-major _release _release-preflight \
        check test-changed chart-lint sqlc-generate test test-race test-fuzz test-equivalence test-cover test-race-cover cover-check \
        bench-gate bench-baseline test-integration test-integration-run smoke-mock breakers-reset \
        control-rebuild control-logs control-login control-whoami control-openapi \
        ui-fetch ui-pin catalog-pin build clean schemas catalog-validate catalog-embed wire-bodies lint-rules lint vulncheck

# Load .env if present.
-include .env
export

# go test without the deployment endpoints .env exports, so a test can only
# reach servers named by RELAY_TEST_* variables. Absolute path: a PATH-shadowing
# `env` shell script (some installers drop one in ~/.local/bin) ignores its args.
GO_TEST := /usr/bin/env -u RELAY_PG_DSN -u RELAY_CH_DSN -u RELAY_REDIS_ADDR -u RELAY_OTLP_ENDPOINT go test

# Release BOM: pinned companion-artifact versions (UI_VERSION, CATALOG_VERSION).
include versions.env

# Go build settings (GOEXPERIMENT), exported to every go, golangci-lint and
# govulncheck call below.
include build.env

# Registry + image
REGISTRY    ?= ghcr.io/wyolet
IMAGE_NAME  ?= relay
VERSION     ?= latest
GIT_REVISION := $(shell git rev-parse --short HEAD 2>/dev/null)

# Latest semver tag in repo, or v0.0.0 if none.
LATEST_TAG       := $(shell git tag -l 'v*.*.*' --sort=-v:refname 2>/dev/null | head -n1)
LATEST_TAG       := $(or $(LATEST_TAG),v0.0.0)
CURRENT_VERSION  := $(LATEST_TAG:v%=%)
VERSION_MAJOR    := $(word 1,$(subst ., ,$(CURRENT_VERSION)))
VERSION_MINOR    := $(word 2,$(subst ., ,$(CURRENT_VERSION)))
VERSION_PATCH    := $(word 3,$(subst ., ,$(CURRENT_VERSION)))
NEXT_PATCH       := v$(VERSION_MAJOR).$(VERSION_MINOR).$(shell echo $$(($(VERSION_PATCH) + 1)))
NEXT_MINOR       := v$(VERSION_MAJOR).$(shell echo $$(($(VERSION_MINOR) + 1))).0
NEXT_MAJOR       := v$(shell echo $$(($(VERSION_MAJOR) + 1))).0.0

# Compose: prod-shape base + dev overrides (dev-stack-wired, builds locally).
# `docker compose up` without -f auto-loads docker-compose.override.yml instead
# (standalone mode — bundles PG/CH/Jaeger).
COMPOSE_BASE := deploy/compose/docker-compose.yml
COMPOSE_DEV  := deploy/compose/docker-compose.dev.yml
COMPOSE_DEV_ARGS := --env-file .env --env-file versions.env -f $(COMPOSE_BASE) -f $(COMPOSE_DEV)

# PG DSN for host-side migrate/seed (talks to dev-stack PG).
PG_DSN := $(RELAY_PG_DSN)

# Control plane endpoints (operator-facing API on :5103, fronted by relay-control-api.wyolet.dev).
CONTROL_LOCAL  := http://localhost:5103
CONTROL_PUBLIC := https://relay-control-api.wyolet.dev
CONTROL_HOST   ?= $(CONTROL_PUBLIC)
COOKIE_JAR     := /tmp/relay-control-cookie.txt

# UI_VERSION + CATALOG_VERSION come from versions.env (the release BOM, included
# above). UI_DIST_DIR is where `make ui-fetch` drops the embedded SPA.
UI_DIST_DIR := cmd/relay/web/dist

help: ## Show this help
	@echo '════════════════════════════════════════════════════════════════'
	@echo '  wyolet relay — Makefile commands'
	@echo '════════════════════════════════════════════════════════════════'
	@echo ''
	@echo '⚡ Local dev (host-side go run — fastest inner loop):'
	@echo '  make dev               start dragonfly in compose, then go run relay on :$(DEV_DATA_PORT)/:$(DEV_CONTROL_PORT)'
	@echo '  make dev-redis         bring up just the dragonfly container (host-published on $(RELAY_VALKEY_PORT))'
	@echo '  make dev-down          stop the dragonfly container'
	@echo ''
	@echo '🐋 Full compose stack (multi-pod + nginx LB — for integration shape):'
	@echo '  make dev-compose       bring stack up (build relay-a/b locally, PG/CH/Jaeger from dev-stack)'
	@echo '  make down              stop + remove (no volume drop)'
	@echo '  make logs              tail relay-a/b logs'
	@echo '  make migrate           run migrations against dev-stack PG'
	@echo '  make seed              seed config/ + catalog into PG (no wipe)'
	@echo '  make seed-wipe         delete system/host/provider-owned catalog rows (keeps user-owned + settings)'
	@echo '  make seed-reset        wipe then seed — full catalog reset'
	@echo '  make restart           restart relay-a/b + nginx after a code change'
	@echo ''
	@echo '🛂 Control plane:'
	@echo '  make control-rebuild   rebuild + restart relay-a (control listener)'
	@echo '  make control-logs      tail relay-a logs'
	@echo '  make control-login     POST /control/login using .env creds'
	@echo '  make control-whoami    GET /control/whoami'
	@echo '  make control-openapi   list paths from /openapi.json'
	@echo ''
	@echo '🏗️  Container — bake on cluster:'
	@echo '  make image             build + push :$(VERSION) + :latest + :$(GIT_REVISION) to Harbor (prod)'
	@echo '  make dev-push          build + push :dev + :$(GIT_REVISION) (dev moving label)'
	@echo '  make push-all          build + push prod and dev'
	@echo '  make local-image       bake into local docker daemon as relay:dev'
	@echo '  make run-local         boot the local image on :8080'
	@echo '  make image-assets-check  asset stage passes with the pinned UI + catalog hashes, fails with wrong ones'
	@echo ''
	@echo '🏷️  Release (tag + push; CI publishes images + chart):'
	@echo '  make version           show current version'
	@echo '  make release           tag next patch (X.Y.Z → X.Y.(Z+1))'
	@echo '  make release-minor     tag next minor'
	@echo '  make release-major     tag next major'
	@echo ''
	@echo '🧰 Go:'
	@echo '  make sqlc-generate     regenerate sqlc code'
	@echo '  make check             CI gate: gofmt, codebase rules, golangci-lint, tests, chart lint'
	@echo '  make test-changed      build, lint and unit tests of what the branch changed (CHANGED_FROM=origin/dev)'
	@echo '  make lint              golangci-lint every module'
	@echo '  make chart-lint        helm lint chart/'
	@echo '  make test              go test ./...'
	@echo '  make test-race         unit tests of every module under -race'
	@echo '  make test-fuzz         each fuzz target for $(FUZZ_TIME)'
	@echo '  make test-cover        unit tests with a coverprofile in $(COVER_DIR)'
	@echo '  make test-race-cover   the same under -race'
	@echo '  make cover-check       per-package coverage vs scripts/coverage-tiers.txt'
	@echo '  make bench-gate        allocs/op vs $(BENCH_BASELINE) (±$(BENCH_ALLOC_TOLERANCE)%)'
	@echo '  make bench-baseline    regenerate $(BENCH_BASELINE)'
	@echo '  make test-integration  integration tag, race, against ephemeral compose pg + dragonfly'
	@echo '  make test-integration-run  the same against $$RELAY_TEST_PG_DSN + $$RELAY_TEST_REDIS_ADDR (no compose)'
	@echo '  make smoke-mock        replay recorded fixtures through relay → RELAY_MOCK_BASE_URL'
	@echo '  make ui-fetch          fetch relay-ui $(UI_VERSION) into $(UI_DIST_DIR)'
	@echo '  make ui-pin UI_VERSION=vX.Y.Z  pin a relay-ui release + its sha256 in versions.env'
	@echo '  make catalog-pin CATALOG_VERSION=vX.Y.Z  pin a relay-catalog release + its data tarball sha256 in versions.env'
	@echo '  make wire-bodies       record the request bodies of every catalog binding (sdk/wirerules/testdata)'
	@echo '  make build             ui-fetch + go build → ./relay'
	@echo '  make clean             drop UI dist + binary'
	@echo ''
	@echo '════════════════════════════════════════════════════════════════'
	@echo '⚙️  Current configuration:'
	@echo '════════════════════════════════════════════════════════════════'
	@echo '  Registry:      $(REGISTRY)'
	@echo '  Image:         $(IMAGE_NAME)'
	@echo '  Version:       $(VERSION)'
	@echo '  Git revision:  $(GIT_REVISION)'
	@echo '  Latest tag:    $(LATEST_TAG)'
	@echo ''

# --- local dev (host-side go run) ---

# Ports for `make dev`. Match what Caddy on dev-stack expects (relay-api.wyolet.dev
# → Mac:$RELAY_LB_PORT, relay-control-api.wyolet.dev → Mac:$RELAY_CONTROL_PORT)
# so the live URLs keep working without touching dev-stack.
DEV_DATA_PORT    ?= $(RELAY_LB_PORT)
DEV_CONTROL_PORT ?= $(RELAY_CONTROL_PORT)
RELAY_VALKEY_PORT ?= 6379

dev: dev-redis ## build a fresh ./relay binary, then serve it against dev-stack PG/CH + local dragonfly
	@echo "▸ building ./relay…"
	CGO_ENABLED=0 go build -o relay ./cmd/relay
	@echo "▸ relay-api.wyolet.dev → Mac:$(DEV_DATA_PORT)   control → :$(DEV_CONTROL_PORT)"
	RELAY_PORT=$(DEV_DATA_PORT) \
	RELAY_CONTROL_PORT=$(DEV_CONTROL_PORT) \
	RELAY_REDIS_ADDR=127.0.0.1:$(RELAY_VALKEY_PORT) \
	RELAY_CONFIG_DIR=$(CURDIR)/deploy/compose/config \
	RELAY_INSTANCE_ID=relay-local \
	./relay

dev-redis: ## bring up just the dragonfly container, host-published on $(RELAY_VALKEY_PORT)
	RELAY_VALKEY_PORT=$(RELAY_VALKEY_PORT) docker compose $(COMPOSE_DEV_ARGS) up -d dragonfly
	@until docker exec relay-dragonfly redis-cli ping >/dev/null 2>&1; do sleep 0.5; done
	@echo "dragonfly ready on 127.0.0.1:$(RELAY_VALKEY_PORT)"

dev-down: ## stop the dragonfly container
	docker compose $(COMPOSE_DEV_ARGS) stop dragonfly

breakers-reset: ## clear all keypool circuit-breaker state in dragonfly (lets the next request retry from healthy). Token revocations live separately, under limit:{team:<id>}:jti:<jti>
	@for k in $$(docker exec relay-dragonfly redis-cli --scan --pattern 'secret_health:*'); do \
		docker exec -i relay-dragonfly redis-cli del "$$k" >/dev/null; \
	done
	@echo "circuit breakers cleared"

# --- full compose stack ---

dev-compose: ## bring full multi-pod stack up against dev-stack
	docker compose $(COMPOSE_DEV_ARGS) up -d --build
	@echo "Waiting for relay LB on :$(RELAY_LB_PORT)..."
	@until curl -sf http://localhost:$(RELAY_LB_PORT)/healthz >/dev/null 2>&1; do sleep 1; done
	@echo "Stack up. nginx → :$(RELAY_LB_PORT)  control → :$(RELAY_CONTROL_PORT)"

down: ## stop + remove
	docker compose $(COMPOSE_DEV_ARGS) down --remove-orphans

logs: ## tail relay-a/b logs
	docker compose $(COMPOSE_DEV_ARGS) logs -f relay-a relay-b

migrate: ## run migrations against dev-stack PG
	RELAY_PG_DSN='$(PG_DSN)' go run ./cmd/relay migrate up

seed: seed-system seed-catalog ## seed both relay-internal yamls (./config) and the public catalog (../relay-catalog/data)

seed-system: ## seed relay-internal yamls from ./config — system RLs + users
	RELAY_PG_DSN='$(PG_DSN)' go run ./cmd/relay seed --from config --apply

seed-catalog: ## seed the public catalog from $$RELAY_CATALOG_DIR (default ../relay-catalog/data)
	@if [ -z "$${RELAY_CATALOG_DIR:-}" ] && [ ! -d ../relay-catalog/data ]; then \
		echo "error: set RELAY_CATALOG_DIR or clone wyolet/relay-catalog as ../relay-catalog"; exit 1; \
	fi
	RELAY_PG_DSN='$(PG_DSN)' go run ./cmd/relay seed --from "$${RELAY_CATALOG_DIR:-../relay-catalog/data}" --apply

seed-loadtest: ## seed catalog from deploy/compose/config (load-tester fixtures)
	RELAY_PG_DSN='$(PG_DSN)' go run ./cmd/relay seed --from deploy/compose/config --apply

# `make seed-wipe` deletes rows whose metadata.owner.kind is one of
# system/host/provider — the catalog tier. User-owned rows (the operator's
# own relay keys, hand-edited policies, BYO host keys) survive. Settings
# and schema_migrations are never touched.
SEED_WIPE_KINDS := 'system','host','provider'

# Delete order respects FK RESTRICTs: drop dependents (policy/pricing/
# secret rows) before the models/hosts/providers they point at. Join
# tables (policy_models, policy_host_keys, pricing_models) cascade with
# their owning rows.
define SEED_WIPE_SQL
BEGIN;
DELETE FROM pricings    WHERE metadata->'owner'->>'kind' IN ($(SEED_WIPE_KINDS));
DELETE FROM policies    WHERE metadata->'owner'->>'kind' IN ($(SEED_WIPE_KINDS));
DELETE FROM secrets     WHERE metadata->'owner'->>'kind' IN ($(SEED_WIPE_KINDS));
DELETE FROM rate_limits WHERE metadata->'owner'->>'kind' IN ($(SEED_WIPE_KINDS));
DELETE FROM models      WHERE metadata->'owner'->>'kind' IN ($(SEED_WIPE_KINDS));
DELETE FROM hosts       WHERE metadata->'owner'->>'kind' IN ($(SEED_WIPE_KINDS));
DELETE FROM providers   WHERE metadata->'owner'->>'kind' IN ($(SEED_WIPE_KINDS));
COMMIT;
endef
export SEED_WIPE_SQL

seed-wipe: ## delete system/host/provider-owned catalog rows (keeps user-owned + settings). Destructive.
	@printf "About to delete owner.kind ∈ ($(SEED_WIPE_KINDS)) rows from pricings/policies/secrets/rate_limits/models/hosts/providers.\nUser-owned rows + settings survive.\nPG_DSN=$(PG_DSN)\nType 'yes' to continue: " && read ans && [ "$$ans" = "yes" ] || (echo "aborted"; exit 1)
	@echo "$$SEED_WIPE_SQL" | psql '$(PG_DSN)' -v ON_ERROR_STOP=1

seed-reset: seed-wipe seed ## wipe catalog tables then seed-system + seed-catalog

restart: ## restart relay-a/b + nginx after a rebuild
	docker compose $(COMPOSE_DEV_ARGS) up -d --build relay-a relay-b
	docker compose $(COMPOSE_DEV_ARGS) restart nginx

# --- container (bake on cluster) ---

image: ## build + push prod (multi-tag)
	@echo "▸ pushing $(REGISTRY)/$(IMAGE_NAME) — version=$(VERSION) sha=$(GIT_REVISION)"
	VERSION=$(VERSION) GIT_REVISION=$(GIT_REVISION) UI_VERSION=$(UI_VERSION) UI_SHA256=$(UI_SHA256) CATALOG_REF=$(CATALOG_VERSION) CATALOG_SHA256=$(CATALOG_SHA256) docker buildx bake -f docker-bake.hcl --push prod

dev-push: ## build + push :dev moving label
	@echo "▸ pushing $(REGISTRY)/$(IMAGE_NAME):dev — sha=$(GIT_REVISION)"
	GIT_REVISION=$(GIT_REVISION) UI_VERSION=$(UI_VERSION) UI_SHA256=$(UI_SHA256) CATALOG_REF=$(CATALOG_VERSION) CATALOG_SHA256=$(CATALOG_SHA256) docker buildx bake -f docker-bake.hcl --push dev

push-all: ## build + push both prod and dev
	VERSION=$(VERSION) GIT_REVISION=$(GIT_REVISION) UI_VERSION=$(UI_VERSION) UI_SHA256=$(UI_SHA256) CATALOG_REF=$(CATALOG_VERSION) CATALOG_SHA256=$(CATALOG_SHA256) docker buildx bake -f docker-bake.hcl --push all

local-image: ## bake into local docker as relay:dev
	UI_VERSION=$(UI_VERSION) UI_SHA256=$(UI_SHA256) CATALOG_REF=$(CATALOG_VERSION) CATALOG_SHA256=$(CATALOG_SHA256) docker buildx bake -f docker-bake.hcl local

run-local: local-image ## boot the local image on :8080
	docker run --rm -p 8080:8080 --name relay-local relay:dev

# --- release ---

version: ## show current version from git tags
	@echo "Current: $(LATEST_TAG)  (M=$(VERSION_MAJOR) m=$(VERSION_MINOR) p=$(VERSION_PATCH))"

# A pushed v*.*.* tag on main is the release: CI (.github/workflows/release.yml)
# builds and pushes the images and the chart. These targets only tag.
#   SKIP_CHECK=1 make release   # skip the CI check (the release workflow still requires it)
# Tags are fetched first, then a sub-make re-reads them to compute the next tag.
release: release-patch ## tag + push the next patch version

release-patch: ## tag + push the next patch version
	@git fetch -q --tags --force origin
	@$(MAKE) --no-print-directory _release BUMP=PATCH

release-minor: ## tag + push the next minor version
	@git fetch -q --tags --force origin
	@$(MAKE) --no-print-directory _release BUMP=MINOR

release-major: ## tag + push the next major version
	@git fetch -q --tags --force origin
	@$(MAKE) --no-print-directory _release BUMP=MAJOR

RELEASE_TAG = $(NEXT_$(BUMP))

_release: _release-preflight
	git tag -a $(RELEASE_TAG) -m "Release $(RELEASE_TAG)"
	git push origin $(RELEASE_TAG)
	@echo "✓ tagged $(RELEASE_TAG) (from $(LATEST_TAG)); CI builds and publishes it."

# The tag must point at what's on origin/main, or CI builds something unreviewed,
# and main's CI must have passed on it, or the release workflow refuses to publish.
_release-preflight:
	@[ -n "$(RELEASE_TAG)" ] || { echo "✗ BUMP must be PATCH, MINOR or MAJOR"; exit 1; }
	@! git rev-parse $(RELEASE_TAG) >/dev/null 2>&1 || { echo "✗ tag $(RELEASE_TAG) already exists"; exit 1; }
	@git diff --quiet && git diff --cached --quiet \
		|| { echo "✗ uncommitted changes — commit or stash first"; exit 1; }
	@git fetch -q origin main
	@[ "$$(git rev-parse HEAD)" = "$$(git rev-parse origin/main)" ] \
		|| { echo "✗ HEAD is not origin/main — release from a pushed main"; exit 1; }
	@[ "$(SKIP_CHECK)" = "1" ] && echo "⚠ SKIP_CHECK=1 — skipping the CI check" \
		|| [ "$$(gh api "repos/{owner}/{repo}/actions/workflows/ci.yml/runs?head_sha=$$(git rev-parse HEAD)&event=push&status=success&per_page=1" --jq .total_count)" -gt 0 ] \
		|| { echo "✗ no successful CI run on main for $$(git rev-parse --short HEAD) yet — wait for it to go green"; exit 1; }

# --- control plane ---

control-rebuild: ## rebuild relay-a (control listener)
	docker compose $(COMPOSE_DEV_ARGS) up -d --build --force-recreate relay-a
	@echo "Waiting for control listener..."
	@until curl -sfo /dev/null $(CONTROL_LOCAL)/openapi.json; do sleep 1; done
	@echo "Control listener up at $(CONTROL_LOCAL) ($(CONTROL_PUBLIC))."

control-logs: ## tail relay-a logs
	docker compose $(COMPOSE_DEV_ARGS) logs -f relay-a

control-login: ## POST /control/login (username from users YAML, password from .env)
	@test -f .env || (echo "no .env; create one with RELAY_ADMIN_PASSWORD" && exit 1)
	@USERNAME=$$(grep -hm1 '^[[:space:]]*username:' deploy/compose/config/users/*.yaml 2>/dev/null | sed -E 's/.*username:[[:space:]]*//'); \
	 PASSWORD=$$(grep '^RELAY_ADMIN_PASSWORD=' .env | cut -d= -f2-); \
	 if [ -z "$$USERNAME" ]; then USERNAME=admin; fi; \
	 rm -f $(COOKIE_JAR); \
	 curl -sS -c $(COOKIE_JAR) -X POST $(CONTROL_HOST)/control/login \
	   -H 'content-type: application/json' \
	   -d "{\"username\":\"$$USERNAME\",\"password\":\"$$PASSWORD\"}" \
	   -w "\nstatus=%{http_code}\n"

control-whoami: ## GET /control/whoami
	@curl -sS -b $(COOKIE_JAR) -w "\nstatus=%{http_code}\n" $(CONTROL_HOST)/control/whoami

control-openapi: ## list paths from /openapi.json
	@curl -sS $(CONTROL_HOST)/openapi.json | python3 -c \
	  "import json,sys; d=json.load(sys.stdin); print('title:', d['info']['title']); print('paths:'); [print(' ', p) for p in sorted(d['paths'])]"

# --- go ---

sqlc-generate: ## regenerate sqlc code (root module and auth module)
	sqlc generate
	cd auth && sqlc generate

UI_REPO     := wyolet/relay-ui
UI_TARBALL  := relay-ui-$(UI_VERSION).tar.gz

ui-fetch: ## fetch relay-ui $(UI_VERSION) and verify it against UI_SHA256 from versions.env
	@command -v gh >/dev/null || { echo "ui-fetch: 'gh' is required. Install GitHub CLI and 'gh auth login'."; exit 1; }
	@[ -n "$(UI_SHA256)" ] || { echo "ui-fetch: UI_SHA256 is not set; pin it with 'make ui-pin UI_VERSION=$(UI_VERSION)'."; exit 1; }
	@echo "Fetching relay-ui $(UI_VERSION) from $(UI_REPO)..."
	@mkdir -p $(UI_DIST_DIR)
	@tmp=$$(mktemp -d); \
	  gh release download "$(UI_VERSION)" --repo "$(UI_REPO)" \
	    --pattern "$(UI_TARBALL)" --dir "$$tmp" --clobber \
	    || { echo "ui-fetch: download failed (check 'gh auth status' and that release $(UI_VERSION) exists)."; rm -rf "$$tmp"; exit 1; }; \
	  ( cd "$$tmp" && echo "$(UI_SHA256)  $(UI_TARBALL)" | shasum -a 256 -c - ) \
	    || { echo "ui-fetch: $(UI_TARBALL) does not match UI_SHA256 in versions.env."; rm -rf "$$tmp"; exit 1; }; \
	  rm -rf $(UI_DIST_DIR)/* ; \
	  tar -xz -C $(UI_DIST_DIR) --strip-components=1 -f "$$tmp/$(UI_TARBALL)"; \
	  rm -rf "$$tmp"
	@echo "UI fetched into $(UI_DIST_DIR)"

ui-pin: ## pin a relay-ui release in versions.env: make ui-pin UI_VERSION=vX.Y.Z
	scripts/pin-ui.sh "$(UI_VERSION)"

catalog-pin: ## pin a relay-catalog release in versions.env: make catalog-pin CATALOG_VERSION=vX.Y.Z
	scripts/pin-catalog.sh "$(CATALOG_VERSION)"
	scripts/record-wire-bodies.sh

SHA256_WRONG := 0000000000000000000000000000000000000000000000000000000000000000
ASSETS_BUILD := docker buildx build --progress=plain --target assets --output type=cacheonly --no-cache-filter assets

image-assets-check: ## build the image's asset stage with the pinned UI + catalog hashes (must pass), then a wrong and an empty one of each (must fail)
	$(ASSETS_BUILD) --build-arg UI_VERSION=$(UI_VERSION) --build-arg UI_SHA256=$(UI_SHA256) \
	  --build-arg CATALOG_REF=$(CATALOG_VERSION) --build-arg CATALOG_SHA256=$(CATALOG_SHA256) .
	@for sum in $(SHA256_WRONG) ""; do \
	  out=$$($(ASSETS_BUILD) --build-arg UI_VERSION=$(UI_VERSION) --build-arg UI_SHA256=$$sum \
	    --build-arg CATALOG_REF=$(CATALOG_VERSION) --build-arg CATALOG_SHA256=$(CATALOG_SHA256) . 2>&1) \
	    && { echo "image-assets-check: the asset stage built with UI_SHA256='$$sum'"; exit 1; }; \
	  echo "$$out" | grep -qE 'ui.tar.gz: FAILED|UI_SHA256 is not set' \
	    || { echo "$$out"; echo "image-assets-check: UI_SHA256='$$sum' failed for another reason"; exit 1; }; \
	  echo "image-assets-check: UI_SHA256='$$sum' refused"; \
	  out=$$($(ASSETS_BUILD) --build-arg UI_VERSION=$(UI_VERSION) --build-arg UI_SHA256=$(UI_SHA256) \
	    --build-arg CATALOG_REF=$(CATALOG_VERSION) --build-arg CATALOG_SHA256=$$sum . 2>&1) \
	    && { echo "image-assets-check: the asset stage built with CATALOG_SHA256='$$sum'"; exit 1; }; \
	  echo "$$out" | grep -qE 'catalog.tar.gz: FAILED|CATALOG_SHA256 is not set' \
	    || { echo "$$out"; echo "image-assets-check: CATALOG_SHA256='$$sum' failed for another reason"; exit 1; }; \
	  echo "image-assets-check: CATALOG_SHA256='$$sum' refused"; \
	done

build: ui-fetch ## ui-fetch + go build → ./relay
	CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/wyolet/relay/internal/config.DefaultCatalogVersion=$(CATALOG_VERSION)" -o relay ./cmd/relay

clean: ## drop UI dist + binary
	rm -rf $(UI_DIST_DIR)
	rm -f relay

test: ## go test ./... (all modules)
	$(GO_TEST) ./...
	cd sdk && $(GO_TEST) ./...
	cd auth && $(GO_TEST) ./...
	cd secret && $(GO_TEST) ./...

test-race: ## unit tests under -race (all modules)
	$(GO_TEST) -race ./...
	cd sdk && $(GO_TEST) -race ./...
	cd auth && $(GO_TEST) -race ./...
	cd secret && $(GO_TEST) -race ./...

# One target at a time: `go test -fuzz` fuzzes a single function per run. Only
# the parsers of untrusted bearers, of request bodies' model and of stored
# ciphertext, the async tools search of request bodies, the model reference
# grammar that grants are written in, and the stream summary filters run on
# upstream bytes, are fuzzed;
# every fuzz target's seeds and testdata/fuzz corpus also run as ordinary tests.
FUZZ_TIME ?= 10s
test-fuzz: ## fuzz the token parser, the bearer-to-principal resolver, the request model scanner, the sealed-value opener, the stream summary filters, the narrow summary decoders, the async tools search and the model reference grammar ($(FUZZ_TIME) each)
	cd auth && $(GO_TEST) -run '^$$' -fuzz '^FuzzParse$$' -fuzztime $(FUZZ_TIME) ./token
	$(GO_TEST) -run '^$$' -fuzz '^FuzzTokenPrincipal$$' -fuzztime $(FUZZ_TIME) ./app/httpapi/inference
	$(GO_TEST) -run '^$$' -fuzz '^FuzzModelScanner$$' -fuzztime $(FUZZ_TIME) ./app/httpapi/inference
	$(GO_TEST) -run '^$$' -fuzz '^FuzzModelScanner_ValidObjects$$' -fuzztime $(FUZZ_TIME) ./app/httpapi/inference
	cd secret && $(GO_TEST) -run '^$$' -fuzz '^FuzzOpen$$' -fuzztime $(FUZZ_TIME) ./aead
	cd sdk && $(GO_TEST) -run '^$$' -fuzz '^FuzzSummaryFilter$$' -fuzztime $(FUZZ_TIME) ./adapters
	cd sdk && $(GO_TEST) -run '^$$' -fuzz '^FuzzSummaryDecode$$' -fuzztime $(FUZZ_TIME) ./adapters
	cd sdk && $(GO_TEST) -run '^$$' -fuzz '^FuzzUsesAsyncTools$$' -fuzztime $(FUZZ_TIME) ./adapters/anthropic
	cd sdk && $(GO_TEST) -run '^$$' -fuzz '^FuzzParse$$' -fuzztime $(FUZZ_TIME) ./modelref
	cd sdk && $(GO_TEST) -run '^$$' -fuzz '^FuzzFormatRoundTrip$$' -fuzztime $(FUZZ_TIME) ./modelref
	cd sdk && $(GO_TEST) -run '^$$' -fuzz '^FuzzStrictRefusesStar$$' -fuzztime $(FUZZ_TIME) ./modelref
	cd sdk && $(GO_TEST) -run '^$$' -fuzz '^FuzzPrefixOptionKeepsStrictMeaning$$' -fuzztime $(FUZZ_TIME) ./modelref

test-equivalence: ## exhaustive authz equivalence checks (skipped under -race)
	$(GO_TEST) -count=1 -run 'TestEquivalence(WithLegacyEvaluator|OverGeneratedWorlds)$$' ./app/authz

# Coverage. COVER_PKGS is shared by the unit and integration profiles so the
# two are mergeable: store packages only get credit from integration runs.
COVER_DIR   ?= .cover
COVER_PKGS  ?= ./app/...,./pkg/...,./internal/...,./cmd/...
# Local runs usually lack the integration profile, so they report only; CI enforces.
COVER_ENFORCE ?= 0
COVER_TEST_FLAGS ?=

test-cover: ## unit tests of every module with coverprofiles in $(COVER_DIR)
	@mkdir -p $(COVER_DIR)
	$(GO_TEST) $(COVER_TEST_FLAGS) -coverpkg=$(COVER_PKGS) -coverprofile=$(COVER_DIR)/unit.out ./...
	cd sdk && $(GO_TEST) $(COVER_TEST_FLAGS) -coverpkg=./... -coverprofile=$(CURDIR)/$(COVER_DIR)/sdk.out ./...
	cd auth && $(GO_TEST) $(COVER_TEST_FLAGS) -coverpkg=./... -coverprofile=$(CURDIR)/$(COVER_DIR)/auth.out ./...
	cd secret && $(GO_TEST) $(COVER_TEST_FLAGS) -coverpkg=./... -coverprofile=$(CURDIR)/$(COVER_DIR)/secret.out ./...

test-race-cover: ## test-cover under -race (CI runs the unit tests once for both)
	@$(MAKE) --no-print-directory test-cover COVER_TEST_FLAGS=-race

cover-check: ## per-package coverage vs scripts/coverage-tiers.txt
	@profiles=$$(ls $(COVER_DIR)/*.out 2>/dev/null); \
		if [ -z "$$profiles" ]; then \
			echo "cover-check: no profiles in $(COVER_DIR) — run 'make test-cover' first"; exit 1; \
		fi; \
		COVER_ENFORCE=$(COVER_ENFORCE) ./scripts/covcheck.sh $$profiles

# Allocation gate. ns/op is not gated — too noisy on shared runners.
BENCH_PKGS            := ./app/httpapi/inference ./auth/token ./app/limits/lua ./app/catalog
BENCH_BASELINE        := scripts/bench-baseline.txt
BENCH_ALLOC_TOLERANCE ?= 0
BENCH_COUNT           ?= 3

# Piped through a temp file, not a pipeline: /bin/sh has no pipefail, so a
# failing `go test` would otherwise be masked by the parser's exit status.
define RUN_BENCH
out=$$(mktemp); \
	$(GO_TEST) -bench . -run '^$$$$' -benchmem -count=$(1) $(BENCH_PKGS) >"$$out" \
		|| { cat "$$out"; rm -f "$$out"; exit 1; }; \
	./scripts/benchgate.sh $(2) <"$$out"; \
	status=$$?; rm -f "$$out"; exit $$status
endef

bench-gate: ## fail on an allocs/op regression beyond $(BENCH_ALLOC_TOLERANCE)%
	@$(call RUN_BENCH,$(BENCH_COUNT),--check $(BENCH_BASELINE) --tolerance $(BENCH_ALLOC_TOLERANCE))

bench-baseline: ## regenerate $(BENCH_BASELINE) from the current tree
	@$(call RUN_BENCH,3,--baseline $(BENCH_BASELINE))

lint-rules: ## enforce the codebase rules a script can check (CLAUDE.md)
	./scripts/check-codebase-rules.sh

GOLANGCI_LINT ?= golangci-lint

lint: ## golangci-lint every module (config: .golangci.yml)
	$(GOLANGCI_LINT) run ./...
	cd sdk && $(GOLANGCI_LINT) run ./...
	cd auth && $(GOLANGCI_LINT) run ./...
	cd secret && $(GOLANGCI_LINT) run ./...

GOVULNCHECK ?= go run golang.org/x/vuln/cmd/govulncheck@v1.8.0

# Scans every module before failing, so one report lists them all.
vulncheck: ## govulncheck every module; fails on vulnerabilities the code calls
	@status=0; for m in . sdk auth secret; do \
		echo "== $$m"; (cd $$m && $(GOVULNCHECK) ./...) || status=1; \
	done; exit $$status

# golangci-lint runs govet with the integration tag, so there is no separate vet.
check: ## the light CI tier locally: gofmt, codebase rules, golangci-lint, unit tests, chart lint
	@unformatted=$$(gofmt -l $$(git ls-files '*.go')); \
		[ -z "$$unformatted" ] || { echo "These files need gofmt:"; echo "$$unformatted"; exit 1; }
	$(MAKE) --no-print-directory lint-rules
	$(MAKE) --no-print-directory lint
	$(MAKE) --no-print-directory test
	$(MAKE) --no-print-directory chart-lint

test-changed: ## build, lint and unit-test what changed since CHANGED_FROM (default origin/dev), dependents included
	./scripts/test-changed.sh

chart-lint: ## helm lint chart/
	helm lint chart

schemas: ## regenerate JSON Schemas for manifest kinds → schemas/v1alpha3/ (relay) and schemas/v1alpha1/ (auth module)
	go run ./cmd/catalog-schemas schemas/v1alpha3
	go run ./cmd/auth-schemas schemas/v1alpha1

catalog-validate: ## graph-lint and seed-check the public catalog ($$RELAY_CATALOG_DIR or ../relay-catalog/data)
	go run ./cmd/catalog-validate $${RELAY_CATALOG_DIR:-../relay-catalog/data}

catalog-embed: ## generate sdk/catalog/catalog.json.gz from the public catalog, checked out at CATALOG_VERSION
	go run ./cmd/catalog-embed -o sdk/catalog/catalog.json.gz -version $(CATALOG_VERSION) $${RELAY_CATALOG_DIR:-../relay-catalog/data}
	scripts/record-wire-bodies.sh

wire-bodies: ## record the wire rules and request bodies of every catalog binding in sdk/wirerules/testdata
	scripts/record-wire-bodies.sh

COMPOSE_TEST    := deploy/compose/docker-compose.test.yml
TEST_PG_DSN     := postgres://relay:relay@127.0.0.1:5499/relay_test?sslmode=disable
TEST_REDIS_ADDR := 127.0.0.1:6399

test-integration: ## spin up ephemeral pg + dragonfly, run integration-tagged tests with -race, tear down
	docker compose -f $(COMPOSE_TEST) up -d --wait
	$(MAKE) --no-print-directory test-integration-run RELAY_TEST_PG_DSN='$(TEST_PG_DSN)' RELAY_TEST_REDIS_ADDR='$(TEST_REDIS_ADDR)'; \
		status=$$?; \
		docker compose -f $(COMPOSE_TEST) down -v; \
		exit $$status

# Each test gets a database of its own on the RELAY_TEST_PG_DSN server (see
# internal/storage/storagetest) and a keyspace of its own on the
# RELAY_TEST_REDIS_ADDR server (pkg/kv/kvtest), so packages run in parallel.
# CI calls this target directly against its service containers. -count=1: the
# test cache cannot see database state, so a result must never come from it.
test-integration-run: ## integration-tagged tests of every module against $$RELAY_TEST_PG_DSN / $$RELAY_TEST_REDIS_ADDR
	@[ -n "$$RELAY_TEST_PG_DSN" ] || { echo "test-integration-run: set RELAY_TEST_PG_DSN"; exit 1; }
	@[ -n "$$RELAY_TEST_REDIS_ADDR" ] || { echo "test-integration-run: set RELAY_TEST_REDIS_ADDR"; exit 1; }
	@mkdir -p $(COVER_DIR)
	$(GO_TEST) -tags=integration -race -count=1 \
		-coverpkg=$(COVER_PKGS) -coverprofile=$(COVER_DIR)/integration.out ./... ; \
		status=$$?; \
		(cd auth && $(GO_TEST) -tags=integration -race -count=1 \
			-coverpkg=./... -coverprofile=$(CURDIR)/$(COVER_DIR)/auth-integration.out ./...) || status=$$?; \
		exit $$status

# The tests drop the databases they create and delete the rows they write, so
# the RELAY_TEST_CH_DSN server can be shared.
CH_TEST_PKGS := ./pkg/chttl/... ./pkg/usage/clickhouse/... ./pkg/payload/clickhouse/...
test-clickhouse-run: ## ClickHouse sink tests against $$RELAY_TEST_CH_DSN
	@[ -n "$$RELAY_TEST_CH_DSN" ] || { echo "test-clickhouse-run: set RELAY_TEST_CH_DSN"; exit 1; }
	$(GO_TEST) -tags=integration -race -count=1 $(CH_TEST_PKGS)
	$(GO_TEST) -tags=integration -race -count=1 -run '^TestIntegration_ClickHouse' ./app/httpapi/inference

# Smoke: relay → RELAY_MOCK_BASE_URL (local spec-mock-openai on :5180 by default).
# Sister repo: ../../spec-mock-openai/ provides the mock binary + fixture corpus.
# Extracts two fixture bodies (sync + streaming+parallel-tool-calls) into /tmp,
# starts the mock if not running, brings up test PG, runs the replay tests.
# Idempotent — re-running uses cached artifacts. RELAY_MOCK_BASE_URL must be set.
SPEC_MOCK_DIR    ?= $(HOME)/projects/wyolet/spec-mock-openai
MOCK_BIN         := /tmp/spec-mock-openai
MOCK_FIXTURES    := /tmp/mock-fixtures
MOCK_CORPUS      := $(SPEC_MOCK_DIR)/fixtures-corpus/openai-mini-2026-05-19.tar.zst

smoke-mock: ## replay recorded openai-mini fixtures through relay → $$RELAY_MOCK_BASE_URL
	@test -n "$(RELAY_MOCK_BASE_URL)" || { echo "RELAY_MOCK_BASE_URL is not set — set it to the mock base URL (e.g. http://localhost:5180) and re-run"; exit 1; }
	@command -v zstd >/dev/null || { echo "zstd required (brew install zstd)"; exit 1; }
	@test -d $(SPEC_MOCK_DIR) || { echo "missing $(SPEC_MOCK_DIR) — clone wyolet/spec-mock-openai"; exit 1; }
	@test -x $(MOCK_BIN) || (cd $(SPEC_MOCK_DIR) && go build -o $(MOCK_BIN) .)
	@test -d $(MOCK_FIXTURES) || (mkdir -p $(MOCK_FIXTURES) && cd $(MOCK_FIXTURES) && \
		zstd -d --stdout $(MOCK_CORPUS) | tar -xf - && rm -f gemma4.tar)
	@test -f /tmp/fixbody.json || python3 -c "import json,glob; \
		obj=json.loads(open(sorted(glob.glob('$(MOCK_FIXTURES)/session-*.jsonl'))[0]).readline()); \
		open('/tmp/fixbody.json','w').write(json.dumps(obj['match']['body_json_equals']))"
	@test -f /tmp/fixbody-parallel.json || python3 -c "import json; \
		obj=json.loads(open('$(MOCK_FIXTURES)/session-1779163989-65437-1.jsonl').readlines()[8]); \
		open('/tmp/fixbody-parallel.json','w').write(json.dumps(obj['match']['body_json_equals']))"
	@pgrep -f 'spec-mock-openai.*-addr.*5180' >/dev/null || \
		( $(MOCK_BIN) -addr ":5180" \
			-spec $(SPEC_MOCK_DIR)/spec/openapi.yaml \
			-fixtures-dir $(MOCK_FIXTURES) >/tmp/spec-mock-openai.log 2>&1 & \
		  sleep 2 && echo "mock started on :5180 (log: /tmp/spec-mock-openai.log)" )
	docker compose -f $(COMPOSE_TEST) up -d --wait
	RELAY_MOCK_BASE_URL='$(RELAY_MOCK_BASE_URL)' RELAY_TEST_PG_DSN='$(TEST_PG_DSN)' $(GO_TEST) -tags=integration -race -run TestMockReplay -v ./integration/ ; \
		status=$$?; \
		docker compose -f $(COMPOSE_TEST) down -v; \
		exit $$status
