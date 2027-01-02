# Contributing to Wyolet Relay

Thanks for your interest in contributing. Relay is a high-throughput,
self-hostable LLM router written in Go. This guide covers how to build,
test, and submit changes, plus the load-bearing rules every change must
obey.

## Prerequisites

- **Go 1.27+**
- **Docker** (for the integration tests and the local compose stack)
- `make` (the `Makefile` is the entry point for most workflows)

## Getting started

```bash
git clone https://github.com/wyolet/relay
cd relay
cp .env.example .env          # then set RELAY_MASTER_KEY (openssl rand -base64 32)
docker compose up             # bundled Postgres / ClickHouse / Dragonfly
```

The data plane listens on `:8080` and the control plane on `:8081`, the binary's defaults. The multi-pod dev stack under `deploy/compose/` (`make dev-compose`) differs: its nginx load balancer serves the data plane on `:5100`, and the first pod's control plane is on `:5103`. See the configuration docs in [`docs/`](docs/) (published at docs.wyolet.com) for configuration details.

## Build & test

```bash
make build                    # build the relay binary
make test-changed             # build, lint and unit-test what your branch changed
```

`make test-changed` is the check for a change: run it before you push. CI runs everything else, on the pull request and before a release ([`.claude/ci.md`](.claude/ci.md#ci-tiers)). To run one part yourself:

```bash
go test ./app/pipeline -run TestName -count=1    # one test; in sdk/, auth/ or secret/, run it from that folder
make lint-rules               # the codebase rules a script can check
make lint                     # golangci-lint over every module
make test                     # go test ./... in every module
make test-race                # the same under -race
make test-integration         # tag-gated Postgres and end-to-end tests (needs Docker)
```

The SDK's live client tests require the `live` build tag. Set `OPENAI_API_KEY` or `OLLAMA_BASE_URL` and run `go test -tags=live -count=1 -run '^TestLive_' ./sdk/client` to contact the corresponding providers. Provider charges may apply.

Go 1.27 uses the v2 JSON engine by default. The Makefile, CI and Docker builds share [build.env](build.env). Run `make bench-gate` against the matching allocation baseline.

`make lint` needs [golangci-lint](https://golangci-lint.run/) v2 on `PATH` (CI pins the version in `.github/workflows/ci.yml`); the enabled linters live in `.golangci.yml`.

`make test-changed` compares the working tree, uncommitted changes included, with the commit where the branch left `origin/dev`, and covers each changed package plus every package that depends on it, in all modules. Name another base with `make test-changed CHANGED_FROM=<commit>`. When module files, the Makefile or `build.env` changed, it covers only the packages with changed Go files and leaves the whole run to CI. Integration, ClickHouse and fuzz tests are not part of it.

`make test-integration` brings up the compose test Postgres and Dragonfly; `make
test-integration-run` runs the same tests against the servers named by
`RELAY_TEST_PG_DSN` and `RELAY_TEST_REDIS_ADDR`. Each test creates its own
database on Postgres (cloned from a migrated template) and drops it afterwards,
so the role needs `CREATEDB`. Each store test leases one of the logical
databases 1–15 on the Dragonfly server (a lease key on database 0) and flushes it
afterwards, so that server must not hold data you want to keep.
The ClickHouse sink tests run only when `RELAY_TEST_CH_DSN` names a server; test targets drop the deployment DSNs `.env` exports (`RELAY_PG_DSN`, `RELAY_CH_DSN`, `RELAY_REDIS_ADDR`, `RELAY_OTLP_ENDPOINT`), so tests never reach a deployment's databases.

`make smoke-mock` replays recorded OpenAI fixtures through relay against a local spec-mock-openai server; `RELAY_MOCK_BASE_URL` (e.g. `http://localhost:5180`) must be set or the target exits immediately with an error.

The repo is a **multi-module monorepo**: the server module (`github.com/wyolet/relay`) plus three standalone modules it depends on — the public, vendorable SDK (`github.com/wyolet/relay/sdk`), the general-purpose auth primitives (`github.com/wyolet/relay/auth`), and the secret references and encryption primitives (`github.com/wyolet/relay/secret`). A repo-root `go.work` wires them for local dev. The dependency direction is **server → module, never the reverse**: the standalone modules import nothing from the server module.

## Repository layout

- `app/`: the application: domain entities, the catalog snapshot, HTTP handlers, the pipeline.
- `pkg/`: shared server libraries (key-value store, rate limits, lifecycle, catalog kinds).
- `sdk/`: the public client library: canonical protocol, vendor adapters, catalog, client.
- `auth/`, `secret/`: standalone modules for authentication and for secrets.
- `internal/`: configuration, storage, and `adapterspecs`, the only place vendor adapters are wired in code.
- `cmd/relay/`: the server. The other folders in `cmd/` are tools.
- `docs/`: the documentation site, published at docs.wyolet.com.

[`.claude/architecture.md`](.claude/architecture.md) describes the packages, the domain model and how the parts work. Read its section on the part you change.

## Rules a change must not break

They are listed in [`AGENTS.md`](AGENTS.md#what-always-holds). `make lint-rules` checks the ones a script can check, and must pass on every commit. A vendor name in `app/` is fine in catalog data, an error message or a URL path.

## Conventions

Treat every file as public: a tracked file holds no plans, private hosts or decision history.

- **Comments** say why, never what: one to three lines, only where the code cannot show it, such as a hidden constraint, an invariant, a workaround or behavior that would surprise a reader. No history. A new package starts with a doc comment stating its intent, its scope and what is deliberately out of scope.
- **Names** are direct. A function's name says what its body does, a variable's what it holds. No abstract concepts and no marketing words: the code must read without outside context.
- **Commits and pull requests** are minimal and specific: what changed, why, and what was decided, not what the diff already shows. Reference issues and related pull requests. Technical tone, and nothing a public reader could not follow.
- **Docs** answer how to do something, or how and why it works this way; the code says what is done. Keep them short and technical, without marketing words.
- **Plans, designs and roadmaps** stay in `.tmp/`, which is gitignored. `docs/` states facts only. [`AGENTS.md`](AGENTS.md) stays short: what relay is, what always holds and where to read, no current state.
- **Configuration** goes through `.env` or the tool's own configuration, never hardcoded. Concrete hosts stay in `.env`; `.env.example` has neutral placeholders.

Prefer the simple design. Push back when a feature does not earn its complexity, take the boring choice at the edges (the router is one) and spend the effort in the pipeline. Three similar lines are better than a premature abstraction.

## Go style

- Go 1.27 or later. The server module is `github.com/wyolet/relay`; `sdk`, `auth` and `secret` are modules of their own under the root `go.work`.
- Code on the request path watches its allocations: `sync.Pool` for buffers, no needless string conversions, header maps reused. `GOMEMLIMIT` and `GOGC` are tuned as part of the deployment.
- Asynchronous work goes through a bounded channel that drops when full and counts the drops in Prometheus. No unbounded queue, and no blocking send on the request path.
- Customers reach relay over HTTP and JSON. gRPC is only for traffic between relay's own components.

## Translation between wire shapes

A request goes from the inbound shape to canonical (`sdk/v1`) to the upstream shape. Never write a translation from one vendor to another.

- **`sdk/v1` knows no vendor.** It declares its own types, the `Translator` interface and the registry. Each `sdk/adapters/<vendor>/` imports it and implements `Translator`.
- **One folder per vendor, not per wire shape.** `sdk/adapters/openai/` holds Chat Completions, Responses and Embeddings as files. A wire shape's name never appears in a folder path.
- **Translators are stateless.** A `Translator` has six methods: parse and serialize for request and response, and two stream factories. State of one stream lives in the closure a factory returns, never on the `Translator`.
- **`extensions` holds what is specific to a vendor** and has no clean counterpart, such as safety settings, on `Request` and `Response`. Do not add a top-level canonical field for it. Prompt caching is the exception, because its intent is the same across vendors: `Request.CacheConfig` and the per-item `ItemCacheConfig`. No vendor's cache vocabulary reaches canonical, and the hit rate is read from `Usage["cache_read"]`.
- **`provider_data` holds opaque blobs**, signed or encrypted by the vendor, as `json.RawMessage` on the item they belong to. They return verbatim to the same vendor and are dropped for another.
- **A refusal is a finish reason, not an item type.** Its text is a normal `message` item and the response has `finish_reason: "refusal"`. There is no `refusal_part`.
- **Nothing is dropped silently**, in either direction: rule 4 in [`AGENTS.md`](AGENTS.md#what-always-holds).
- **`app/httpapi/inference/` does not know the shapes.** Routes are mounted from the registry with `inference.MountRegistry`. A new shape is a `Spec` in `internal/adapterspecs`; tests take theirs from `adapterspecs.Specs()`.

What relay sends and answers for every pair of inbound and upstream shape is recorded in `app/httpapi/inference/testdata/shape_pairs/recorded`, one file per pair, and `TestRecordedShapePairs` fails on the first byte that differs. When a change is meant to alter those bytes, record them again and review the diff:

```sh
go test ./app/httpapi/inference -run '^TestRecordedShapePairs$' -update
```

## Hot-path discipline

The request path is performance-critical. In particular: no Postgres calls on the request path (reads come from the in-memory snapshot); token counts come from the provider response, not relay-side tokenization; usage and payload emits are async via bounded channels with drop-on-full — never block the response.

- The handler builds a `pipeline.Request` and calls `Pipeline.Run`. Do not add a middleware or plugin chain between them.
- Keep store calls few: what one request needs goes in one script or one pipelined round trip, not several.
- `app/catalogview` reads Postgres for admin endpoints. The request path never uses it.
- Relay adds milliseconds at most; the targets are in [`.claude/architecture.md`](.claude/architecture.md#performance-targets).

## Request completion

- Before execution, the inference handler records its own refusals. Once a runner accepts the request, it owns the outcome. Never run both paths for one request. Always close a returned response body, including when translation fails or a client disconnects.
- A provider can perform billable work even if delivery fails. Keep its usage and credential health separate from the error the client sees. Failover ends when response bytes start flowing.
- A stream session observes each upstream frame once, and every frame: usage can arrive in the first event as well as the last. Inline usage and durable logging consume the same result. `Registry.Finalize` invokes collectors on every call, so only the completion owner may invoke it.
- Start detached accounting work with `Registry.PostFlight`. Shutdown stops HTTP admission, cancels upgraded connections, then waits for pending work for up to five additional seconds. Settlement and logging queues close before their stores.

Run `go test -race ./pkg/lifecycle ./app/pipeline ./app/proxy ./app/httpapi/inference` after changing these boundaries. Exercise failure cases through the dispatcher and check the client response, the number of collector calls, and the final charge.

## Schema changes

A column added to the usage or payload tables (ClickHouse or Postgres) must carry a default. The sinks insert by column name, so a relay one version behind keeps writing during a rolling upgrade only if the store can fill every column it doesn't know. In ClickHouse, set an explicit `DEFAULT` when the type's zero value would read as real data, as `cost_nanos DEFAULT -1` does for "unpriced".

## Pull request workflow

- **Branch off `dev` and open the PR against `dev`.** One logical change per PR — don't pile unrelated changes onto one branch. PRs into `dev` are squash-merged. Delete the branch, locally and on the remote, once it has merged.
- **Write tests.** New behavior gets unit tests; PG/e2e changes get
  integration coverage. Keep `integration/` compiling — a red build there
  silently disables the whole integration path.
- **Run `make test-changed`** before pushing, and `gofmt` on the files you touched. Leave the full run to CI. CI on a PR into `dev` runs gofmt, golangci-lint, the codebase-rule grep checks, the build and the unit tests; see [`.claude/ci.md`](.claude/ci.md#ci-tiers).
- **Keep commits focused**, as described under [Conventions](#conventions).

## Branches, CI & releases

`dev` collects the work for the next release; `main` holds released code. Open PRs against `dev`; they're squash-merged and run lint, the build and the unit tests, plus the integration tests when they touch storage, kv, migrations or the pipeline. The full suite runs on PRs into `main`, on `main` itself, and every three hours on `dev`. A `vX.Y.Z` tag on `main` publishes the images to Docker Hub and GHCR and the Helm chart to `oci://ghcr.io/wyolet/charts/relay`.

The tiers, the scheduled run, what to do when it fails, releasing, hotfixes, the pinned UI and catalog, and the branch rules are in [`.claude/ci.md`](.claude/ci.md).

To build an image yourself, use the `Dockerfile` / `docker-bake.hcl` at the repo root (`docker buildx bake`), or `docker compose up --build`.

## Reporting bugs / requesting features

Open an issue using the templates. For security issues, **do not open a
public issue** — see [`SECURITY.md`](SECURITY.md).

## License

By contributing, you agree that your contributions will be licensed under
the project's [Apache-2.0](LICENSE) license.
