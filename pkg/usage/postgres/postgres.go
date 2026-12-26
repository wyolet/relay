// Package postgres implements usage.Sink, usage.Reader, and usage.Closer
// backed by PostgreSQL. Events are buffered in-memory and flushed in batches
// via pgx CopyFrom. PostgreSQL is its own durable store (its own WAL); there
// is no secondary JSONL segment queue here. On flush error the batch is
// dropped and counted in Dropped() — best-effort, no re-buffer.
//
// Expected kv ops per request: none (all async). One CopyFrom per flush
// interval across BatchSize events.
package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/wyolet/relay/pkg/usage"
	sdkusage "github.com/wyolet/relay/sdk/usage"
)

// Compile-time interface assertions.
var _ usage.Sink = (*Sink)(nil)
var _ usage.Reader = (*Sink)(nil)
var _ usage.Closer = (*Sink)(nil)

// Config holds all tunables for the PostgreSQL sink.
type Config struct {
	// DSN is the PostgreSQL connection string (postgres://user:pass@host/db).
	DSN string

	// RetentionDays controls how long rows are kept by the daily prune job.
	// 0 keeps rows forever.
	RetentionDays int

	// BatchSize is the number of events to accumulate before flushing.
	// Default 500.
	BatchSize int

	// FlushInterval is how often buffered events are flushed even if
	// BatchSize is not reached. Default 2s.
	FlushInterval time.Duration

	// Table is the table name. Must match ^[a-z_][a-z0-9_]*$.
	// Default "usage_events".
	Table string
}

func (c *Config) applyDefaults() {
	if c.BatchSize <= 0 {
		c.BatchSize = 500
	}
	if c.FlushInterval <= 0 {
		c.FlushInterval = 2 * time.Second
	}
	if c.Table == "" {
		c.Table = "usage_events"
	}
}

var tableNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// expectedColumns is the set of columns insertBatch writes (and ensureSchema
// validates). Order matches the CopyFrom source row.
var expectedColumns = []string{
	"request_id", "source", "ts", "status", "duration_ms", "streamed",
	"finish_reason", "attempts", "error_kind", "error_message",
	"upstream_start", "upstream_response_start", "upstream_response_end",
	"relay_key_hash", "policy_id", "model_id", "requested_model",
	"host_id", "host_key_id", "tokens", "extras", "tags",
	"model", "host", "policy",
	"provider", "cost_nanos", "cost_breakdown", "pricing",
	"project_id", "project", "team_id", "team",
	"principal_kind", "principal_id", "principal",
	"credential_kind", "credential_id",
	"relay_key",
	"pool_id", "account_id",
	"refusal", "lane_account_id", "via_account_id",
	"session_id", "response_id", "last_message_id", "seq", "request_shape", "running_calls",
}

// createTableSQL creates the usage_events table. upstream_* are NULLABLE bigint
// (real NULL when Upstream==nil). tokens and extras are jsonb.
const createTableSQL = `CREATE TABLE IF NOT EXISTS %s (
    request_id               text         NOT NULL,
    source                   text         NOT NULL DEFAULT '',
    ts                       timestamptz  NOT NULL,
    status                   smallint     NOT NULL DEFAULT 0,
    duration_ms              bigint       NOT NULL DEFAULT 0,
    streamed                 boolean      NOT NULL DEFAULT false,
    finish_reason            text         NOT NULL DEFAULT '',
    attempts                 smallint     NOT NULL DEFAULT 0,
    error_kind               text         NOT NULL DEFAULT '',
    error_message            text         NOT NULL DEFAULT '',
    upstream_start           bigint,
    upstream_response_start  bigint,
    upstream_response_end    bigint,
    relay_key_hash           text         NOT NULL DEFAULT '',
    policy_id                text         NOT NULL DEFAULT '',
    model_id                 text         NOT NULL DEFAULT '',
    requested_model          text         NOT NULL DEFAULT '',
    host_id                  text         NOT NULL DEFAULT '',
    host_key_id              text         NOT NULL DEFAULT '',
    tokens                   jsonb        NOT NULL DEFAULT '{}',
    extras                   jsonb        NOT NULL DEFAULT '{}',
    tags                     jsonb        NOT NULL DEFAULT '{}',
    model                    text         NOT NULL DEFAULT '',
    host                     text         NOT NULL DEFAULT '',
    policy                   text         NOT NULL DEFAULT '',
    provider                 text         NOT NULL DEFAULT '',
    cost_nanos               bigint,
    cost_breakdown           jsonb        NOT NULL DEFAULT '{}',
    pricing                  text         NOT NULL DEFAULT '',
    project_id               text         NOT NULL DEFAULT '',
    project                  text         NOT NULL DEFAULT '',
    team_id                  text         NOT NULL DEFAULT '',
    team                     text         NOT NULL DEFAULT '',
    principal_kind           text         NOT NULL DEFAULT '',
    principal_id             text         NOT NULL DEFAULT '',
    principal                text         NOT NULL DEFAULT '',
    credential_kind          text         NOT NULL DEFAULT '',
    credential_id            text         NOT NULL DEFAULT '',
    relay_key                text         NOT NULL DEFAULT '',
    pool_id                  text         NOT NULL DEFAULT '',
    account_id               text         NOT NULL DEFAULT '',
    refusal                  text         NOT NULL DEFAULT '',
    lane_account_id          text         NOT NULL DEFAULT '',
    via_account_id           text         NOT NULL DEFAULT '',
    session_id               text         NOT NULL DEFAULT '',
    response_id              text         NOT NULL DEFAULT '',
    last_message_id          text         NOT NULL DEFAULT '',
    seq                      bigint,
    request_shape            text         NOT NULL DEFAULT '',
    running_calls            text         NOT NULL DEFAULT ''
)`

