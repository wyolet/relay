package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/internal/querysql"
)

func sessionsTable(eventsTable string) string { return eventsTable + "_sessions" }

func (s *Sink) query() querysql.Store {
	return querysql.Store{Dialect: querysql.Postgres, Sessions: sessionsTable(s.cfg.Table)}
}

// createSessionsSQL holds one usage.SessionEntry per session. A field's _at is the start of the request that sent it in Unix nanoseconds, finer than timestamptz, and 0 when none did. Text compares bytewise, as usage.SessionEntries does.
const createSessionsSQL = `
CREATE TABLE IF NOT EXISTS %s (
    lane_account_id  text COLLATE "C"  NOT NULL,
    session_id       text COLLATE "C"  NOT NULL,
    last_seen        timestamptz       NOT NULL,
    title            text              NOT NULL DEFAULT '',
    title_at         bigint            NOT NULL DEFAULT 0,
    title_request    text COLLATE "C"  NOT NULL DEFAULT '',
    metadata         text              NOT NULL DEFAULT '',
    metadata_at      bigint            NOT NULL DEFAULT 0,
    metadata_request text COLLATE "C"  NOT NULL DEFAULT '',
    parent_id        text              NOT NULL DEFAULT '',
    parent_at        bigint            NOT NULL DEFAULT 0,
    parent_request   text COLLATE "C"  NOT NULL DEFAULT '',
    PRIMARY KEY (lane_account_id, session_id)
)`

const indexRetryInterval = 10 * time.Minute

