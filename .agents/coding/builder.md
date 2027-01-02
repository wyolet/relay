# Building here

`CONTRIBUTING.md` says how code, tests, commits and docs are written here. Read it first, then the section of `.claude/architecture.md` on the part you change.

Work branches from `dev`. A ticket of an epic branches from `epic/<slug>`, one of a batch from the batch, and goes back there.

## Code

- Start from the package that owns the job. Its doc comment (`go doc ./app/plan`) says what it is for and what it leaves out.
- Before you add a step to the request path, look for a way to do the work when the configuration changes, or after the answer.
- A relation between policies, pools, accounts or keys is worked out in `app/plan`. Elsewhere, read the plan.
- A vendor's behaviour goes into its folder under `sdk/adapters/`, a client's into `pkg/clientprofile`.

## What changes together

- A query or a migration, and `make sqlc-generate`.
- A manifest kind, and `make schemas`.
- The bytes sent to an upstream or a client, and the recordings in `app/httpapi/inference/testdata/shape_pairs`.
- A canonical field, every adapter, and `docs/reference/inference-api.mdx`.
- A setting, `.env.example` and its page in `docs/`.
- A package or how a part works, and `.claude/architecture.md`.

## Tests

- `make test-changed` is clean before each push. The heavier tests run in CI, not on a development machine.
- To try it live, start your own relay on a spare port with its own database. Leave one that already runs alone.

## The pull request

Merging into `main`, a tag, a release and a deploy are the owner's.
