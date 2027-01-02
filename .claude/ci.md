# Branches, CI and releases

How changes move from a branch to a published release, and what CI runs at each step.

## Branches

| Branch | Holds | Changes arrive by |
|---|---|---|
| `dev` | the work for the next release | squash-merged PRs |
| `main` | released code; every `vX.Y.Z` tag points here | a merge commit from `dev`, or a hotfix PR |

Branch off `dev` and open the PR against `dev`. Keep branches short-lived: a PR doesn't have to be up to date with `dev` to merge, so rebase only when GitHub reports a conflict.

`dev` → `main` is always a **merge commit**, never a squash. A squash gives `main` a commit `dev` doesn't have, and every later release conflicts on it.

## CI tiers

Two workflows, so a run lists only the jobs its tier has: `.github/workflows/ci-dev.yml` (`CI dev`) runs the light tier on PRs into any branch other than `main`; `.github/workflows/ci.yml` (`CI`) runs the full tier on everything else.

| Event | Runs |
|---|---|
| PR into `dev` (or any branch other than `main`) that changes more than [documentation](#documentation) | one `dev` job: gofmt, golangci-lint, the codebase-rule checks, the build, unit tests without `-race` |
| … from any branch but `ticket/**`, `epic/**` and `batch/**` (theirs run in the full tier, an epic's and a batch's at the [gate](#reviews-and-the-gate)) that touches `migrations/`, `internal/storage/`, `pkg/kv/` or a kv consumer with store tests, `app/pipeline/`, the ClickHouse sinks or `integration/` | the above, plus the integration tests the change can reach |
| … that touches `chart/` or `versions.env` | the above, plus `helm lint` or the boot smoke (`versions.env` also runs the `dev` job, so a pin is unit-tested before the full run) |
| PR into `main` that changes more than documentation, push to `main`, full run on `dev` | everything: unit tests under `-race` with coverage, Postgres/Dragonfly and ClickHouse integration tests, fuzzing, the allocation gate, govulncheck, trivy, CodeQL |
| weekly schedule on `main` | the security scans |

The `dev` job runs its parts in parallel through `scripts/ci-dev.sh`, each part in its own log group, with a summary table at the end; it fails when any part fails. Its integration part runs only the integration-tagged packages (`scripts/integration-pkgs.sh`) whose test binary depends on a changed package, without coverage. A change to migrations, module files, the Makefile, `build.env`, `ci-dev.yml` or those scripts runs all of them. The unit tests are a separate part, so integration doesn't rerun them. Locally: `scripts/ci-dev.sh lint test integration` (integration and ClickHouse need `RELAY_TEST_PG_DSN`, `RELAY_TEST_REDIS_ADDR` and `RELAY_TEST_CH_DSN`; `CHANGED_FROM=<commit>` limits integration to what changed since it).

Where these jobs run: [Runners](#runners).

The `changes` job in each workflow decides which of its jobs a run needs. Jobs are gated with `if:` rather than workflow-level `paths`, so every required check reports on every PR; skipped jobs report as passed, so `changes` itself must stay a required check: if it fails, everything behind it is skipped. Both workflows keep the job names the rulesets require (`changes`, `dev`, `boot` in `ci-dev.yml`; the `main` list in `ci.yml`).

Every job of these two workflows and of the [review and gate workflows](#reviews-and-the-gate) has a time limit. A job that runs out of time does not let the next stage start.

A newer push to a PR cancels that PR's run in progress, and so does merging or closing it. Pushes to `main`, full runs on `dev` and release runs are never cancelled.

Locally, `make check` runs gofmt, the codebase-rule checks, golangci-lint, the unit tests and `helm lint`; `make test-changed` limits the build, the lint and the unit tests to what the branch changed; `make vulncheck` runs govulncheck. The ClickHouse tests run locally with `make test-clickhouse-run` against the server `RELAY_TEST_CH_DSN` names.

### Runners

Every job's `runs-on` follows the `CI_POOL` repository variable. Set to `cluster`, all of them run on self-hosted pools; unset, all of them run on GitHub-hosted runners, with service containers for the databases. That is also the way back when the cluster is down:

```sh
gh variable delete CI_POOL              # to GitHub-hosted runners
gh variable set CI_POOL --body cluster  # to the cluster
```

The variable is read when a run starts. Cancel a run that waits for a runner and re-run it after the change.

| Pool | Jobs |
|---|---|
| `ci-small` | those that decide, dispatch, record or notify: `changes`, `plan`, `stop-gate`, `reset`, `dispatch`, `record`, `verify`, `notify`, and the fixer's `guard` |
| `relay-ci` | the full tier without a database, and the release's `guard` |
| `relay-ci-integration` | `integration`, `clickhouse`, `boot`, the fixer's `fix`, and `dev` when it doesn't run on the warm pool |
| `relay-ci-warm` | `dev` on PRs into `dev` |
| `relay-ci-review` | the reviewers and `spec` |
| `ci-build` | a release run on a branch |
| `relay-release` | release runs on a `v*` tag |

`relay-ci-integration`, `relay-ci-warm` and `relay-ci-review` run Postgres, Dragonfly and ClickHouse as pod sidecars, on the addresses and with the credentials of the service containers.

`relay-ci-warm` shares a node-local Go and lint cache between its pods. The `dev` job uses it only while the repository variable `CI_WARM_POOL` is `on`. Set that to anything else to move to the cold `relay-ci-integration`, for instance when the warm pool's node is down. The warm pool's job hook admits only PRs into `dev`, and the full tier never uses its cache.

The jobs of a PR from a fork always go to GitHub-hosted runners, and none starts before a maintainer approves the run. A fork's PR can change `runs-on` in its own copy of the workflows, so read its changes under `.github/` before approving. The pools' job hook refuses such a job too.

The pools have no Docker daemon and reach only an allow-list of hosts. A job that needs another host fails with a connection reset. `scripts/workflows_test.go` fails on a job that ignores `CI_POOL`.

### Documentation

Documentation is the `docs/` folder, whatever a file's ending. Every other file is code, also an `*.md` file elsewhere: it runs the checks and the reviewer. `scripts/docs-only.sh` answers for two commits whether only documentation changed between them; the paths are listed there and in the `go` filter of the two `changes` jobs.

- A PR that changes only documentation runs nothing beyond `changes`: no reviewer, and no spec check when an epic or a batch leaves draft.
- A push keeps the result of the PR's last commit that passed when only documentation changed since: the other checks are skipped, which counts as passed, and no reviewer starts. That commit is the one of the newest finished run of the same workflow. When that run failed, or the PR got another base after it, everything runs.
- The bug-reviewer's approval of an epic or a batch stands when only documentation changed since the approved commit. The push still cancels a gate that runs.
- One other file among those changes makes all of them code.

Re-running all jobs of a run runs the checks and the reviewer that a kept result left out.

A test that reads documentation, such as `scripts/session_docs_test.go`, first runs in the full run on `dev` after such a change, so `dev` can turn red then.

## Reviews and the gate

Reviewers are agents of the shared `ci` plugin. They run with Postgres, Dragonfly and ClickHouse beside them so a finding can be reproduced, and post on the pull request as the [review app](#the-two-apps). Each one's whole report is its run's summary.

| Event | Runs |
|---|---|
| PR from `ticket/**` into any branch but `main` and `batch/**`, on opening and each push of more than [documentation](#documentation) | the light tier, then the bug-reviewer |
| PR from `ticket/**` into `batch/**`, on the same events | the light tier; then the bug-reviewer only when the PR [is large or asks for it](#tickets-into-a-batch) |
| PR from `fix/**` into `main`, on opening and each push of more than documentation | the full tier, then the bug-reviewer |
| PR from `epic/**` leaving draft | `gate.yml`: the full tier, then the spec check, then the bug, test, performance and cleanup reviewers side by side |
| PR from `batch/**` leaving draft | `gate.yml`: the full tier, then the bug, test and cleanup reviewers side by side |
| The label `recheck` on such a PR, once it left draft | `gate.yml` on the newest commit: [what is still due](#running-the-gate-again) |
| A push to an epic's or a batch's PR | `approval.yml`: a gate still running is cancelled, and the bug-reviewer's earlier approval is dismissed unless only documentation changed since |

The label `skip-ai-review`, which a maintainer decides to set, keeps the reviewers and the spec check off a pull request, however their run starts; every other check runs as usual, and after taking it off, re-running all jobs brings them back.

Each stage starts only after the one before it passed. The spec check reads the ClickUp Doc on the `Spec:` line of the epic's pull request description. The gate's full tier reports as `check / <job>`, beside the PR's own checks.

### Tickets into a batch

A batch is reviewed as a whole at its gate, so a ticket into it gets no reviewer of its own. `scripts/review-due.sh` makes two exceptions, and the bug-reviewer runs after the light tier when the PR

- changes more than 1,000 lines against its base, added and deleted lines together, or
- has the label `review`.

Both are read when a run starts. Adding the label starts none: set it when opening the PR, or re-run all jobs of the newest `CI dev` run after adding it.

### Running the gate again

A push starts no gate. When the findings are fixed and answered, add the label `recheck`:

```sh
gh pr edit <n> --add-label recheck
```

The run belongs to the pull request, so its jobs are among the pull request's checks. `scripts/gate-plan.sh` chooses what runs from the reports the reviewers already posted there:

| Reports on the PR | Runs |
|---|---|
| the bug-reviewer's, also when dismissed | the full tier, then the bug-reviewer and each reviewer that has not reported |
| not the bug-reviewer's, for instance because the full tier or the spec check failed | the full tier, an epic's spec check, then the bug-reviewer and each reviewer that has not reported |

The reviewers are those of the branch on leaving draft. One whose job failed posted no report, so it runs in the next round; one that reported does not run again, except the bug-reviewer.

The run takes the label off when it starts, so adding it again starts the next round and cancels one still running. On a draft, a fork's PR or any other branch the label starts nothing and stays on: take it off before adding it again. GitHub starts no run for a PR that conflicts with its base.

A spec check that passed stands: later rounds skip it, also when the spec changes.

Start the gate by hand only for another choice of stages. `-f spec=true` checks an epic again after a pass, for a spec that changed since. `-f spec=false` leaves the check out, for a spec that holds something private:

```sh
gh workflow run gate.yml --ref epic/<slug> -f pr=<n> -f spec=false
```

`--ref` is the pull request's own branch; the gate fails on any other. `-f reviewers='["bug-reviewer"]'` names the reviewers; without it the usual ones for the branch run. Such a run is not among the pull request's checks, and GitHub accepts it only for a workflow that `main` has.

The jobs that hold secrets run only for branches of this repository. A pull request from a fork gets the light or the full tier and no review, and the gate refuses its number when started by hand.

Configuration, set by the repository's owner:

| Name | Kind | Holds |
|---|---|---|
| `CI_PLUGIN_KEY` | secret | a read-only deploy key of the plugin's repository |
| `ANTHROPIC_BASE_URL` | variable | relay's Anthropic-shape base URL |
| `RELAY_API_KEY` | secret | the relay key the reviewers use |
| `CLAUDE_CODE_OAUTH_TOKEN` | secret, optional | a Claude Code token for the review jobs |
| `CLAUDE_CODE_OAUTH_TOKEN_EXPIRES` | variable, optional | the day it ends, as `YYYY-MM-DD`; with fewer than 30 days left the jobs warn |
| `CLICKUP_TOKEN` | secret | a token that can read the spec's Doc; the spec check only |
| `REVIEW_APP_ID` | variable | the review app's ID |
| `REVIEW_APP_KEY` | secret | the review app's private key |

A job that misses a setting that isn't optional fails and names it.

The plugin's repository is private and the logs are public, so the workflows take its name from no variable: a step prints its inputs before it can mask them. `scripts/mask-plugin-repository.sh` asks GitHub which repository `CI_PLUGIN_KEY` belongs to, masks the owner and the name, and hands both to the checkout.

### The two apps

- The review app posts the reviews and the spec check's report, and dismisses an approval when an epic or a batch gets new code; it may write contents and pull requests, and nothing else.
- The [CI app](#ci-app) starts the full run on `dev`, keeps the release pull request and opens the fixer's pull requests.

Earlier reports are found by their heading and by being a bot's, never by the app's name, so a review posted by another app still counts and its approval is still dismissed.

## Full run on `dev`

`.github/workflows/full.yml` starts the full CI on `dev`'s HEAD after every push to `dev`, unless that commit already had a full run (green or red). It waits two minutes first, and a newer push cancels the waiting dispatcher, so a burst of merges starts one run, on the newest HEAD; a full run already started is never cancelled. Every three hours the schedule does the same as a backstop: GitHub drops or delays cron slots, and a push made with a workflow's own token starts no workflows. A green run moves the `ci-full-passed` tag to it and fast-forwards `release/next` there (see [Releasing](#releasing)). Both depend on the [CI app](#ci-app): a run is recorded only when it was dispatched with the app's token.

The `push` trigger runs `dev`'s copy of `full.yml`, while `schedule` and `workflow_run` run `main`'s. A change to the dispatcher's push handling therefore takes effect as soon as it lands on `dev`; the schedule and the `record` job change only when `main` next gets `dev`.

### CI app

GitHub fires no `workflow_run` event for a run started with a workflow's `GITHUB_TOKEN`, and starts no workflows for a pull request opened or pushed with it. So the actions whose follow-ups matter use an installation token of a GitHub App (Actions, Contents, Pull requests and Issues read and write, installed on this repository only), minted per job with only the permissions that job needs:

- `full.yml` dispatches `ci.yml` with it, so the finished run triggers `full.yml`'s `record` job.
- `scripts/release-pr.sh` moves `release/next` and creates or edits the release PR with it, so the PR's checks report without a manual "approve and run".
- the fixer's `gh` calls use it, so a fix PR gets `ci-dev.yml`'s checks on its own.

The `ci-full-passed` tag, the `fix-dev.yml` dispatch and the fixer's `git push` keep the workflow token: a dispatch starts its run with either token, and nothing reacts to the tag, the fixer's run finishing, or the push. Configuration: the `RELAY_CI_APP_ID` variable (the app's ID or client ID) and the `RELAY_CI_APP_KEY` secret (its private key). Without them every step falls back to the workflow token with a warning, and none of the follow-ups above fire.

To run the full tier now, on any branch:

```sh
gh workflow run ci.yml --ref dev
```

## When the full run on `dev` fails

The summary of the `full.yml` run that follows the failure lists the commits since `ci-full-passed`. Each one is a single squash-merged PR.

1. Bisect them with the failing test only: `git bisect start <bad> ci-full-passed`, then `git bisect run go test ./<pkg> -run <Test>`.
2. Fix forward with a PR into `dev` that names the culprit commit, or `git revert` that commit when the fix isn't obvious and send the change back to its author.
3. The next full run checks the result.

A fix must not loosen a test to make it pass. If a test changes, the PR says why the test was wrong.

### The fixer

A red full run on `dev` also starts `.github/workflows/fix-dev.yml`, once per failing commit. Claude, reached through relay, reproduces the failure with the failing test only, bisects the range, and takes exactly one outcome:

- a small fix or a `git revert` of the culprit, as a PR into `dev` labelled `dev-fix` that names the culprit and the root cause. Before pushing it reruns the failing test or check and builds and vets the packages it touched; the full suite is left to the PR's CI. The PR is opened with the [CI app](#ci-app)'s token, so `ci-dev.yml` runs on it; as a fallback for when the app isn't configured, the fixer also dispatches both workflows on its branch: `ci.yml` tests the fix, and `ci-dev.yml`, with every part on, reports the checks `dev` requires. `ci-dev.yml` is dispatched by id, since a workflow not yet on `main` can't be dispatched by name.
- an issue labelled `needs-decision` with the failure, the culprit, the root cause and the options, when the fix isn't small or needs a design decision. Nothing else.

It never merges. A failure on a commit that came from a `dev-fix` PR is not retried; the guard opens a `needs-decision` issue for a human instead. A run is skipped when `fix/dev-<sha>`, an open `dev-fix` PR or an open `needs-decision` issue already names the commit. Its tokens have contents, pull-request and issue write and at most `actions` read: no `actions` write and no `workflows` permission, so it can neither start runs nor change `.github/workflows/`.

Claude Code runs as a plain `claude -p` at a pinned version (`CLAUDE_CODE_VERSION` in the workflow), started by `scripts/fixer-claude.sh`: only the Bash, Read and Edit tools, no MCP servers, hooks or plugins, no settings or `AGENTS.md` picked up from the checked-out branch, and one model for every call. Bash is unrestricted, since the job runs on a throwaway runner and the token's scope is the boundary; the few denies (merging, starting workflows, force pushes, edits of `AGENTS.md` and under `.github/`, `.claude/` and `.agents/`) encode policy. Limits: 30 minutes, 80 turns, $5 per run, 16000 output tokens per request. With `CI_POOL=cluster` the fix job runs on the `relay-ci-integration` pool: Postgres, Dragonfly and ClickHouse come from the pod's sidecars, Node and `gh` are installed by the job, and the CI egress proxy has to allow the relay host in `DEV_FIXER_BASE_URL` and `api.telegram.org`.

When Claude ends with an error or without a result, the `Claude` step fails and the reason, with keys and tokens removed, goes only into the notification. The log, the run summary and the outcome say that the fixer could not run and that the reason is in the notification, or that no notification is configured; `Report the run` then prints that line instead of the transcript. The `fix` job sends this notification itself, through `scripts/fixer-notify.sh`. The `notify` job runs the same script at the end of every run: it writes the outcome to the run summary, and sends it to Telegram when that is configured and the `fix` job sent nothing.

Configuration, set by the repository's owner:

| Name | Kind | Holds |
|---|---|---|
| `DEV_FIXER_BASE_URL` | variable | relay's Anthropic-shape base URL |
| `DEV_FIXER_RELAY_KEY` | secret | a relay key dedicated to the fixer, on a policy with a tight token rate limit |
| `CLAUDE_CODE_OAUTH_TOKEN` | secret, optional | the Claude Code token the [review jobs](#reviews-and-the-gate) use too |
| `DEV_FIXER_MODEL` | variable, optional | the model, `claude-sonnet-5-5` by default |
| `DEV_FIXER_MAX_OUTPUT_TOKENS` | variable, optional | the output tokens per request, 16000 by default |
| `RELAY_CI_APP_ID`, `RELAY_CI_APP_KEY` | variable, secret, optional | the [CI app](#ci-app) that opens the pull request |
| `RELEASE_TELEGRAM_TOKEN`, `RELEASE_TELEGRAM_CHAT` | secret, variable, optional | where the outcome is sent, set at repository level |

Without the token, Claude Code signs in to relay with the key, in `--bare` mode. With it, Claude Code signs in with the token, relay passes the token on, and the key, still required, only names the caller. Bare mode never reads the token, so that run uses `--safe-mode`, with the same limits. A run without `DEV_FIXER_RELAY_KEY` or `DEV_FIXER_BASE_URL` reports which one is missing and stops.

`full.yml` dispatches it on `dev` (`--ref dev`), so it runs in dev's context. A workflow file that isn't on `main` can't be dispatched by name; to try a change on another branch, register it there once (a push run whose jobs skip), then dispatch by id: `gh api -X POST repos/{owner}/{repo}/actions/workflows/<id>/dispatches -f ref=<branch> -f 'inputs[sha]=…' -f 'inputs[run_id]=…' -f 'inputs[base]=<branch>'`.

## Releasing

`release/next` follows the last `dev` commit whose full run passed, and one PR `release/next` → `main` stays open while that commit has something `main` lacks. After each green full run, `scripts/release-pr.sh` (from `full.yml`) fast-forwards the branch and rewrites that PR's description: the commits since the latest release grouped as draft release notes, a link to the green run, and a checklist of what needs coordinating (a `versions.env` change, new migrations, control API code changes that may need a UI release). The PR runs no CI of its own: its head already has a green full run, and the required checks match by commit. Nothing merges or tags automatically. `DRY_RUN=1 scripts/release-pr.sh <sha> <run-url>` prints the description without touching anything.

1. Work through the checklist in the release PR.
2. Merge it with a merge commit. That creates a new commit on `main`.
3. Check that `dev` and `release/next` still exist (`git ls-remote origin dev release/next`). An admin merge bypasses the bypassable rulesets, and the repository deletes merged head branches; the no-bypass ruleset below is what keeps them.
4. Wait for CI on that push to `main` to go green.
5. Tag: `make release` (patch), `make release-minor` or `make release-major`. The target checks that CI passed for `origin/main`'s HEAD, then tags and pushes.

Releasing without waiting for the next green run means opening a PR from `dev` into `main` by hand; it runs the full tier itself.

The tag starts `.github/workflows/release.yml`. It doesn't re-run the tests: it refuses to publish unless CI passed for the push of the tagged commit to `main`. It builds the images (`wyolet/relay:<version>`, `:latest` lean, `:standalone` all-in-one, and `wyolet/catalog-server:<version>`), fails on fixable HIGH/CRITICAL vulnerabilities, pushes them to Docker Hub and GHCR (catalog-server to GHCR only) with signed provenance and SBOM attestations, publishes the Helm chart to `oci://ghcr.io/wyolet/charts/relay` (chart version = image version), and creates the GitHub release with the SBOMs attached. [`SECURITY.md`](../SECURITY.md) shows how to verify the attestations.

To exercise the pipeline without publishing: `gh workflow run release.yml --ref <branch>` (`dry_run` defaults to true). With `CI_POOL=cluster` a run on a branch builds on `ci-build`: the release pool admits only `v*` tag refs.

## Hotfixes

A hotfix is a PR into `main`, released like any other `main` commit. Afterwards, merge `main` back into `dev` with a PR, also as a merge commit.

## Pinned UI and catalog

`versions.env` pins the admin UI and the catalog the image bundles.

- `make ui-pin UI_VERSION=vX.Y.Z` downloads the relay-ui release tarball, verifies its signed attestation with `gh attestation verify`, and writes the version and the tarball's sha256. The image build, `make ui-fetch` and the boot smoke refuse a tarball that doesn't match the hash; a bare `docker build` needs both `UI_VERSION` and `UI_SHA256` as build args. `make image-assets-check` shows the check failing on a wrong or empty hash.
- `make catalog-pin CATALOG_VERSION=vX.Y.Z` downloads the relay-catalog release's data tarball, verifies its signed attestation and its published `.sha256`, and writes the version and the tarball's sha256. The image build and the boot smoke refuse a tarball that doesn't match `CATALOG_SHA256`; a bare `docker build` needs both `CATALOG_REF` and `CATALOG_SHA256` as build args. Only release tags from v0.1.15 publish a data tarball. It then runs `make wire-bodies`, which records the request body of every binding of the new release in `sdk/wirerules/testdata`; commit both, since the unit tests fail while the recording holds another release's bindings.
- Base images in the `Dockerfile` are pinned as `tag@sha256:digest`; Renovate updates the digests and opens its PRs against `dev`.

## Branch rules

| | `dev` | `main` |
|---|---|---|
| Force push | blocked | blocked |
| Changes by | PR only | PR only |
| Merge methods | squash, merge commit | merge commit, squash |
| Required checks | `changes`, `dev`, `boot` | `changes`, `lint`, `test`, `integration`, `clickhouse`, `chart`, `boot`, `fuzz`, `bench`, `govulncheck`, `trivy`, `coverage` |
| Branch must be up to date | no | no |

These come from the `dev` and `main` rulesets, which admins can bypass. An admin merge therefore skips them, including their deletion block.

Deletion and force pushes of `dev`, `main` and `release/next` are blocked by the `long-lived-branches` ruleset, which has no bypass actors. Without it, the repository's automatic deletion of merged head branches removes `dev` when an admin merges the release PR. Removing that protection takes editing the ruleset itself.

`release/next` gets no PR-only rule: `full.yml` moves it with a direct, fast-forward-only ref update, which such a rule would reject.

Release tags (`v*.*.*`, and the module tags `sdk/`, `auth/`, `jobq/` and `secret/` + `v*.*.*`) are covered by the `release-tags` ruleset, which has no bypass actors. A tag can be created but never moved or deleted, so a published version always names the commit it was built from. A bad release gets a new patch version. `ci-full-passed` is not covered, because it has to move.