// keepIndexing builds the index a session is read by, trying again until it stands. It runs in the background because the build scans the whole table: on a large one it outlasts any startup timeout, and records must be written meanwhile.
func (s *Sink) keepIndexing(ctx context.Context) {
	defer close(s.indexingDone)
	ticker := time.NewTicker(indexRetryInterval)
	defer ticker.Stop()
	for {
		done, err := s.buildSessionIndex(ctx)
		if done || ctx.Err() != nil {
			return
		}
		if err != nil {
			s.log.Warn("usage/postgres: build session index", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// buildSessionIndex reports whether the index stands. It builds without blocking writes, and leaves the build to the pod that holds the lock. Under the lock an invalid index is what an interrupted build left.
func (s *Sink) buildSessionIndex(ctx context.Context) (bool, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()

	index := s.cfg.Table + "_session_idx"
	var locked bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", index).Scan(&locked); err != nil || !locked {
		return false, err
	}
	// The context ends only when the sink closes, and closing its pool releases the lock too.
	defer func() { _, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", index) }()

	var exists, valid bool
	if err := conn.QueryRow(ctx,
		"SELECT count(*) > 0, COALESCE(bool_and(indisvalid), false) FROM pg_index WHERE indexrelid = to_regclass($1)", index,
	).Scan(&exists, &valid); err != nil {
		return false, err
	}
	if valid {
		return true, nil
	}
	if exists {
		if _, err := conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+index); err != nil {
			return false, err
		}
	}
	_, err = conn.Exec(ctx, fmt.Sprintf(
		"CREATE INDEX CONCURRENTLY %s ON %s (lane_account_id, session_id, ts) WHERE session_id <> ''", index, s.cfg.Table))
	return err == nil, err
}

const upsertSessionsSQL = insertSessionsSQL + `
SELECT * FROM unnest($1::text[], $2::text[], $3::timestamptz[],
    $4::text[], $5::bigint[], $6::text[], $7::text[], $8::bigint[], $9::text[], $10::text[], $11::bigint[], $12::text[])` + mergeSessionsSQL

const insertSessionsSQL = `
INSERT INTO %s AS cur (lane_account_id, session_id, last_seen,
    title, title_at, title_request, metadata, metadata_at, metadata_request, parent_id, parent_at, parent_request)`

const mergeSessionsSQL = `
ON CONFLICT (lane_account_id, session_id) DO UPDATE SET
    last_seen = GREATEST(cur.last_seen, EXCLUDED.last_seen),
    (title, title_at, title_request) = (SELECT v.* FROM (VALUES
        (cur.title, cur.title_at, cur.title_request),
        (EXCLUDED.title, EXCLUDED.title_at, EXCLUDED.title_request)) AS v(value, at, request)
        ORDER BY v.at DESC, v.request DESC LIMIT 1),
    (metadata, metadata_at, metadata_request) = (SELECT v.* FROM (VALUES
        (cur.metadata, cur.metadata_at, cur.metadata_request),
        (EXCLUDED.metadata, EXCLUDED.metadata_at, EXCLUDED.metadata_request)) AS v(value, at, request)
        ORDER BY v.at DESC, v.request DESC LIMIT 1),
    (parent_id, parent_at, parent_request) = (SELECT v.* FROM (VALUES
        (cur.parent_id, cur.parent_at, cur.parent_request),
        (EXCLUDED.parent_id, EXCLUDED.parent_at, EXCLUDED.parent_request)) AS v(value, at, request)
        ORDER BY v.at DESC, v.request DESC LIMIT 1)`

// upsertSessions merges entries into the stored ones. Their order by account and id keeps two pods writing the same sessions from deadlocking.
func upsertSessions(ctx context.Context, tx pgx.Tx, table string, entries []usage.SessionEntry) error {
	if len(entries) == 0 {
		return nil
	}
	var accounts, ids []string
	var lastSeen []time.Time
	var title, metadata, parent sessionFieldColumns
	for _, e := range entries {
		accounts, ids, lastSeen = append(accounts, e.AccountID), append(ids, e.ID), append(lastSeen, e.LastSeen)
		title.add(e.Title)
		metadata.add(e.Metadata)
		parent.add(e.ParentID)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(upsertSessionsSQL, sessionsTable(table)), accounts, ids, lastSeen,
		title.values, title.at, title.requests,
		metadata.values, metadata.at, metadata.requests,
		parent.values, parent.at, parent.requests,
	); err != nil {
		return fmt.Errorf("upsert sessions: %w", err)
	}
	return nil
}

type sessionFieldColumns struct {
	values, requests []string
	at               []int64
}

func (c *sessionFieldColumns) add(f usage.SessionField) {
	c.values, c.at, c.requests = append(c.values, f.Value), append(c.at, f.AtNanos()), append(c.requests, f.RequestID)
}

// pruneSessions deletes the entries whose last record is before cutoff, locking them in the order upsertSessions does.
func pruneSessions(ctx context.Context, tx pgx.Tx, table string, cutoff time.Time) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`
WITH expired AS (
    SELECT lane_account_id, session_id FROM %[1]s WHERE last_seen < $1
    ORDER BY lane_account_id, session_id FOR UPDATE
)
DELETE FROM %[1]s AS s USING expired AS e
WHERE s.lane_account_id = e.lane_account_id AND s.session_id = e.session_id`, sessionsTable(table)), cutoff)
	if err != nil {
		return fmt.Errorf("prune sessions: %w", err)
	}
	return nil
}

// The last condition repeats the partial index's own, so the planner can use the index whatever the parameters are.
const sessionWhere = ` WHERE lane_account_id = $1 AND session_id = $2 AND session_id <> ''`

var sessionNumbersSQL = strings.ReplaceAll(`
SELECT
    count(*),
    COALESCE(min(ts), 'epoch'),
    COALESCE(max(ts), 'epoch'),
    count(*) FILTER (WHERE {counted}),
    count(*) FILTER (WHERE {counted} AND status >= 400),
    COALESCE(sum(cost_nanos) FILTER (WHERE {counted}), 0)::bigint,
    count(*) FILTER (WHERE {counted} AND cost_nanos IS NULL),
    COALESCE(array_agg(DISTINCT model) FILTER (WHERE {counted} AND model <> ''), '{}')
FROM %s`+sessionWhere, "{counted}", querysql.SessionCounted)

