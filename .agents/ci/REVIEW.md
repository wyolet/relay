# Reviewing Relay

What every reviewer here reads, on a ticket and on an epic. The general points come first, then the pages for what the change touches.

## On every change

All of these block, except those marked as noted. On a ticket, ask them of the changed lines. On an epic, ask them of the whole: each ticket can be fine and their sum not.

- **Does it keep what always holds?** The numbered rules in `AGENTS.md`.
- **Is it in the right place?** `.claude/architecture.md` says what each part holds. Name the better place when there is one.
- **Is it needed?** (noted) The smallest change that does the job. What exists is extended, and nothing is built for later.
- **Is there one way?** The old way goes together with its tests, settings and docs.
- **Is the cause fixed?** Where it starts, not around it with a flag or a special case.
- **Does it do only what it says?** An effect that neither the name nor the docs tell is a finding.
- **Can it be read?** (noted) The code can be followed without the description.

## Pages by what it touches

A script matches the change to this table. Read the pages of the rows that match, as they stand on the base.

| The change touches | Read |
|---|---|
| Go code: `*.go` | `.agents/ci/go.md`, `.agents/ci/structure.md` |
| tests: `*_test.go`, `integration/` | `.agents/ci/tests.md` |
| the request path: `app/pipeline/`, `app/proxy/`, `app/httpapi/inference/`, `app/transport/`, `app/keypool/`, `app/limits/`, `app/settle/`, `app/adapter/`, `pkg/lifecycle/`, `pkg/ratelimit/` | `.agents/ci/request-path.md` |
| the engine: `pkg/engine/`, `app/plan/`, `app/accountsync/`, `app/refcheck/`, `app/pool/`, `app/account/`, `app/share/`, `pkg/catalogkind/policy/` | `.agents/ci/engine.md` |
| the canonical protocol: `sdk/v1/`, `docs/reference/inference-api.mdx` | `.agents/ci/canonical.md` |
| translation: `sdk/adapters/`, `sdk/polyfill/`, `internal/adapterspecs/`, `pkg/clientprofile/` | `.agents/ci/translation.md` |
| configuration: `app/catalog/`, `app/apply/`, `app/seed/`, `app/manifest/`, `app/overlay/`, `app/settings/`, `app/catalogserver/`, `app/catalogvalidate/`, `app/catalogprune/`, `pkg/catalogkind/`, `config/`, `internal/config/` | `.agents/ci/configuration.md` |
| what others build on: `sdk/`, `auth/`, `secret/`, `schemas/` | `.agents/ci/public.md` |
| who may do what: `app/httpapi/control/`, `app/authz/`, `app/session/`, `app/actor/`, `app/role/`, `app/rolebinding/`, `app/group/`, `app/revocation/`, `app/pseudo/`, `app/audit/`, `internal/identity/`, `auth/` | `.agents/ci/auth.md` |
| secrets: `app/secret/`, `app/hostkey/`, `app/key/`, `pkg/crypto/`, `pkg/secret/`, `secret/` | `.agents/ci/secrets.md` |
| counting and charging: `app/limits/`, `app/settle/`, `app/budget/`, `app/usagelog/`, `app/otlpreceiver/`, `app/tokencount/`, `pkg/ratelimit/`, `pkg/catalogkind/pricing/`, `pkg/catalogkind/ratelimit/` | `.agents/ci/charging.md` |
| stored and shared data: `migrations/`, `internal/storage/`, `app/catalogstore/`, `pkg/usage/`, `pkg/payload/`, `pkg/kv/`, `pkg/wal/`, `pkg/coord/` | `.agents/ci/storage.md` |
| CI, scripts and packaging: `.github/`, `scripts/`, `chart/`, `Makefile` | `.agents/ci/ci.md` |
| an epic or a batch | `.agents/ci/epic.md` |

## How to show it

- One package: `go test -race -count=1 -run <Test> ./<package>`; in `sdk/`, `auth/` or `secret/`, from that folder.
- Allocations on the request path: `go test -run '^$' -bench <Name> -benchmem ./<package>`, on the branch and on its base.
- The running product: your own relay on a spare port, with its own database and a stub upstream.

## Not a finding

- A vendor name in catalog data, an error message, a URL path or a test fixture.
- A drop marked `// canonical: <field> dropped — <why>`, unless the reason is wrong.
