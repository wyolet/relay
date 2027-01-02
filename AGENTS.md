# Wyolet Relay

What this is and how it works, for everyone who works here. Instructions are in `.agents/`: to change code, read `.agents/coding/builder.md`; to review it, `.agents/ci/REVIEW.md`.

## What it is

A self-hosted gateway in front of LLM providers, written in Go, for operators with their own provider keys. Applications keep their OpenAI or Anthropic SDK and change the base URL. Relay pools the keys, applies policies, limits and budgets, and records what each request used and cost.

It resells no tokens, and it sends a request to the model it names, never to one it thinks is better.

## How it works

- One binary has two listeners. The **control plane** changes the configuration in Postgres. The **data plane** answers requests from memory.
- The **catalog** says what can be called: providers, models, hosts, and the **binding** of a model to a host. It comes from releases of another repository; an **overlay** holds what an operator changed of a model.
- **Policies** on teams, projects, callers and provider accounts say who may use what. Each step only narrows.
- The **engine** works these relations out ahead of time into a **plan** for each caller. A change rebuilds the plans it touches.
- A request reads its plan, goes through the **pipeline** to a key from a **pool**, and is counted and recorded after the answer.
- **Canonical** is relay's own protocol. Each vendor's shape is translated to it and back.

Where to read more:

- `.claude/architecture.md`: what each package holds and how each part works. Read the section on the part you work on.
- `CONTRIBUTING.md`: how code is written, built and tested.
- `.claude/ci.md`: branches, checks and releases.
- `docs/`: what operators and callers see.

## What always holds

1. `sdk/v1/` is the canonical protocol and imports no vendor adapter. Vendor adapters never import each other.
2. `sdk/`, `auth/` and `secret/` import nothing from the server. `pkg/` imports nothing from `app/` or `internal/`.
3. No vendor name decides anything in `app/`. Only `internal/adapterspecs` names vendors in code.
4. Nothing is dropped silently in translation. Send it, carry it in `provider_data` or `extensions`, or mark it `// canonical: <field> dropped — <why>`. A refusal, a filter or an unknown stop reason always reaches the client.
5. No Postgres on the request path. The catalog is read from the in-memory snapshot.
6. Usage, payloads and metrics never block a request. Their queues are bounded, drop when full and count the drops.
7. No failover after the first byte has reached the client.
8. Token counts come from the provider's response.
9. Whoever receives a `Result` closes its body, also after an error. Detached request work is registered with `Registry.PostFlight`.
10. Every control API handler asks `authz.Authorizer`. None decides by the user's identity.
11. SQL and `pgx` types stay in `internal/storage` and the store packages.
12. Every key in the key-value store has a TTL. Keys used in one script share one `{tag}`.

The repository is public: no plans, private hosts or decision history in a tracked file. Plans are in `.tmp/`, which is ignored.

## Running it

```
make build            # the binary, ./relay
docker compose up     # relay with its databases: requests on :8080, control on :8081
make test-changed     # what the branch changed, and everything that depends on it
make check            # the light checks of CI
```

`.env.example` lists every setting.