// alterTableSQL upgrades a pre-existing table in place — additive columns
// get an idempotent ALTER instead of the fail-fast "drop or rename" error.
var alterTableSQL = []string{
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS tags jsonb NOT NULL DEFAULT '{}'`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS model text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS host text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS policy text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS provider text NOT NULL DEFAULT ''`,
	// cost_nanos is nullable: NULL = unpriced (distinct from a priced $0),
	// matching the upstream_* timing columns' NULL-as-absent convention.
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS cost_nanos bigint`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS cost_breakdown jsonb NOT NULL DEFAULT '{}'`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS pricing text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS project_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS project text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS team_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS team text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS principal_kind text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS principal_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS principal text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS credential_kind text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS credential_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS relay_key text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS pool_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS account_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS refusal text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS lane_account_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS via_account_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS session_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS response_id text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS last_message_id text NOT NULL DEFAULT ''`,
	// seq is nullable: NULL = not sent, distinct from a sent 0.
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS seq bigint`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS request_shape text NOT NULL DEFAULT ''`,
	`ALTER TABLE %s ADD COLUMN IF NOT EXISTS running_calls text NOT NULL DEFAULT ''`,
}

// createIndexSQL maps an index's name suffix to its columns.
var createIndexSQL = []struct{ suffix, columns string }{
	{"_ts_idx", "(ts DESC)"},
	{"_model_idx", "(model_id, ts DESC)"},
	{"_policy_idx", "(policy_id, ts DESC)"},
	{"_project_idx", "(project_id, ts DESC)"},
}

// ensureSchema creates or completes the schema, one pod at a time: a pod that looked for missing columns before another added them would run its ALTER against that pod's index build, and the two deadlock.
func ensureSchema(ctx context.Context, pool *pgxpool.Pool, table string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("usage/postgres: ensure schema: %w", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1, 0))", table+"_schema"); err != nil {
		return fmt.Errorf("usage/postgres: lock schema: %w", err)
	}
	// The caller closes the pool on an error, which releases a lock left behind.
	if err := createSchema(ctx, conn, table); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", table+"_schema"); err != nil {
		return fmt.Errorf("usage/postgres: unlock schema: %w", err)
	}
	return nil
}

// createSchema creates the tables and what they lack, then validates the columns. DDL on an existing table runs only when something is missing: even a no-op ALTER waits for a session index build another pod may be running.
func createSchema(ctx context.Context, conn *pgxpool.Conn, table string) error {
	if _, err := conn.Exec(ctx, fmt.Sprintf(createTableSQL, table)); err != nil {
		return fmt.Errorf("usage/postgres: create table: %w", err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(createSessionsSQL, sessionsTable(table))); err != nil {
		return fmt.Errorf("usage/postgres: create sessions table: %w", err)
	}

	missing, err := missingColumns(ctx, conn, table)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		for _, stmt := range alterTableSQL {
			if _, err := conn.Exec(ctx, fmt.Sprintf(stmt, table)); err != nil {
				return fmt.Errorf("usage/postgres: alter table: %w", err)
			}
		}
		if missing, err = missingColumns(ctx, conn, table); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf(
			"usage/postgres: table %q exists with an incompatible schema (missing columns: %s) — drop or rename it so relay can create the current schema",
			table, strings.Join(missing, ", "))
	}

	for _, idx := range createIndexSQL {
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", table+idx.suffix).Scan(&exists); err != nil {
			return fmt.Errorf("usage/postgres: describe index: %w", err)
		}
		if exists {
			continue
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s %s", table+idx.suffix, table, idx.columns)); err != nil {
			return fmt.Errorf("usage/postgres: create index: %w", err)
		}
	}
	return nil
}

// missingColumns returns the expectedColumns table does not have.
func missingColumns(ctx context.Context, conn *pgxpool.Conn, table string) ([]string, error) {
	rows, err := conn.Query(ctx,
		`SELECT attname::text FROM pg_attribute WHERE attrelid = to_regclass($1) AND attnum > 0 AND NOT attisdropped`, table)
	if err != nil {
		return nil, fmt.Errorf("usage/postgres: describe %s: %w", table, err)
	}
	have, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("usage/postgres: describe %s: %w", table, err)
	}
	var missing []string
	for _, c := range expectedColumns {
		if !slices.Contains(have, c) {
			missing = append(missing, c)
		}
	}
	return missing, nil
}

// Sink is the PostgreSQL-backed implementation of usage.Sink, usage.Reader,
// and usage.Closer.
type Sink struct {
	pool    *pgxpool.Pool
	cfg     Config
	log     *slog.Logger
	dropped atomic.Uint64

	mu     sync.Mutex
	buf    []usage.Event
	stopCh chan struct{}
	doneCh chan struct{}

	stopIndexing context.CancelFunc
	indexingDone chan struct{}
}

// New opens a pgxpool connection, validates the table name, ensures the
// schema exists, and starts the background flush ticker.
func New(ctx context.Context, cfg Config) (*Sink, error) {
	cfg.applyDefaults()

	if !tableNameRe.MatchString(cfg.Table) {
		return nil, fmt.Errorf("usage/postgres: invalid table name %q (must match ^[a-z_][a-z0-9_]*$)", cfg.Table)
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("usage/postgres: parse DSN: %w", err)
	}
	poolCfg.MaxConns = 4
	poolCfg.MinConns = 1

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("usage/postgres: connect: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("usage/postgres: ping: %w", err)
	}

	if err := ensureSchema(pingCtx, pool, cfg.Table); err != nil {
		pool.Close()
		return nil, err
	}

	s := &Sink{
		pool:   pool,
		cfg:    cfg,
		log:    slog.Default(),
		buf:    make([]usage.Event, 0, cfg.BatchSize),
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),

		indexingDone: make(chan struct{}),
	}

	indexCtx, stopIndexing := context.WithCancel(context.Background())
	s.stopIndexing = stopIndexing
	go s.keepIndexing(indexCtx)
	go s.flushLoop()
	return s, nil
}

// Write appends ev to the in-memory buffer. When BatchSize is reached, a
// synchronous flush is triggered inline (caller is the Emitter goroutine,
// not the hot path).
func (s *Sink) Write(ev usage.Event) error {
	s.mu.Lock()
	s.buf = append(s.buf, ev)
	flush := len(s.buf) >= s.cfg.BatchSize
	var batch []usage.Event
	if flush {
		batch = s.buf
		s.buf = make([]usage.Event, 0, s.cfg.BatchSize)
	}
	s.mu.Unlock()

	if flush {
		if err := s.insertBatch(batch); err != nil {
			s.log.Warn("usage/postgres: flush on full batch", "err", err, "dropped", len(batch))
			s.dropped.Add(uint64(len(batch)))
		}
	}
	return nil
}

// Close flushes any remaining buffered events and closes the pool.
func (s *Sink) Close() error {
	close(s.stopCh)
	<-s.doneCh
	s.stopIndexing()
	<-s.indexingDone
	pool := s.pool
	pool.Close()
	return nil
}

// Dropped returns the number of events dropped due to flush errors.
func (s *Sink) Dropped() uint64 {
	return s.dropped.Load()
}

// flushLoop ticks every FlushInterval and flushes the buffer. It also runs
// a daily prune if RetentionDays > 0.
func (s *Sink) flushLoop() {
	defer close(s.doneCh)

	ticker := time.NewTicker(s.cfg.FlushInterval)
	defer ticker.Stop()

	// Prune at a distinct interval; daily is fine but we start after first
	// flush to avoid delaying startup.
	var lastPrune time.Time

	for {
		select {
		case <-s.stopCh:
			s.flushOnce()
			return
		case <-ticker.C:
			s.flushOnce()
			if s.cfg.RetentionDays > 0 {
				if time.Since(lastPrune) > 24*time.Hour {
					s.prune()
					lastPrune = time.Now()
				}
			}
		}
	}
}

func (s *Sink) flushOnce() {
	s.mu.Lock()
	if len(s.buf) == 0 {
		s.mu.Unlock()
		return
	}
	batch := s.buf
	s.buf = make([]usage.Event, 0, s.cfg.BatchSize)
	s.mu.Unlock()

	if err := s.insertBatch(batch); err != nil {
		s.log.Warn("usage/postgres: flush", "err", err, "dropped", len(batch))
		s.dropped.Add(uint64(len(batch)))
	}
}

func (s *Sink) prune() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cutoff := time.Now().UTC().AddDate(0, 0, -s.cfg.RetentionDays)
	// One transaction, so a session loses its entry together with its last record.
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE ts < $1", s.cfg.Table), cutoff); err != nil {
			return err
		}
		return pruneSessions(ctx, tx, s.cfg.Table, cutoff)
	})
	if err != nil {
		s.log.Warn("usage/postgres: prune", "err", err)
	}
}

// insertBatch copies events into Postgres using the binary COPY protocol.
func (s *Sink) insertBatch(events []usage.Event) error {
	if len(events) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	rows := make([][]any, 0, len(events))
	for _, ev := range events {
		// Nil maps marshal as JSON null; default to {} so jsonb_each_text is safe.
		tokens := ev.Tokens
		if tokens == nil {
			tokens = sdkusage.Tokens{}
		}
		extras := ev.Extras
		if extras == nil {
			extras = map[string]string{}
		}
		tags := ev.Tags
		if tags == nil {
			tags = map[string]string{}
		}
		tokensJSON, err := json.Marshal(tokens)
		if err != nil {
			tokensJSON = []byte("{}")
		}
		extrasJSON, err := json.Marshal(extras)
		if err != nil {
			extrasJSON = []byte("{}")
		}
		tagsJSON, err := json.Marshal(tags)
		if err != nil {
			tagsJSON = []byte("{}")
		}
		costBkdn := ev.CostBreakdown
		if costBkdn == nil {
			costBkdn = map[string]int64{}
		}
		costBkdnJSON, err := json.Marshal(costBkdn)
		if err != nil {
			costBkdnJSON = []byte("{}")
		}

		var upStart, upRespStart, upRespEnd *int64
		if ev.Upstream != nil {
			s1, s2, s3 := ev.Upstream.Start, ev.Upstream.ResponseStart, ev.Upstream.ResponseEnd
			upStart, upRespStart, upRespEnd = &s1, &s2, &s3
		}

		rows = append(rows, []any{
			ev.RequestID,
			ev.Source,
			ev.Timestamp,
			int16(ev.Status),
			ev.DurationMs,
			ev.Streamed,
			ev.FinishReason,
			int16(ev.Attempts),
			ev.ErrorKind,
			ev.ErrorMessage,
			upStart,
			upRespStart,
			upRespEnd,
			ev.RelayKeyHash,
			ev.PolicyID,
			ev.ModelID,
			ev.RequestedModel,
			ev.HostID,
			ev.HostKeyID,
			tokensJSON,
			extrasJSON,
			tagsJSON,
			ev.Model,
			ev.Host,
			ev.Policy,
			ev.Provider,
			ev.CostNanos,
			costBkdnJSON,
			ev.Pricing,
			ev.ProjectID,
			ev.Project,
			ev.TeamID,
			ev.Team,
			ev.PrincipalKind,
			ev.PrincipalID,
			ev.Principal,
			ev.CredentialKind,
			ev.CredentialID,
			ev.RelayKey,
			ev.PoolID,
			ev.AccountID,
			ev.Refusal,
			ev.LaneAccountID,
			ev.ViaAccountID,
			ev.SessionID,
			ev.ResponseID,
			ev.LastMessageID,
			ev.Seq,
			ev.RequestShape,
			usage.EncodeRunningCalls(ev.RunningCalls),
		})
	}

	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{s.cfg.Table}, expectedColumns, pgx.CopyFromRows(rows)); err != nil {
			return fmt.Errorf("copy from: %w", err)
		}
		return upsertSessions(ctx, tx, s.cfg.Table, usage.SessionEntries(events))
	})
}

// Events returns raw usage events matching q, newest-first.
func (s *Sink) Events(ctx context.Context, q usage.EventQuery) ([]usage.Event, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = usage.DefaultEventLimit
	}
	if limit > usage.MaxEventLimit {
		limit = usage.MaxEventLimit
	}

	where, args := s.query().Events(q)
	sql := fmt.Sprintf(
		`SELECT request_id, source, ts, status, duration_ms, streamed,
		        finish_reason, attempts, error_kind, error_message,
		        upstream_start, upstream_response_start, upstream_response_end,
		        relay_key_hash, policy_id, model_id, requested_model,
		        host_id, host_key_id, tokens, extras, tags,
		        model, host, policy,
		        provider, cost_nanos, cost_breakdown, pricing,
		        project_id, project, team_id, team,
		        principal_kind, principal_id, principal,
		        credential_kind, credential_id, relay_key,
		        pool_id, account_id, refusal, lane_account_id, via_account_id,
		        session_id, response_id, last_message_id, seq, request_shape
		 FROM %s%s ORDER BY %s LIMIT %d`,
		s.cfg.Table, where, s.query().EventOrder(q), limit,
	)

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("usage/postgres: events query: %w", err)
	}
	defer rows.Close()

	var events []usage.Event
	for rows.Next() {
		var (
			ev          usage.Event
			status      int16
			attempts    int16
			upStart     *int64
			upRespStart *int64
			upRespEnd   *int64
			tokensJSON  []byte
			extrasJSON  []byte
			tagsJSON    []byte
			costNanos   *int64
			costJSON    []byte
		)
		if err := rows.Scan(
			&ev.RequestID,
			&ev.Source,
			&ev.Timestamp,
			&status,
			&ev.DurationMs,
			&ev.Streamed,
			&ev.FinishReason,
			&attempts,
			&ev.ErrorKind,
			&ev.ErrorMessage,
			&upStart,
			&upRespStart,
			&upRespEnd,
			&ev.RelayKeyHash,
			&ev.PolicyID,
			&ev.ModelID,
			&ev.RequestedModel,
			&ev.HostID,
			&ev.HostKeyID,
			&tokensJSON,
			&extrasJSON,
			&tagsJSON,
			&ev.Model,
			&ev.Host,
			&ev.Policy,
			&ev.Provider,
			&costNanos,
			&costJSON,
			&ev.Pricing,
			&ev.ProjectID,
			&ev.Project,
			&ev.TeamID,
			&ev.Team,
			&ev.PrincipalKind,
			&ev.PrincipalID,
			&ev.Principal,
			&ev.CredentialKind,
			&ev.CredentialID,
			&ev.RelayKey,
			&ev.PoolID,
			&ev.AccountID,
			&ev.Refusal,
			&ev.LaneAccountID,
			&ev.ViaAccountID,
			&ev.SessionID,
			&ev.ResponseID,
			&ev.LastMessageID,
			&ev.Seq,
			&ev.RequestShape,
		); err != nil {
			return nil, fmt.Errorf("usage/postgres: scan event: %w", err)
		}
		ev.Status = int(status)
		ev.Attempts = int(attempts)

		if upStart != nil {
			ev.Upstream = &sdkusage.UpstreamTiming{
				Start:         *upStart,
				ResponseStart: *upRespStart,
				ResponseEnd:   *upRespEnd,
			}
		}

		if len(tokensJSON) > 0 {
			var tokens map[string]int64
			_ = json.Unmarshal(tokensJSON, &tokens)
			ev.Tokens = sdkusage.Tokens(tokens)
		}
		if len(extrasJSON) > 0 {
			var extras map[string]string
			_ = json.Unmarshal(extrasJSON, &extras)
			ev.Extras = extras
		}
		if len(tagsJSON) > 0 {
			var tags map[string]string
			_ = json.Unmarshal(tagsJSON, &tags)
			if len(tags) > 0 {
				ev.Tags = tags
			}
		}
		ev.CostNanos = costNanos
		if costNanos != nil && len(costJSON) > 0 {
			var bkdn map[string]int64
			_ = json.Unmarshal(costJSON, &bkdn)
			if len(bkdn) > 0 {
				ev.CostBreakdown = bkdn
			}
		}

		events = append(events, ev)
	}
	return events, rows.Err()
}
