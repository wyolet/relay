package clickhouse

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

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

var sessionNumbersSQL = strings.ReplaceAll(`
SELECT
    toInt64(count()),
    min(ts),
    max(ts),
    toInt64(countIf({counted})),
    toInt64(countIf({counted} AND status >= 400)),
    sumMapIf(tokens, {counted}),
    toInt64(sumIf(cost_nanos, {counted} AND cost_nanos >= 0)),
    toInt64(countIf({counted} AND cost_nanos < 0)),
    arraySort(groupUniqArrayIf(toString(model), {counted} AND model != ''))
FROM `+chTable+`
WHERE lane_account_id = ? AND session_id = ?`, "{counted}", querysql.SessionCounted)

// Session returns the account's session over every record still kept, nil when it has none.
func (s *Sink) Session(ctx context.Context, accountID, id string) (*usage.Session, error) {
	if accountID == "" || id == "" {
		return nil, nil
	}
	out := &usage.Session{AccountID: accountID, ID: id}
	var records int64
	var tokens map[string]int64
	if err := s.conn.QueryRow(ctx, sessionNumbersSQL, accountID, id).Scan(
		&records, &out.FirstSeen, &out.LastSeen,
		&out.Requests, &out.ErrorCount, &tokens, &out.CostNanos, &out.Unpriced, &out.Models,
	); err != nil {
		return nil, fmt.Errorf("usage/clickhouse: session query: %w", err)
	}
	if records == 0 {
		return nil, nil
	}
	out.SetTokens(tokens)
	if out.Models == nil {
		out.Models = []string{}
	}

	var title, metadata, parentID string
	if err := s.conn.QueryRow(ctx,
		"SELECT max(title).3, max(metadata).3, max(parent_id).3 FROM "+chSessionsTable+" WHERE lane_account_id = ? AND session_id = ?",
		accountID, id,
	).Scan(&title, &metadata, &parentID); err != nil {
		return nil, fmt.Errorf("usage/clickhouse: session entry query: %w", err)
	}
	return out, out.SetStored(title, metadata, parentID)
}

// EraseSessions stores an empty title and metadata, sent at e.At, for every session it reaches.
func (s *Sink) EraseSessions(ctx context.Context, e usage.SessionErase) (int64, error) {
	q, err := e.Records()
	if err != nil {
		return 0, err
	}
	where, args := querysql.ClickHouse.Events(q)
	reached := " FROM " + chTable + where + " AND lane_account_id != '' AND session_id != ''"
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
