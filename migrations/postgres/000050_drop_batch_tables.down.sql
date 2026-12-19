-- Reverts 000050: batches and batch_items as 000019 and 000030 left them, empty.
-- The jobq tables are not recreated here: a binary that runs batches creates them at boot (jobq.Migrate).

CREATE TABLE IF NOT EXISTS batches (
    id              TEXT        PRIMARY KEY,
    relay_key_hash  TEXT        NOT NULL,
    policy_id       TEXT        NOT NULL DEFAULT '',
    inbound_shape   TEXT        NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'queued',
    total_items     INTEGER     NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at    TIMESTAMPTZ,
    project_id      TEXT        NOT NULL DEFAULT '',
    team_id         TEXT        NOT NULL DEFAULT '',
    principal_kind  TEXT        NOT NULL DEFAULT '',
    principal_id    TEXT        NOT NULL DEFAULT '',
    credential_kind TEXT        NOT NULL DEFAULT '',
    credential_id   TEXT        NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS batches_relay_key_idx ON batches (relay_key_hash, created_at DESC);
CREATE INDEX IF NOT EXISTS batches_project_idx ON batches (project_id, created_at DESC);

CREATE TABLE IF NOT EXISTS batch_items (
    batch_id  TEXT    NOT NULL REFERENCES batches (id) ON DELETE CASCADE,
    idx       INTEGER NOT NULL,
    job_id    TEXT    NOT NULL,
    PRIMARY KEY (batch_id, idx)
);

CREATE INDEX IF NOT EXISTS batch_items_batch_idx ON batch_items (batch_id);
