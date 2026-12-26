# CLAUDE.md

Wyolet Relay is a high-throughput LLM router in Go: self-hosted, Kubernetes-native, with the operator's own provider keys. The repository is public, so a tracked file never holds plans, private hosts or decision history.

## Read for your work

| Work | Read |
|---|---|
| Writing code | `CONTRIBUTING.md` |
| Reviewing a ticket's pull request | `REVIEW.md`, before the diff |
| Understanding a part: packages, domain model, API, auth, key pooling | that section of `.claude/architecture.md` |
| Branches, CI, releases | `.claude/ci.md` |

## Branches and checks

- Work branches off `dev` and merges into `dev`. A ticket of an epic merges into `epic/<slug>`, which is cut from `dev`.
- A ticket runs `make test-changed`. Nothing heavier runs on a development machine.
- A finished epic runs everything once, in CI: `gh workflow run ci.yml --ref epic/<slug>`.
- Never restart a relay that is already running. Start your own on a spare port with its own database.
- Merging into `main`, a tag, a release and a deploy are the owner's.

## Rules a change must not break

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
