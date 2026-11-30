-- Reverts 000049: each account with a policy gets a binding of its own, owned by the account's owner (the organization for a system-owned account). Role rules stay without policy-bindings; the built-in roles get it back when the seed runs.

CREATE TABLE IF NOT EXISTS policy_bindings (
    id               TEXT PRIMARY KEY,
    name             TEXT NOT NULL UNIQUE,
    display_name     TEXT NOT NULL DEFAULT '',
    project_id       TEXT REFERENCES projects(id) ON DELETE CASCADE,
    team_id          TEXT REFERENCES teams(id) ON DELETE CASCADE,
    user_id          TEXT REFERENCES users(id) ON DELETE CASCADE,
    policy_id        TEXT NOT NULL REFERENCES policies(id) ON DELETE CASCADE,
    metadata         JSONB NOT NULL,
    spec             JSONB NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resource_version BIGINT NOT NULL DEFAULT 1,
    CONSTRAINT policy_bindings_one_owner CHECK (num_nonnulls(project_id, team_id, user_id) <= 1)
);
CREATE INDEX IF NOT EXISTS policy_bindings_project_idx ON policy_bindings (project_id);
CREATE INDEX IF NOT EXISTS policy_bindings_team_idx ON policy_bindings (team_id);
CREATE INDEX IF NOT EXISTS policy_bindings_user_idx ON policy_bindings (user_id);

CREATE TABLE IF NOT EXISTS policy_binding_accounts (
    binding_id TEXT NOT NULL REFERENCES policy_bindings(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    position   INTEGER NOT NULL,
    PRIMARY KEY (binding_id, account_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS policy_binding_accounts_one_binding ON policy_binding_accounts (account_id);

DROP TRIGGER IF EXISTS policy_bindings_notify ON policy_bindings;
CREATE TRIGGER policy_bindings_notify AFTER INSERT OR UPDATE OR DELETE ON policy_bindings
    FOR EACH ROW EXECUTE FUNCTION catalog_notify('policybinding');
DROP TRIGGER IF EXISTS policy_bindings_resource_version ON policy_bindings;
CREATE TRIGGER policy_bindings_resource_version BEFORE UPDATE ON policy_bindings
    FOR EACH ROW EXECUTE FUNCTION bump_resource_version();
DROP TRIGGER IF EXISTS policy_binding_accounts_notify ON policy_binding_accounts;
CREATE TRIGGER policy_binding_accounts_notify AFTER INSERT OR UPDATE OR DELETE ON policy_binding_accounts
    FOR EACH ROW EXECUTE FUNCTION catalog_notify_junction('policybinding', 'binding_id');

CREATE TEMP TABLE account_policy_bindings AS
SELECT gen_random_uuid()::text AS binding_id, a.id AS account_id, a.policy_id,
       p.name || '-' || a.name AS base_name,
       COALESCE(a.metadata->'owner'->>'kind', '') AS owner_kind,
       COALESCE(a.metadata->'owner'->>'id', '') AS owner_id
FROM accounts a JOIN policies p ON p.id = a.policy_id;

INSERT INTO policy_bindings (id, name, display_name, project_id, team_id, user_id, policy_id, metadata, spec)
SELECT binding_id,
       CASE WHEN rn = 1 THEN base_name ELSE base_name || '-' || rn END,
       '',
       CASE WHEN owner_kind = 'project' THEN owner_id END,
       CASE WHEN owner_kind = 'team' THEN owner_id END,
       CASE WHEN owner_kind = 'user' THEN owner_id END,
       policy_id,
       CASE WHEN owner_kind IN ('project', 'team', 'user')
            THEN jsonb_build_object('owner', jsonb_build_object('kind', owner_kind, 'id', owner_id))
            ELSE '{"owner": {"kind": "organization"}}'::jsonb END,
       '{}'::jsonb
FROM (SELECT *, row_number() OVER (PARTITION BY base_name ORDER BY account_id) AS rn FROM account_policy_bindings) t;

INSERT INTO policy_binding_accounts (binding_id, account_id, position)
SELECT binding_id, account_id, 0 FROM account_policy_bindings;
DROP TABLE account_policy_bindings;

DROP INDEX IF EXISTS accounts_policy_idx;
ALTER TABLE accounts DROP COLUMN IF EXISTS policy_id;
