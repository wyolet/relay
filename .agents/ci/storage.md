# Stored and shared data

Several relays run on the same stores, and during an upgrade not all are of one version.

## Blocks

- **A released migration is never edited**; a new one comes after it. It works on a database with real rows.
- **The version before this one still runs** on the changed data, for as long as an upgrade takes.
- **What belongs together is written together.** Cut off halfway, it can be run again.
- **Two relays doing it at once do no harm.** An older or repeated message never undoes a newer row.
- **Rows are chosen by id**, never by count or position.
- **A missing value stays apart from zero**, in every store that holds the field.

## Noted

- A new column, table or shared key says who reads it and when it goes.
