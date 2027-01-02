# CI, scripts and packaging

## Blocks

- A crash, a missing answer or a re-run never counts as passed.
- A job has only the permissions and secrets it uses, and none for a fork's code.
- What only a tag, a schedule or a label starts was run once, or its secrets and permissions were checked for that trigger.

## Noted

- A step used twice is written once. Logic is in a script with a test, not in the workflow file.
- `.claude/ci.md` says what happens now.
