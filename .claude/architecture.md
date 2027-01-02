# Architecture

How Relay is built. Read the section for the part you work on. The rules a change must not break are in [`AGENTS.md`](../AGENTS.md#what-always-holds), how code is written is in [`CONTRIBUTING.md`](../CONTRIBUTING.md), and what operators see is in [`docs/`](../docs/). Each package's doc comment (`go doc ./app/plan`) is more detailed than its line here.

## Scope

Relay is infrastructure for reaching LLM providers with your own keys: performance, key pooling, limits and observability. It is not:

- a marketplace or a reseller of provider tokens
- a clone of another router's feature list
- a quality-aware or adaptive router: a request goes to the model it names
- a protocol clients have to adopt: the OpenAI and Anthropic shapes are accepted as they are, and the canonical shape is optional

It is written in Go because the time it adds to a request matters.

## Shape

One binary, `cmd/relay`, with two listeners. The control plane reads and writes Postgres, which holds the configuration. The data plane holds no durable state and serves requests from memory. A key-value store (Dragonfly, or process memory for a single pod) holds counters, breakers and sessions. Usage and payloads go to a sink chosen in settings.

Four Go modules are wired by `go.work`: the server at the root, `sdk/`, `auth/` and `secret/`. Dependencies go from the server to the modules, never back, and `auth/` and `sdk/` do not import `secret/`.

## Packages

### `app/`: the application

| Packages | Hold |
|---|---|
| `catalog` | the immutable in-memory `Snapshot`, boot and seeding, the NOTIFY listener, the follower of catalog releases; merges overlays at load |
| `plan`, `accountsync` | the policy ladder folded into the plans the request path reads; the caller accounts the plans call for |
| `limits` (`lua`, `hybrid`), `settle` | which counters a request must fit and the limiters that count them; batching of the writes after a response |
| `pipeline`, `proxy` | the two request flows: over a planned route with relay's keys, and transparent forwarding of the caller's own upstream credential |
| `keypool`, `hosthealth`, `orgwatch`, `lastused` | key selection and per-key circuit breakers; observed host reachability; which provider organization a key belongs to; when a key last served |
| `adapter` | the adapter framework: `Spec`, `Registry`, and one `pipeline.Adapter` implementation parameterised by URL and auth strategy |
| `httpapi/inference`, `httpapi/control`, `transport/ws` | the data plane, the control plane, and the WebSocket transport |
| `hostkey`, `key`, `account`, `pool`, `budget`, `overlay` | entities: upstream credentials, inbound keys, accounts, key pools, spend caps, user patches on catalog rows |
| `team`, `project`, `group`, `serviceaccount`, `user`, `role`, `rolebinding` | tenancy and access entities |
| `share`, `refcheck`, `pseudo` | revoking a shared account; the cross-row rules CRUD and apply share; request shapes that write several rows at once |
| `catalogstore` | the Postgres stores of the catalog kinds |
| `catalogview`, `catalogembed`, `catalogicon`, `catalogprune` | read projections for the admin API; the live catalog as an SDK document; provider icons; deletion of rows a release dropped |
| `catalogserver`, `catalogvalidate`, `cataloghook` | the catalog release server; the linter for the catalog repository; the receiver of release webhooks |
| `manifest`, `apply`, `seed` | YAML with names to rows with ids and back; plan, apply and prune; loading YAML at boot |
| `authz`, `actor`, `session`, `revocation`, `license`, `audit` | who may do what; the caller in the context; cookie sessions; revoked tokens; license gates (verified in `internal/license`); the audit log |
| `settings`, `settingswatch` | typed settings sections in Postgres; applying a changed section to a running component |
| `secret`, `secret/stored` | secret resolution and the agent that heals failed upstream keys; the sealed secret store in Postgres |
| `usagelog`, `payloadlog`, `metricslog`, `tokencount`, `otlpreceiver` | what observes requests, see [Observability](#observability) |
| `internal/*` | helpers only `app/` packages use: directory views, sink replacement, policy and binding relationships |

`catalogview` serves the admin API only. The request path never imports it.

### `pkg/`: shared server libraries

| Packages | Hold |
|---|---|
| `catalogkind/*` | the catalog kinds without storage: `provider`, `host`, `model`, `pricing`, `binding`, `policy`, `ratelimit`, with their validation, the YAML reader (`manifest`), and `embed`, `archive`, `families` |
| `meta`, `ids`, `slug`, `adapters` | identity fields, UUIDv7, unique slugs for new rows (the slug rule itself is `sdk/slug`), wire shape names |
| `engine` | keeps derived state consistent with input rows; `app/plan` runs on it |
| `kv`, `coord`, `ratelimit` | the key-value store and its backends, coordination between pods, the Lua rate limiter |
| `lifecycle` | the per-request context, hooks, stream observers and collectors |
| `usage`, `payload`, `wal`, `chttl` | the usage event and the request/response record with their sinks and readers, the write-ahead log in front of a sink, ClickHouse retention |
| `clientprofile` | which coding agent is calling, and the shapes it expects |
| `otlp` | decoding OTLP/HTTP; `genai` maps the GenAI conventions |
| `filter` | the allowlisted query engine of the list endpoints |
| `secret/oauth`, `secret/onepassword` | secret kinds only relay has; 1Password needs a cgo build |
| `crypto` | the older AES-GCM format and token claims |
| `httpmw`, `httpheader`, `connadmit`, `contentcoding`, `reqbody`, `reqid`, `sse`, `transport`, `publicaddr`, `metrics` | HTTP and transport helpers, the check of caller-supplied URLs, the Prometheus registry |

Nothing under `pkg/catalogkind/` links `app/` or `internal/`, tests included, so the catalog tools stay small. For the same reason `app/catalogserver` imports only `pkg/` and `sdk/`; `make lint-rules` checks both.

### `sdk/`, `auth/`, `secret/`: standalone modules

- **`sdk/`** is the public client library. `sdk/v1` is the canonical protocol: types, the `Translator` interface, the registry and the stream events. `sdk/adapters/{openai,anthropic,gemini}` translate vendor shapes. `sdk/client` is the client, `sdk/catalog` the embedded catalog with reference resolution and cost, `sdk/modelref` the model reference syntax, `sdk/slug` the rule that makes slugs, `sdk/catalogsource`, `sdk/modeldir` and `sdk/modelroutes` other ways to load models and routes, `sdk/usage` token and timing shapes, `sdk/telemetry` the reporter of direct calls, `sdk/oauth` OAuth flows, `sdk/polyfill` which adaptation a model or host needs, `sdk/wirerules` the rules a request is serialized under for upstreams that deviate from a shape.
- **`auth/`** is authentication and authorization with no relay vocabulary: principals, the directory of users, teams and roles with its Postgres store, RBAC, OIDC, SCIM, sessions, passwords, API keys and tokens.
- **`secret/`** holds secret references and resolvers, the sealed format (`aead`, XAES-256-GCM), key-encryption keys (`kek`), the per-scope data-key ring (`keyring`), cloud credentials (`cloud`) and fetch-only backends for AWS, GCP, Azure and Bitwarden (`backend`).

### `internal/` and `cmd/`

- `internal/adapterspecs` builds one `adapter.Spec` per wire shape. `internal/config` reads `RELAY_*`. `internal/storage` owns the Postgres pool, the migrations runner and the sqlc output. `internal/identity` holds users loaded from YAML. `internal/license` verifies the license file.
- `cmd/relay` is the server and its operator commands. `cmd/catalog-server`, `cmd/catalog-validate`, `cmd/catalog-schemas`, `cmd/auth-schemas`, `cmd/catalog-embed`, `cmd/modelsdev-import` and `cmd/icon-import` are the catalog tools. `cmd/payload-migrate` copies a JSONL payload log into ClickHouse, `cmd/relay-stats` prints usage, `cmd/api-drift` reports request parameters upstream models stopped accepting.

### Other folders

`config/` holds relay's own YAML: admission rules (`config/ratelimits/system.yaml`), settings defaults and users. `migrations/postgres/` holds SQL up and down. `schemas/` holds generated JSON Schemas, `deploy/compose/` the compose stacks, `chart/` the Helm chart, `integration/` the tests that need Postgres.

## Public catalog

Providers, hosts, models, pricing, bindings and tier policies are not in this repository. They live in `wyolet/relay-catalog`, which holds data only; its CI runs this repository's `catalog-validate` and `catalog-server`. Do not add or regenerate those files here; for an example, read that repository.

Its `data/` tree follows ownership. A provider's folder has `provider.yaml` and `models/`. A host's folder has `host.yaml`, `bindings/`, `pricing/` and `policies/`, where a policy and its rate limit can share a file. File names leave out the parent, `metadata.name` does not. The loader dispatches on each document's `kind`, so the layout is free. `apiVersion` versions the schema: a change of schema here needs a matching release there.

How the catalog reaches Postgres:

- `RELAY_CONFIG_DIR` (default `config`) is relay's own YAML.
- `RELAY_CATALOG_DIR` is a catalog tree. With `RELAY_AUTO_SEED_IF_EMPTY=1` it seeds an empty database. The images carry a tree at `/catalog` and set both.
- `RELAY_CATALOG_VERSION` pins a release. When the stored `catalog-source` marker differs, relay takes the tree from `/catalog` if its version matches, else downloads the archive, checks it against its `.sha256` and seeds. A failed download on a filled database is logged and relay starts with what it has. A binary from `make build` without a catalog directory defaults to the release it was built against; `off` disables that.
- `latest` follows the schema channel while relay runs: a check every `RELAY_CATALOG_POLL_INTERVAL`, webhooks when `RELAY_CATALOG_WEBHOOK_URL` is set, and `POST /api/catalog/sync`. One pod seeds, under a Postgres advisory lock.
- A version older than the stored one is never seeded unless `RELAY_CATALOG_ALLOW_DOWNGRADE=1`.

A re-seed skips rows an operator edited (`dirty`) and does not touch overlays, which hold only the changed fields of a model and are merged when the snapshot is loaded. Rows a release no longer ships are deleted once nothing holds them (`RELAY_CATALOG_PRUNE`). `sdk/catalog/catalog.json.gz` is a lookup file for the SDK, generated by `make catalog-embed`; relay does not seed from it.

## Domain model

```
Provider ── owns ── Model ──┐
                            ├── HostBinding (Model × Host: adapter, upstream name, pricing)
Host ────── owns ── Pricing ┘

Policy ── models it allows
      ├── Pools, in failover order ── one Host's keys: whole provider Accounts, single HostKeys
      ├── RateLimits
      └── Budgets

Account ── names one Policy
Key ── credential of a ServiceAccount or User ── runs in one Account by default (its lane)
Team ── Project ── ServiceAccount
```

- **Provider** is a model's author, **Host** a serving endpoint. A host can serve models of many providers.
- **HostBinding** is its own row, owned by neither side, so pricing and routing can refer to it. A (model, host) pair has at most one, enforced in the database and in the catalog.
- **Pricing** belongs to a host and can price several models, with tiers by context size. A binding without pricing is unpriced, which is not the same as free.
- **HostKey** is an upstream credential for one host, held in a provider account: one provider organization, whose limits its keys share.
- **Policy** holds references only. An account names at most one.
- **Account** is what a policy governs and usage is charged to: a provider account upstream, or a caller account per team, project, user, service account or membership. A shared account gives another owner a provider account's keys without holding them.
- **Pool** lists one host's keys and how one is picked.
- **Key** is an inbound API key. It is a credential of its principal, not an identity: rotating it leaves the principal and everything bound to it as they were. Only its hash is stored.
- There is no Route entity. Which hosts and keys a request can use follows from the policies.

**The policy ladder.** On the caller's side the accounts of the Team, the Project and the principal each name at most one policy; upstream, only the key's provider account does. Every rung only narrows. `app/plan` folds the ladder ahead of time, so a request reads: key hash, its plan, the route for the model, then hops (pools in failover order) with the counters each must fit.

## Identity

Every resource carries `pkg/meta` metadata:

- `id` is a UUIDv7, stamped on create, immutable, the primary key. Fields that refer to another row hold its id.
- `name` is a DNS-1123 slug, unique per kind. Left out on create, it is derived from `displayName`, with a suffix on collision. It can change, and is what URLs people read and YAML references use.
- `displayName` is free text. Nothing refers to it.
- `owner` says whose the row is, and `resourceVersion` guards an update against a concurrent one.

`pkg/catalogkind/manifest` and `app/manifest` turn names into ids on parse, and `app/manifest` ids into names on export.

## Model resolution

`sdk/modelref` parses references: `provider`, `provider/model`, `provider/model@host`, `provider@host` and `@host`. Policies use them to grant models. A caller that passes `AllowModelPrefix` also accepts a model prefix, `provider/model*`; policies do not pass it, so a grant never covers a model it does not name or leave open.

A request's model is matched against catalog names first and against the models' `spec.aliases` last: exact aliases, then patterns with one `*` after a literal prefix. An alias resolves to the model's `pointer` snapshot and the caller's string goes upstream unchanged, unless the binding's `upstreamName` applies. An alias is only a lookup key and never appears in a policy.

## Adapter dispatch

One host can serve models that speak different protocols, so the wire shape is on the binding, `HostBinding.spec.adapter`, not on the host. Its values are `openai`, `openai_responses`, `anthropic`, `vertex_anthropic`, `gemini` and `vertex_gemini`. Any OpenAI-compatible server, Ollama included, uses `openai`.

`internal/adapterspecs` builds one `Spec` per shape: inbound paths, upstream path, auth strategy, translator, token extractor. The one vendor package `sdk/adapters/openai` backs three of them (Chat Completions, Responses, Embeddings). Two specs have no upstream binding: `openai_embeddings` is an inbound path whose traffic always passes through (`BytePass`), and `canonical` is relay's own shape. `inference.MountRegistry` mounts the inbound paths from the registry. A new vendor is a new package under `sdk/adapters/` and a new spec.

When the inbound and upstream shapes match, or `IsNativePath` says the host takes the shape, bytes pass through. Otherwise the request goes from the inbound shape to canonical to the upstream shape, so no code exists for a pair of vendors.

## HTTP APIs

### Data plane

The inference listener (`RELAY_PORT`) serves `/openai/v1/chat/completions`, `/openai/v1/responses`, `/openai/v1/embeddings`, `/anthropic/v1/messages`, the canonical `/v1/generate`, the WebSocket `/v1/ws`, the same shapes under each client profile's prefix, model lists, `/otlp/v1/*`, `/healthz` and `/livez`. Proxy mode, chosen by the `X-WR-Proxy-Mode` header, forwards the caller's own upstream credential through `app/proxy`: one attempt, no key pool, but the caller's limits still apply.

### Admin API

The control listener (`RELAY_CONTROL_PORT`) serves the control API under `/api`, because the admin UI is the fallback on the same listener and its routes would collide with the CRUD paths. `/config.json` (which tells the UI the API's address), `/metrics`, the OIDC callback, SCIM and `/provider/{file}` icons stay at the root.

Every kind has the same routes, from the generic factory in `app/httpapi/control/crud.go`:

```
GET    /api/{plural}              list
GET    /api/{plural}/{ref}        read by slug or id
POST   /api/{plural}              create; the server stamps id and slug
PUT    /api/{plural}/by-id/{id}   update; the body may change the slug
DELETE /api/{plural}/by-id/{id}   delete
```

The kinds are `providers`, `hosts`, `models`, `host-bindings`, `pricings`, `policies`, `rate-limits`, `budgets`, `pools`, `accounts`, `host-keys`, `keys`, `teams`, `projects`, `service-accounts`, `groups`, `roles` and `role-bindings`. Creating a key has its own handler, because its answer carries the plaintext. Users have their own routes under `/api/users`. Beside CRUD there are sub-resources (`/api/host-keys/by-id/{id}/rotate`), read projections from `app/catalogview`, apply and export, settings, usage, logs and audit; [`docs/reference/control-api.mdx`](../docs/reference/control-api.mdx) describes them.

The layer uses huma, which skips unexported fields and does not support pointer query parameters.

A host key's value comes from an environment variable (`valueFrom.kind: env`, nothing secret in Postgres), is stored (`stored`), or is an OAuth credential relay renews (`oauth`). Stored and OAuth values are sealed under the owner scope's data key, and data keys are wrapped by `RELAY_MASTER_KEY`; `/api/secret-keys` and `relay secret` rotate them.

## Auth

| Caller | Surface | Credential |
|---|---|---|
| Browser | control API | the `relay_session` cookie: HttpOnly, SameSite=Strict, Secure unless `RELAY_COOKIE_SECURE=false` |
| Operator, CI | control API | `Authorization: Bearer $RELAY_ADMIN_TOKEN`, a break-glass credential |
| Application | inference API | a relay key, hashed and looked up in memory |
| Application | inference API | a relay-signed Ed25519 token from `POST /api/auth/token` |

Sessions (`app/session` over `auth/session`) live in the key-value store, so all pods share them. The token is replaced on login and destroyed on the server at logout. Passwords are bcrypt hashes; a plain value in old user YAML still verifies, with a deprecation warning. Users can also sign in through OIDC and be provisioned over SCIM.

The middleware puts an `actor.Actor` in the request context. Handlers read it from there, never from a cookie or header, and ask `authz.Authorizer`. `RELAY_AUTHZ=single` allows every authenticated caller; `rbac` decides by roles and role bindings, and also filters what a list shows.

## Settings

`app/settings` holds typed sections, one row each in Postgres, seeded from YAML and edited through the control API. A new section is a struct with `Validate()` that calls `Register()`. The request path reads them from memory, and `app/settingswatch` applies a change to a running component.

Whether a row can be edited or deleted is decided by `settings.Governs`:

- system and organization rows: by an admin only, except teams, groups and roles
- user, team and project rows: allowed, access permitting
- catalog rows: by the `governance:provider`, `governance:host`, `governance:model` and `governance:policy` sections, which by default allow an edit and refuse a delete; they guard against accidents, not against an operator

## Storage

Postgres holds configuration, tenancy, settings, sealed secrets and the audit log. The key-value store holds short-lived state. Usage goes to ClickHouse, Postgres, the key-value store or a file; payloads go to ClickHouse, S3 or a file.

`internal/storage` opens the pool and runs migrations. A store package takes the database handle in its constructor and is independent of the other stores. Rules for store code:

1. Outside `internal/storage` and store constructors, no signature has a `pgx`, `pgxpool` or `pgconn` type.
2. Queries are written in `internal/storage/gen/queries.sql` and compiled by `make sqlc-generate`. The `auth` module's store and the usage and payload sinks keep their own.
3. A store's exported signatures use domain types, never sqlc's.
4. `internal/storage` sees sealed bytes only. What is encrypted, and under which scope, is decided by the domain (`app/hostkey`, `app/secret/stored`), and the master key never enters it.

## Key-value store

`pkg/kv` has one `Store` interface with an in-memory and a Redis-protocol backend. Rules for its users:

1. Every key has a hash tag, `{tag}`, that names what must change together. All keys of one script or one `WithLock` share it.
2. Keys are built in the package's `keys.go`, never at the call site.
3. A package declares an interface with only the methods it uses.
4. Every key has a TTL. What must last belongs in Postgres.
5. Tests pass on both backends.
6. The package comment states the operations expected per request.

The aim is one round trip or none before the upstream call. With the default limiter (`RELAY_LIMITER=hybrid`) a pod counts in memory and syncs in the background, so most requests need none; counters near their cap are reserved in the store, as `RELAY_LIMITER=lua` does for all.

## Cluster mode

Pods stay in sync through Postgres. A write to a configuration table fires a NOTIFY; every process listens, collects notifications for a second, applies the changed rows to a copy of the snapshot and swaps it in. The same notifications feed the plans. A listener that reconnects reads everything again. `POST /api/reload` rebuilds by hand and is not needed after an API write.

This is always on: `RELAY_CLUSTER_MODE` is still accepted but changes nothing. What several pods do need is the shared key-value store (`RELAY_STATE_BACKEND=redis`); with the in-memory one each pod counts and breaks circuits on its own.

## Streaming

`app/pipeline` and `app/proxy` copy the upstream's stream to the caller and feed each event to a `lifecycle.StreamSession` when observers are registered. Most traffic has the same shape on both sides and passes through. Otherwise each event, delimited by a blank line, is translated and flushed on its own by the closures the translator's stream factories return. A response that is not a stream is kept until `Finalize` has read it.

## Key pooling

A policy's pools are tried in order, and `app/keypool` picks a key inside a pool: `prioritized` (the first healthy one, the default), `round-robin` or `least-recently-used`. `app/refcheck` checks at save time that a policy links only pools its owner may draw on, so no request uses another tenant's key unless it was shared.

Each key has a circuit breaker in the key-value store:

- 401 opens it on a growing cooldown, 403 on a shorter one.
- A 429 cools the key's whole provider account for that model, in that pod's memory, and leaves the breaker alone. Only for an account marked `groupedByRelay`, whose keys may belong to different organizations, does it open the key's breaker instead, for a `Retry-After` of more than five seconds.
- Server and network errors open it only after several within a window.
- A host that cannot be reached is the host's failure: relay dials again and leaves the key's breaker alone. `app/hosthealth` records it.
- The record is stored under the hash of the key's value, so a rotated key starts with a closed breaker and the old record expires.
- A record exists only after a failure. A success is written only when it changes one.
- Hosts without authentication have no breaker.

On a 401 the pipeline asks its `KeyAgent` (`app/secret.Agent`). While other keys remain it moves on and re-reads the secret in the background. On the last key it waits for one shared re-read and tries the same key again if the value changed. The pipeline never imports the secret packages.

Failover, over keys and then pools, ends with the first response byte. `make breakers-reset` clears the breakers of the local stack.

## Observability

A request's `lifecycle.Context` collects what the observers registered in `cmd/relay/boot_observability.go` produce: a hook reads a buffered response, a stream observer reads events, and collectors hand the results to their queues, in registration order. `Finalize` runs `Fill` unless a stream or an inline usage echo already supplied the results. Settlement comes after collection, so buffered bytes are released before a slow store call. [`CONTRIBUTING.md`](../CONTRIBUTING.md#request-completion) has the rules for closing a request.

- **Usage** (`app/usagelog`): one event per request to the sink chosen in the `usage-logging` settings. Cost is computed when the event is made, from the binding's pricing.
- **Payloads** (`app/payloadlog`): request and response bodies, when enabled, for the logs view. The file sink is for small local use: reading scans the whole file and nothing rotates it.
- **Metrics** (`app/metricslog`): Prometheus counters and histograms, listed in [`docs/reference/metrics.mdx`](../docs/reference/metrics.mdx).
- **Token calibration** (`app/tokencount`): the ratio of bytes to tokens, used to answer token counts for upstreams that have no counting endpoint.
- **OTLP receiver** (`app/otlpreceiver`): records calls clients made directly to a provider. It enforces nothing.

Relay does not export traces of its own. Its logs are structured JSON on stdout.

## Performance targets

| | p50 overhead | p99 overhead |
|---|---|---|
| Deployed: a real key-value store, Postgres and a load balancer | under 2 ms | 10 ms, at most 15 ms |
| In process: in-memory store, no network | under 100 µs | under 500 µs |

Overhead is the time relay adds, without the upstream call (`relay_overhead_seconds`). The two rows differ by network and store round trips, so say which one a number belongs to. `make bench-gate` guards allocations per operation in process; [`docs/performance/benchmarks.mdx`](../docs/performance/benchmarks.mdx) has measured numbers, and [`docs/performance/sizing.mdx`](../docs/performance/sizing.mdx) the throughput per box. Capacity grows by adding pods.
