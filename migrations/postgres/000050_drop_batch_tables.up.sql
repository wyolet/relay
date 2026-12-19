-- 000050: the batch API and its job queue are removed; their tables go.

DROP TABLE IF EXISTS batch_items;
DROP TABLE IF EXISTS batches;
DROP TABLE IF EXISTS jobq_jobs;
DROP TABLE IF EXISTS jobq_schema_migrations;
