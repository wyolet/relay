# Reviewing Relay

What to look at first in this codebase, taken from the bugs it really had. The rules themselves are in `CLAUDE.md`; this file says where they break and how to show it.

## Order

1. Read the pull request's description, then the whole diff once.
2. Find the changed paths in the table below and check what their row names.
3. Follow a changed value to its other end: a request field to the upstream body, a usage number to the stored cost, a new column to every store that writes it.
4. Reproduce what you suspect. A finding without a run is dropped.

Spend the time where a mistake costs most: charges, access, lost data, then a broken stream. Layout and wording come last.

## Where bugs happen

| Changed | Check |
|---|---|
| `sdk/adapters/`, `sdk/v1/` | Both directions and both modes, streamed and buffered. A field one side cannot express is sent, carried or marked, never lost. Usage is read from the first and the last frame. An unknown finish reason, a refusal and a filter reach the client. A request in the upstream's own shape leaves byte for byte as it came. |
| `app/pipeline/`, `app/proxy/`, `app/httpapi/inference/` | The body is closed and accounting runs exactly once on every way out: success, refusal, translation error, client gone. No second key or host after the first byte. A provider's work is charged even when delivery failed. |
| `app/plan/`, `app/keypool/` | A disabled host, key or binding is never picked. An unreachable host does not break a key; a 401 or 403 does. The refusal names the real reason. |
| `pkg/ratelimit/`, settlement, pricing | What is reserved is settled or refunded once, also on cancel. A part of the tokens is not charged twice. Unpriced is not zero. |
| `app/httpapi/control/`, `app/authz/`, `app/refcheck/` | Every handler asks the authorizer. A caller sees, links and changes only rows it may reach: try it as a second user, not only as the admin. Secrets never appear in an answer, an error or a log. |
| `app/catalog/`, `app/apply/`, `app/seed/` | A change reaches every pod by notification. An older or repeated event does not undo a newer row. A prune deletes no row that something still uses. |
| `migrations/postgres/` | Up works on a database with real rows, down keeps what it can. A relay one version behind still runs during an upgrade. |
| `pkg/usage/`, `pkg/payload/` | Every store has the new field, with a default. A missing value is told apart from zero. A full queue drops and counts, and never blocks a request. |
| Anything with a goroutine, a queue or a timer | It ends at shutdown, and closing it while another writes is safe. |
| `.github/`, `scripts/`, `chart/` | `.claude/ci.md` still says what happens. |

## How to show it

- One package: `go test ./app/pipeline -run TestName -count=1`; in `sdk/`, `auth/` or `secret/`, run it from that folder.
- A race: add `-race` to that one package.
- Allocations on the request path: `go test -run '^$' -bench <Name> -benchmem ./<package>`, on the branch and on its base.
- Behavior through the API: your own relay on a spare port with its own database and a stub upstream. Never the relay that is already running, and never a real provider key.
- The whole suite already ran in CI. Do not run it again.

## Not a finding

- What `gofmt`, `golangci-lint` or `make lint-rules` reports: CI fails on it already.
- A vendor name in catalog data, an error message, a URL path or a test fixture.
- A drop marked with `// canonical: <field> dropped — <why>`, unless the reason is wrong.
- An integration test that the pull request says has not run yet: it runs with the finished epic.
- "Consider refactoring", a guard for a state the product cannot reach, or a missing feature that the description leaves out.