const sessionTokensSQL = `
SELECT kv.key, sum(kv.value::bigint)::bigint
FROM %s CROSS JOIN LATERAL jsonb_each_text(tokens) AS kv` + sessionWhere + ` AND ` + querysql.SessionCounted + `
GROUP BY kv.key`

// Session returns the account's session over every record still kept, nil when it has none.
func (s *Sink) Session(ctx context.Context, accountID, id string) (*usage.Session, error) {
	out := &usage.Session{AccountID: accountID, ID: id}
	var records int64
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(sessionNumbersSQL, s.cfg.Table), accountID, id).Scan(
		&records, &out.FirstSeen, &out.LastSeen,
		&out.Requests, &out.ErrorCount, &out.CostNanos, &out.Unpriced, &out.Models,
	); err != nil {
		return nil, fmt.Errorf("usage/postgres: session query: %w", err)
	}
	if records == 0 || accountID == "" {
		return nil, nil
	}
	out.FirstSeen, out.LastSeen = out.FirstSeen.UTC(), out.LastSeen.UTC()
	slices.Sort(out.Models)

	rows, err := s.pool.Query(ctx, fmt.Sprintf(sessionTokensSQL, s.cfg.Table), accountID, id)
	if err != nil {
		return nil, fmt.Errorf("usage/postgres: session token query: %w", err)
	}
	tokens := map[string]int64{}
	var kind string
	var sum int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &sum}, func() error { tokens[kind] = sum; return nil }); err != nil {
		return nil, fmt.Errorf("usage/postgres: session token query: %w", err)
	}
	out.SetTokens(tokens)

	var title, metadata, parentID string
	err = s.pool.QueryRow(ctx,
		"SELECT title, metadata, parent_id FROM "+sessionsTable(s.cfg.Table)+" WHERE lane_account_id = $1 AND session_id = $2",
		accountID, id,
	).Scan(&title, &metadata, &parentID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("usage/postgres: session entry query: %w", err)
	}
	return out, out.SetStored(title, metadata, parentID)
}

// EraseSessions stores an empty title and metadata, sent at e.At, for every session it reaches.
func (s *Sink) EraseSessions(ctx context.Context, e usage.SessionErase) (int64, error) {
	q, err := e.Records()
	if err != nil {
		return 0, err
	}
	where, args := querysql.Postgres.Events(q)
	args = append(args, usage.SessionField{At: e.At}.AtNanos())
	at := fmt.Sprintf("$%d::bigint", len(args))
	sessions := sessionsTable(s.cfg.Table)
	// The rows are locked in the order upsertSessions locks them, which is why the ids take the sessions table's collation.
	sql := `
WITH reached AS (
    SELECT lane_account_id COLLATE "C" AS lane_account_id, session_id COLLATE "C" AS session_id, max(ts) AS last_seen
    FROM ` + s.cfg.Table + where + ` AND lane_account_id <> '' AND session_id <> ''
    GROUP BY 1, 2
), cleared AS (` + fmt.Sprintf(insertSessionsSQL, sessions) + `
    SELECT lane_account_id, session_id, last_seen, '', ` + at + `, '', '', ` + at + `, '', '', 0, '' FROM reached
    ORDER BY lane_account_id, session_id` + mergeSessionsSQL + `
)
SELECT count(*) FROM ` + sessions + ` AS stored JOIN reached USING (lane_account_id, session_id)
WHERE (title <> '' AND title_at < ` + at + `) OR (metadata NOT IN ('', '{}') AND metadata_at < ` + at + `)`
	var cleared int64
	if err := s.pool.QueryRow(ctx, sql, args...).Scan(&cleared); err != nil {
		return 0, fmt.Errorf("usage/postgres: erase sessions: %w", err)
	}
	return cleared, nil
}
