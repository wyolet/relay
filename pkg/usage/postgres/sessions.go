package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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

// sessionIndexes maps the name suffixes of the indexes a session and its turns are read by to what they cover.
var sessionIndexes = []struct{ suffix, covers string }{
	{"_session_idx", "(lane_account_id, session_id, ts) WHERE session_id <> ''"},
	{"_response_idx", "(lane_account_id, response_id)"},
}

// keepIndexing builds the sessionIndexes, trying again until they stand. It runs in the background because the build scans the whole table: on a large one it outlasts any startup timeout, and records must be written meanwhile.
func (s *Sink) keepIndexing(ctx context.Context) {
	defer close(s.indexingDone)
	ticker := time.NewTicker(indexRetryInterval)
	defer ticker.Stop()
	for {
		done, err := s.buildIndexes(ctx)
		if ctx.Err() != nil || done {
			return
		}
		if err != nil {
			s.log.Warn("usage/postgres: build session indexes", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// buildIndexes reports whether the sessionIndexes stand, and leaves the build to the pod that holds the lock. One lock covers them all, because two concurrent builds on one table wait for each other.
func (s *Sink) buildIndexes(ctx context.Context) (bool, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()

	lock := s.cfg.Table + "_session_indexes"
	var locked bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", lock).Scan(&locked); err != nil || !locked {
		return false, err
	}
	// The context ends only when the sink closes, and closing its pool releases the lock too.
	defer func() { _, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", lock) }()

	var errs []error
	for _, idx := range sessionIndexes {
		index := s.cfg.Table + idx.suffix
		if err := buildIndex(ctx, conn, s.cfg.Table, index, idx.covers); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", index, err))
		}
	}
	return len(errs) == 0, errors.Join(errs...)
}

// buildIndex builds the index without blocking writes, unless it stands. Under the lock an invalid index is what an interrupted build left.
func buildIndex(ctx context.Context, conn *pgxpool.Conn, table, index, covers string) error {
	var exists, valid bool
	if err := conn.QueryRow(ctx,
		"SELECT count(*) > 0, COALESCE(bool_and(indisvalid), false) FROM pg_index WHERE indexrelid = to_regclass($1)", index,
	).Scan(&exists, &valid); err != nil {
		return err
	}
	if valid {
		return nil
	}
	if exists {
		if _, err := conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+index); err != nil {
			return err
		}
	}
	_, err := conn.Exec(ctx, fmt.Sprintf(
		"CREATE INDEX CONCURRENTLY %s ON %s %s", index, table, covers))
	return err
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

// sessionsSQL reads the numbers, the token sums and the stored entries of a page in one statement, so they cover the same records. Names compare bytewise in the order and the cursor; a comparison with the events table keeps that table's own collation, without which its index on a session could not serve it.
const sessionsSQL = `
WITH page AS (
    SELECT
        lane_account_id COLLATE "C" AS account,
        session_id COLLATE "C" AS id,
        min(ts) AS first_seen,
        max(ts) AS last_seen,
        count(*) FILTER (WHERE {counted}) AS requests,
        count(*) FILTER (WHERE {counted} AND status >= 400) AS error_count,
        COALESCE(sum(cost_nanos) FILTER (WHERE {counted}), 0)::bigint AS cost,
        count(*) FILTER (WHERE {counted} AND cost_nanos IS NULL) AS unpriced,
        COALESCE(array_agg(DISTINCT model) FILTER (WHERE {counted} AND model <> ''), '{}') AS models
    FROM {events}{where}
    GROUP BY lane_account_id, session_id{after}
    ORDER BY max(ts) DESC, account DESC, id DESC
    LIMIT {limit}
), sums AS (
    SELECT lane_account_id AS account, session_id AS id, kv.key AS kind, sum(kv.value::bigint)::bigint AS total
    FROM {events} CROSS JOIN LATERAL jsonb_each_text(tokens) AS kv{where}
        AND {counted}
        AND (lane_account_id, session_id) IN (SELECT account COLLATE "default", id COLLATE "default" FROM page)
    GROUP BY lane_account_id, session_id, kv.key
), tokens AS (
    SELECT account COLLATE "C" AS account, id COLLATE "C" AS id, jsonb_object_agg(kind, total) AS sums
    FROM sums GROUP BY sums.account, sums.id
)
SELECT account, id, page.first_seen, page.last_seen, requests, error_count, cost, unpriced, models,
    COALESCE(tokens.sums, '{}'), COALESCE(stored.title, ''), COALESCE(stored.metadata, ''), COALESCE(stored.parent_id, '')
FROM page
LEFT JOIN tokens USING (account, id)
LEFT JOIN {sessions} AS stored ON stored.lane_account_id = account AND stored.session_id = id
ORDER BY page.last_seen DESC, account DESC, id DESC`

// Sessions returns a page of the sessions with a matching request.
func (s *Sink) Sessions(ctx context.Context, q usage.SessionQuery) ([]usage.Session, error) {
	where, counted, args := s.query().SessionEvents(q.EventQuery)
	after := ""
	if c := q.After; c != nil {
		n := len(args)
		after = fmt.Sprintf(`
    HAVING (max(ts), lane_account_id COLLATE "C", session_id COLLATE "C") < ($%d, $%d, $%d)`, n+1, n+2, n+3)
		args = append(args, c.LastSeen, c.AccountID, c.ID)
	}
	rows, err := s.pool.Query(ctx, strings.NewReplacer(
		"{events}", s.cfg.Table, "{sessions}", sessionsTable(s.cfg.Table),
		"{counted}", counted, "{where}", where, "{after}", after, "{limit}", strconv.Itoa(usage.SessionLimit(q.Limit)),
	).Replace(sessionsSQL), args...)
	if err != nil {
		return nil, fmt.Errorf("usage/postgres: sessions query: %w", err)
	}
	defer rows.Close()
	var out []usage.Session
	for rows.Next() {
		var row usage.Session
		var tokens map[string]int64
		var title, metadata, parentID string
		if err := rows.Scan(&row.AccountID, &row.ID, &row.FirstSeen, &row.LastSeen,
			&row.Requests, &row.ErrorCount, &row.CostNanos, &row.Unpriced, &row.Models,
			&tokens, &title, &metadata, &parentID); err != nil {
			return nil, fmt.Errorf("usage/postgres: scan session: %w", err)
		}
		row.FirstSeen, row.LastSeen = row.FirstSeen.UTC(), row.LastSeen.UTC()
		slices.Sort(row.Models)
		row.SetTokens(tokens)
		if err := row.SetStored(title, metadata, parentID); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("usage/postgres: sessions query: %w", err)
	}
	return out, nil
}

// sessionStatsSQL takes a percentile as the value at the rank rounded up, which is what percentile_disc does.
const sessionStatsSQL = `
WITH numbers AS (
    SELECT
        count(*) FILTER (WHERE {counted}) AS requests,
        count(*) FILTER (WHERE {counted} AND cost_nanos IS NULL) AS unpriced,
        COALESCE(sum(cost_nanos) FILTER (WHERE {counted}), 0)::bigint AS cost,
        COALESCE(sum((tokens->>'cache_read')::bigint) FILTER (WHERE {counted}), 0)::bigint AS cache_read,
        COALESCE(sum(COALESCE((tokens->>'input')::bigint, 0) + COALESCE((tokens->>'cache_read')::bigint, 0)
            + COALESCE((tokens->>'cache_creation')::bigint, 0)) FILTER (WHERE {counted}), 0)::bigint AS prompt,
        COALESCE(sum((tokens->>'output')::bigint) FILTER (WHERE {counted}), 0)::bigint AS output
    FROM {events}{where}
    GROUP BY lane_account_id, session_id
), sessions AS (
    SELECT requests, unpriced, cost, prompt + output AS tokens,
        CASE WHEN prompt > 0 THEN cache_read::float8 / prompt::float8 END AS share
    FROM numbers
    WHERE requests > 0
)
SELECT count(*), count(*) FILTER (WHERE unpriced > 0), count(share),
    COALESCE(sum(cost), 0)::bigint, COALESCE(sum(tokens), 0)::bigint, COALESCE(sum(requests), 0)::bigint,
    COALESCE(sum(round(share * {units}::float8)::bigint), 0)::bigint,
    {cost}, {tokens}, {requests}, {share}
FROM sessions`

// RunningCalls returns the calls the newest matching event reports as running.
func (s *Sink) RunningCalls(ctx context.Context, q usage.EventQuery) ([]usage.RunningCall, error) {
	where, args := s.query().RunningCalls(q)
	var stored string
	err := s.pool.QueryRow(ctx, "SELECT running_calls FROM "+s.cfg.Table+where+" ORDER BY "+s.query().EventOrder(usage.EventQuery{})+" LIMIT 1", args...).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("usage/postgres: running calls query: %w", err)
	}
	return usage.DecodeRunningCalls(stored)
}

// SessionStats works out the figures across the sessions with a counted request.
func (s *Sink) SessionStats(ctx context.Context, q usage.EventQuery) (usage.SessionStats, error) {
	where, counted, args := s.query().SessionEvents(q)
	ranks := func(column string) string {
		return fmt.Sprintf(`COALESCE(percentile_disc(0.5) WITHIN GROUP (ORDER BY %[1]s), 0)::float8,
    COALESCE(percentile_disc(0.95) WITHIN GROUP (ORDER BY %[1]s), 0)::float8,
    COALESCE(max(%[1]s), 0)::float8`, column)
	}
	stats, err := querysql.ScanSessionStats(s.pool.QueryRow(ctx, strings.NewReplacer(
		"{events}", s.cfg.Table, "{counted}", counted, "{where}", where, "{units}", strconv.Itoa(usage.ShareUnits),
		"{cost}", ranks("cost"), "{tokens}", ranks("tokens"), "{requests}", ranks("requests"), "{share}", ranks("share"),
	).Replace(sessionStatsSQL), args...))
	if err != nil {
		return usage.SessionStats{}, fmt.Errorf("usage/postgres: session stats query: %w", err)
	}
	return stats, nil
}

// EraseSessions stores an empty title and metadata, sent at e.At, for every session it reaches.
func (s *Sink) EraseSessions(ctx context.Context, e usage.SessionErase) (int64, error) {
	q, err := e.Records()
	if err != nil {
		return 0, err
	}
	where, _, args := s.query().SessionEvents(q)
	args = append(args, usage.SessionField{At: e.At}.AtNanos())
	at := fmt.Sprintf("$%d::bigint", len(args))
	sessions := sessionsTable(s.cfg.Table)
	// The rows are locked in the order upsertSessions locks them, which is why the ids take the sessions table's collation.
	sql := `
WITH reached AS (
    SELECT lane_account_id COLLATE "C" AS lane_account_id, session_id COLLATE "C" AS session_id, max(ts) AS last_seen
    FROM ` + s.cfg.Table + where + `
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
