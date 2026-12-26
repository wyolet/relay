-- 000051: how many things an audited action reached, by name ({"sessions": 2}); NULL for an action that counts nothing.

ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS counts JSONB;
