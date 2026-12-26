package clickhouse

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/internal/querysql"
)

const chSessionsTable = "usage_sessions"

var chQuery = querysql.Store{Dialect: querysql.ClickHouse, Sessions: chSessionsTable}

// createSessionsTableSQL holds usage.SessionEntry rows, which ClickHouse merges by key. A field is (start of the request that sent it, its request id, value) and tuples compare left to right, so max keeps the newest request's value whatever order rows arrive in. A field that was not sent has the epoch and loses to any that was.
const createSessionsTableSQL = `CREATE TABLE IF NOT EXISTS ` + chSessionsTable + ` (
    lane_account_id  String,
    session_id       String,
    last_seen        SimpleAggregateFunction(max, DateTime64(9, 'UTC')),
    title            SimpleAggregateFunction(max, Tuple(DateTime64(9, 'UTC'), String, String)),
    metadata         SimpleAggregateFunction(max, Tuple(DateTime64(9, 'UTC'), String, String)),
    parent_id        SimpleAggregateFunction(max, Tuple(DateTime64(9, 'UTC'), String, String))
) ENGINE = AggregatingMergeTree
ORDER BY (lane_account_id, session_id)`

const insertSessionsSQL = "INSERT INTO " + chSessionsTable + " (lane_account_id, session_id, last_seen, title, metadata, parent_id)"

