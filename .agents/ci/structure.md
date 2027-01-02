# Structure

## Blocks

- **A part is handed what it needs**, through a small interface where it is used. It does not reach for the environment, a global or the whole application.

## Noted

- A file over 600 lines that this change grew is split by concern, unless it reads worse in parts.
- A new package, table, setting or dependency has its reason in the description.
- A helper is there once. Look for it before asking for a new one.
