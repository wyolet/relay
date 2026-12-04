-- 000049: an account names its policy (accounts.policy_id); policy bindings go.
--
-- A policy an account names cannot be deleted, unless the same statement deletes the account too (the default NO ACTION, checked at the end of the statement). Each account takes the policy of the binding that held it; a disabled binding governed nothing, so its accounts get none. A binding's owner scope is not kept: setting an account's policy is an update on the account.

ALTER TABLE accounts ADD COLUMN IF NOT EXISTS policy_id TEXT REFERENCES policies(id);
CREATE INDEX IF NOT EXISTS accounts_policy_idx ON accounts (policy_id);

UPDATE accounts a SET policy_id = b.policy_id
FROM policy_binding_accounts pa JOIN policy_bindings b ON b.id = pa.binding_id
WHERE pa.account_id = a.id AND COALESCE((b.spec->>'enabled')::boolean, true);

DROP TABLE IF EXISTS policy_binding_accounts;
DROP TABLE IF EXISTS policy_bindings;

-- Role rules no longer name policy-bindings; a rule left with no kind goes.
UPDATE roles r SET spec = jsonb_set(r.spec, '{rules}', COALESCE((
    SELECT jsonb_agg(jsonb_set(rule, '{kinds}', kinds) ORDER BY i)
    FROM (
        SELECT rule, i, (SELECT jsonb_agg(k ORDER BY j) FROM jsonb_array_elements(rule->'kinds') WITH ORDINALITY AS ks(k, j) WHERE k <> '"policy-bindings"') AS kinds
        FROM jsonb_array_elements(r.spec->'rules') WITH ORDINALITY AS rs(rule, i)
    ) t
    WHERE kinds IS NOT NULL
), '[]'::jsonb))
WHERE r.spec->'rules' @> '[{"kinds": ["policy-bindings"]}]';
