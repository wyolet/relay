# Go and names

## Blocks

- **A goroutine has an owner, an end and someone who waits for it**, also at shutdown.
- **An error is returned with what was being done, or logged once.** The caller is never told that something worked when it did not.
- **A lock is not held** during a call to the network, a store or a channel.

## Noted

- A function says what its body does, in a plain verb. Ask for a better name when you had to read the body to know. `handle`, `process`, `manage`, `data`, `info` and `helper` say nothing by themselves.
- One word for one thing: the words in use are in the domain model of `.claude/architecture.md`.
- Constants and types in place of loose strings and bare numbers.
