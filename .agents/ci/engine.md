# The engine: how the rules become plans

Policies, pools, accounts, keys, teams and the catalog are one tree of relations. The engine turns the rows into ready plans, and everything else trusts them.

```mermaid
flowchart LR
  API[Control API save] --> K{Check: the same rules on the proposed rows}
  K -->|a new fault| X[Refused]
  K --> P[(Postgres)]
  Y[Catalog release, YAML, apply] --> P
  P -->|notification, or a full re-read| E
  subgraph E [Engine: rebuilds only what depends on the change]
    direction TB
    CI[Catalog with overlays] --> RP[Policy of each rung]
    RP --> KS[Key with its account's limits]
    KS --> PP[Pool]
    RP --> CP[Caller plan]
    PP --> CP
    CP --> KP[Plan behind each relay key]
  end
  E -->|published whole| Q[Request path: reads, never computes]
```

## Blocks

- **All three uses agree.** What a save allows, what a rebuild produces and what a request may do come from the same rule. The description says what changes for each.
- **The steps do not matter.** Many small changes, in any order, end in the same plans as one rebuild from the same rows. A change to a relation has a test that compares the two.
- **Everything a plan is built from is read through the engine.** A value taken from elsewhere does not rebuild the plan when it changes.
- **A rung only narrows.** No relation, missing row or default gives a caller more than each rung allows.
- **A broken relation is refused, with its reason.** A row that is missing, disabled or not shared never falls back to a wider one.
- **Plans are published whole.** A request sees one state from start to end.
- **The map still holds.** A new kind, or a new dependency between kinds, changes it in the same pull request.

## Noted

- The size of a rebuild fits the change: say how many plans one edit touches, with many customers.
- A relation is written once. A handler, a read or the request path asks the plan, and does not work it out again.
