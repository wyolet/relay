# Translation between wire shapes

Each vendor's shape is translated to canonical and back. What one client expects is handled the same way: at the edge.

## Blocks

- **The change sits in one place.** What one vendor or client does stays in its own folder. When canonical has to change for it, that is a change of the protocol.
- **Both directions and both modes.** Request and response, streamed and whole, carry the same meaning. A change to one shows what happens to the others.
- **Nothing is guessed.** A value that is missing, unknown or new is passed on as that, and not turned into a likely one.
- **Recorded traffic changes only on purpose.** Each changed recording is explained in the description, and a new case has a recording.

## Noted

- A workaround for one model or version is named for it, kept in one place, and says when it can go.
