# Configuration: catalog, local files and overlays

The same rows can come from a catalog release, a local YAML file, `apply` or the control API. Who set a value, and who wins, must never surprise an operator.

## Blocks

- **One loader.** The same document gives the same rows, whichever way it comes in.
- **What the operator set stays.** An update changes only what the operator did not. An edited row, a local row and an overlay survive it.
- **An overlay holds only what was changed.** Everything else follows the catalog, and removing the overlay gives the catalog's value back. The stored row is never the merged one.
- **The order of sources is clear**, and a change to it is written in the docs in the same pull request.
- **Nothing in use disappears.** A row that an update drops stays while something refers to it.
- **Twice is the same as once.** Loading again changes nothing, and a load that was cut off can be run again.
- **What is not understood is never silent.** In the operator's own files and `apply` it is refused, with its file and field: ignoring it could widen access. A catalog release still loads, and relay reports what it skipped.

## Noted

- A new setting has a default that changes nothing, and one place where it is read.
- The operator can see where a value came from.
