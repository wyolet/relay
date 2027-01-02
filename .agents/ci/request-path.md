# The request path

Every request of every customer runs here. Start from the view that the change does not belong on it, and let the diff prove otherwise.

```mermaid
flowchart TD
  C[Client] --> A[Sign-in: a key or token gives a ready plan]
  A -->|no plan, or closed| F
  A --> M{Own provider credential?}
  M -->|yes: proxy mode| L1[Hold the caller's limits]
  L1 --> U1[One call, no failover]
  L1 -->|refused| F
  M -->|no| R[Route: the plan gives hops and keys]
  R -->|refused| F
  R --> S{Same shape on both sides?}
  S -->|yes| B[Bytes as they came]
  S -->|no| T[Inbound shape to canonical to upstream shape]
  B --> H[Hold the caller's limits, pick a key, hold the key's limits]
  T --> H
  H -->|refused| F
  H --> U[Call the upstream]
  U -->|failed before the first byte| N{Another key or hop?}
  N -->|yes| H
  N -->|no| F
  U --> O[Response to the client, each event observed once]
  U1 --> O
  O --> F[Finish, off the response: count, charge, record, release]
```

## Blocks

- **It could not live elsewhere.** What can be worked out when the configuration changes is worked out there, and what can wait is done in Finish. Name the place it moves to.
- **The map still holds.** A step that is added, moved or removed changes the map in the same pull request.
- **It knows no special case.** No branch for one customer, model or client. That comes from the catalog, a policy or an adapter.
- **Every way out reaches Finish, once**: answered, refused, failed, client gone.
- **What is taken is given back.** A reservation, a slot, a buffer or a body has its release beside it, for every way out.
- **Nothing waits without a limit**, and nothing waits for a log, a metric or a store that the answer does not need.
- **It is tested along the whole path**, from the client's request to what was charged, for each way out the change touches. A fixed fault leaves a test that fails without the fix.

## Noted

- New work for each request (an allocation, a copy, a lock, a round trip) has its reason in the description, and a benchmark against the base.