func (s *Sink) insertSessions(ctx context.Context, entries []usage.SessionEntry) error {
	if len(entries) == 0 {
		return nil
	}
	batch, err := s.conn.PrepareBatch(ctx, insertSessionsSQL)
	if err != nil {
		return fmt.Errorf("prepare sessions batch: %w", err)
	}
	field := func(f usage.SessionField) []any {
		return []any{time.Unix(0, f.AtNanos()).UTC(), f.RequestID, f.Value}
	}
	for _, e := range entries {
		if err := batch.Append(e.AccountID, e.ID, e.LastSeen, field(e.Title), field(e.Metadata), field(e.ParentID)); err != nil {
			_ = batch.Abort()
			return fmt.Errorf("append session: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("insert sessions: %w", err)
	}
	return nil
}

// sessionsSQL compares the cursor in nanoseconds because the driver binds a time.Time in whole seconds.
const sessionsSQL = `
SELECT
    lane_account_id,
    session_id,
    min(ts),
    max(ts) AS last_seen,
    toInt64(countIf({counted})),
    toInt64(countIf({counted} AND status >= 400)),
    sumMapIf(tokens, {counted}),
    toInt64(sumIf(cost_nanos, {counted} AND cost_nanos >= 0)),
    toInt64(countIf({counted} AND cost_nanos < 0)),
    arraySort(groupUniqArrayIf(toString(model), {counted} AND model != ''))
FROM ` + chTable + `{where}
GROUP BY lane_account_id, session_id{after}
ORDER BY last_seen DESC, lane_account_id DESC, session_id DESC
LIMIT {limit}`

// Sessions returns a page of the sessions with a matching request.
func (s *Sink) Sessions(ctx context.Context, q usage.SessionQuery) ([]usage.Session, error) {
	where, counted, args := chQuery.SessionEvents(q.EventQuery)
	after := ""
	if c := q.After; c != nil {
		after = "\nHAVING (last_seen, lane_account_id, session_id) < (fromUnixTimestamp64Nano(?), ?, ?)"
		args = append(args, c.LastSeen.UnixNano(), c.AccountID, c.ID)
	}
	rows, err := s.conn.Query(ctx, strings.NewReplacer(
		"{counted}", counted, "{where}", where, "{after}", after, "{limit}", strconv.Itoa(usage.SessionLimit(q.Limit)),
	).Replace(sessionsSQL), args...)
	if err != nil {
		return nil, fmt.Errorf("usage/clickhouse: sessions query: %w", err)
	}
	defer rows.Close()
	var out []usage.Session
	for rows.Next() {
		var row usage.Session
		var tokens map[string]int64
		if err := rows.Scan(&row.AccountID, &row.ID, &row.FirstSeen, &row.LastSeen,
			&row.Requests, &row.ErrorCount, &tokens, &row.CostNanos, &row.Unpriced, &row.Models); err != nil {
			return nil, fmt.Errorf("usage/clickhouse: scan session: %w", err)
		}
		row.SetTokens(tokens)
		if row.Models == nil {
			row.Models = []string{}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("usage/clickhouse: sessions query: %w", err)
	}
	// The ids are part of the query's text, which the server caps at 256 KiB.
	for some := range slices.Chunk(out, 100) {
		if err := s.setStored(ctx, some); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// setStored fills in the title, metadata and parent of sessions.
func (s *Sink) setStored(ctx context.Context, sessions []usage.Session) error {
	type key struct{ account, id string }
	index := make(map[key]*usage.Session, len(sessions))
	keys := make([]clickhouse.GroupSet, len(sessions))
	for i := range sessions {
		k := key{sessions[i].AccountID, sessions[i].ID}
		index[k] = &sessions[i]
		keys[i] = clickhouse.GroupSet{Value: []any{k.account, k.id}}
	}
	rows, err := s.conn.Query(ctx, "SELECT lane_account_id, session_id, max(title).3, max(metadata).3, max(parent_id).3 FROM "+chSessionsTable+
		" WHERE (lane_account_id, session_id) IN (?) GROUP BY lane_account_id, session_id", keys)
	if err != nil {
		return fmt.Errorf("usage/clickhouse: session entries query: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k key
		var title, metadata, parentID string
		if err := rows.Scan(&k.account, &k.id, &title, &metadata, &parentID); err != nil {
			return fmt.Errorf("usage/clickhouse: scan session entry: %w", err)
		}
		if err := index[k].SetStored(title, metadata, parentID); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("usage/clickhouse: session entries query: %w", err)
	}
	return nil
}

// RunningCalls returns the calls the newest matching event reports as running.
func (s *Sink) RunningCalls(ctx context.Context, q usage.EventQuery) ([]usage.RunningCall, error) {
	where, args := chQuery.RunningCalls(q)
	var stored string
	err := s.conn.QueryRow(ctx, "SELECT running_calls FROM "+chTable+where+" ORDER BY "+chQuery.EventOrder(usage.EventQuery{})+" LIMIT 1", args...).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("usage/clickhouse: running calls query: %w", err)
	}
	return usage.DecodeRunningCalls(stored)
}

// sessionStatsSQL reads the percentiles out of sorted arrays: the quantile functions pick another rank than usage.SessionFigures says.
const sessionStatsSQL = `
WITH numbers AS (
    SELECT
        toInt64(countIf({counted})) AS requests,
        countIf({counted} AND cost_nanos < 0) AS unpriced,
        toInt64(sumIf(cost_nanos, {counted} AND cost_nanos >= 0)) AS cost,
        toInt64(sumIf(tokens['cache_read'], {counted})) AS cache_read,
        toInt64(sumIf(tokens['input'] + tokens['cache_read'] + tokens['cache_creation'], {counted})) AS prompt,
        toInt64(sumIf(tokens['output'], {counted})) AS output
    FROM ` + chTable + `{where}
    GROUP BY lane_account_id, session_id
), sorted AS (
    SELECT
        count() AS sessions,
        countIf(unpriced > 0) AS unpriced_sessions,
        arraySort(groupArray(cost)) AS costs,
        arraySort(groupArray(prompt + output)) AS totals,
        arraySort(groupArray(requests)) AS counts,
        arraySort(groupArrayIf(cache_read / prompt, prompt > 0)) AS shares,
        sum(cost) AS cost_sum,
        sum(prompt + output) AS total_sum,
        sum(requests) AS count_sum
    FROM numbers
    WHERE requests > 0
)
SELECT toInt64(sessions), toInt64(unpriced_sessions), toInt64(length(shares)),
    toInt64(cost_sum), toInt64(total_sum), toInt64(count_sum), toInt64(arraySum(share -> toInt64(round(share * {units})), shares)),
    {costs}, {totals}, {counts}, {shares}
FROM sorted`

// SessionStats works out the figures across the sessions with a counted request.
func (s *Sink) SessionStats(ctx context.Context, q usage.EventQuery) (usage.SessionStats, error) {
	where, counted, args := chQuery.SessionEvents(q)
	ranks := func(sorted string) string {
		return fmt.Sprintf("toFloat64(%[1]s[intDiv(length(%[1]s) * 50 + 99, 100)]), toFloat64(%[1]s[intDiv(length(%[1]s) * 95 + 99, 100)]), toFloat64(%[1]s[length(%[1]s)])", sorted)
	}
	stats, err := querysql.ScanSessionStats(s.conn.QueryRow(ctx, strings.NewReplacer(
		"{counted}", counted, "{where}", where, "{units}", strconv.Itoa(usage.ShareUnits),
		"{costs}", ranks("costs"), "{totals}", ranks("totals"), "{counts}", ranks("counts"), "{shares}", ranks("shares"),
	).Replace(sessionStatsSQL), args...))
	if err != nil {
		return usage.SessionStats{}, fmt.Errorf("usage/clickhouse: session stats query: %w", err)
	}
	return stats, nil
}

// EraseSessions stores an empty title and metadata, sent at e.At, for every session it reaches.
func (s *Sink) EraseSessions(ctx context.Context, e usage.SessionErase) (int64, error) {
	q, err := e.Records()
	if err != nil {
		return 0, err
	}
	where, _, args := chQuery.SessionEvents(q)
	reached := " FROM " + chTable + where
	at := usage.SessionField{At: e.At}.AtNanos()

	var cleared uint64
	if err := s.conn.QueryRow(ctx, `
SELECT count() FROM (
    SELECT max(title) AS t, max(metadata) AS m FROM `+chSessionsTable+`
    WHERE (lane_account_id, session_id) IN (SELECT lane_account_id, session_id`+reached+`)
    GROUP BY lane_account_id, session_id
)
WHERE (t.3 != '' AND toUnixTimestamp64Nano(t.1) < ?) OR (m.3 NOT IN ('', '{}') AND toUnixTimestamp64Nano(m.1) < ?)`,
		append(slices.Clone(args), at, at)...).Scan(&cleared); err != nil {
		return 0, fmt.Errorf("usage/clickhouse: count sessions to erase: %w", err)
	}
	if err := s.conn.Exec(ctx, insertSessionsSQL+`
SELECT lane_account_id, session_id, max(ts), (fromUnixTimestamp64Nano(toInt64(?), 'UTC'), '', ''), (fromUnixTimestamp64Nano(toInt64(?), 'UTC'), '', ''),
    (fromUnixTimestamp64Nano(toInt64(0), 'UTC'), '', '')`+reached+`
GROUP BY lane_account_id, session_id`,
		append([]any{at, at}, args...)...); err != nil {
		return 0, fmt.Errorf("usage/clickhouse: erase sessions: %w", err)
	}
	return int64(cleared), nil
}

const pruneInterval = time.Hour

// pruneLoop deletes the entries of expired sessions. A table TTL cannot: it would expire the row that brought a title before that row is merged with the later ones of a session still in use.
func (s *Sink) pruneLoop(ctx context.Context) {
	defer close(s.pruneDone)
	if s.retentionDays <= 0 {
		return
	}
	ticker := time.NewTicker(pruneInterval)
	defer ticker.Stop()
	for {
		if err := s.pruneSessions(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("usage/clickhouse: prune sessions", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// pruneSessions deletes the entries whose every record is past the retention and already gone: the events' own TTL runs in the background and may be behind.
func (s *Sink) pruneSessions(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cutoff := time.Now().UTC().AddDate(0, 0, -s.retentionDays)
	const expired = `(lane_account_id, session_id) IN (
    SELECT lane_account_id, session_id FROM ` + chSessionsTable + ` GROUP BY lane_account_id, session_id HAVING max(last_seen) < ?
) AND (lane_account_id, session_id) NOT IN (
    SELECT lane_account_id, session_id FROM ` + chTable + ` WHERE ts < ? AND session_id != ''
)`
	// A mutation rewrites parts even when it matches nothing, and every pod runs this.
	var n uint64
	if err := s.conn.QueryRow(ctx, "SELECT count() FROM "+chSessionsTable+" WHERE "+expired, cutoff, cutoff).Scan(&n); err != nil {
		return fmt.Errorf("count expired: %w", err)
	}
	if n == 0 {
		return nil
	}
	if err := s.conn.Exec(ctx, "ALTER TABLE "+chSessionsTable+" DELETE WHERE "+expired, cutoff, cutoff); err != nil {
		return fmt.Errorf("delete expired: %w", err)
	}
	return nil
}
