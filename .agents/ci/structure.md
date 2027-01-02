# Structure

`.claude/architecture.md` says what each part holds.

## Blocks

- **Code sits in the part that owns the job.** Name the better place when it does not.
- **A part is handed what it needs**, through a small interface where it is used. It does not reach for the environment, a global or the whole application.
- **One way to do a thing.** The old way goes in the same change, with its tests and settings.
- **A problem is fixed where it starts**, without a special case further on.

## Noted

- A file over 600 lines that this change grew is split by concern, unless it reads worse in parts.
- A new package, table, setting or dependency has its reason in the description.
- A helper is there once. Look for it before asking for a new one.
