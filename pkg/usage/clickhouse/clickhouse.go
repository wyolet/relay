package clickhouse

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/wyolet/relay/pkg/chttl"
	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/wal"
	sdkusage "github.com/wyolet/relay/sdk/usage"
)

// Compile-time interface assertions.
var _ usage.Sink = (*Sink)(nil)
var _ usage.BatchWriter = (*Sink)(nil)
var _ usage.Reader = (*Sink)(nil)
var _ usage.Closer = (*Sink)(nil)

// Config holds all tunables for the ClickHouse sink.
type Config struct {
	// DSN is the ClickHouse connection string (clickhouse://host:port/db).
	DSN string

	// RetentionDays is the row TTL in days; 0 keeps rows forever.
	RetentionDays int

	// WALDir is the directory for WAL segment files.
	WALDir string

	// MaxLines is the number of events per WAL segment before rotation.
	// Default 10000.
	MaxLines int

	// FlushInterval is how often the background goroutine rotates and
	// flushes pending segments. Default 10s.
	FlushInterval time.Duration

	// MaxSegments caps how many pending segment files may accumulate on
	// disk. When exceeded, the oldest segments are dropped and counted in
	// Dropped(). Default 1024.
	MaxSegments int
}

func (c *Config) applyDefaults() {
	if c.MaxLines <= 0 {
		c.MaxLines = 10_000
	}
	if c.FlushInterval <= 0 {
		c.FlushInterval = 10 * time.Second
	}
	if c.MaxSegments <= 0 {
		c.MaxSegments = 1024
	}
}

const chTable = "usage_events"

var createTableSQL = `CREATE TABLE IF NOT EXISTS usage_events (
    request_id               String                      CODEC(ZSTD),
    source                   LowCardinality(String),
    ts                       DateTime64(9, 'UTC')        CODEC(DoubleDelta),
    status                   UInt16,
    duration_ms              Int64,
    streamed                 UInt8,
    finish_reason            LowCardinality(String),
    attempts                 UInt16,
    error_kind               LowCardinality(String),
    error_message            String                      CODEC(ZSTD),
    upstream_start           Int64,
    upstream_response_start  Int64,
    upstream_response_end    Int64,
    relay_key_hash           String,
    policy_id                String,
    model_id                 String,
    requested_model          LowCardinality(String),
    host_id                  String,
    host_key_id              String,
    tokens                   Map(LowCardinality(String), Int64) CODEC(ZSTD(1)),
    extras                   Map(LowCardinality(String), String),
    tags                     Map(LowCardinality(String), String),
    model                    LowCardinality(String),
    host                     LowCardinality(String),
    policy                   LowCardinality(String),
    provider                 LowCardinality(String),
    cost_nanos               Int64 DEFAULT -1,
    cost_breakdown           Map(LowCardinality(String), Int64) CODEC(ZSTD(1)),
    pricing                  LowCardinality(String),
    project_id               String,
    project                  LowCardinality(String),
    team_id                  String,
    team                     LowCardinality(String),
    principal_kind           LowCardinality(String),
    principal_id             String,
    principal                LowCardinality(String),
    credential_kind          LowCardinality(String),
    credential_id            String,
    relay_key                LowCardinality(String),
    pool_id                  String,
    account_id               String,
    refusal                  LowCardinality(String),
    lane_account_id          String,
    via_account_id           String
) ENGINE = MergeTree
PARTITION BY toYYYYMMDD(ts)
ORDER BY (ts, model_id, policy_id)`

// insertColumns is the column list insertBatch writes, in insertValues
// order. Naming the columns lets a writer one version behind keep inserting
// into a table a newer relay has added defaulted columns to. ensureSchema
// also uses it to detect a pre-existing incompatible table.
var insertColumns = []string{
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
}

var insertSQL = "INSERT INTO " + chTable + " (" + strings.Join(insertColumns, ", ") + ")"

// alterTableSQL upgrades a pre-existing table in place — additive columns
// get an idempotent ALTER instead of the fail-fast "drop or rename" error.
var alterTableSQL = []string{
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS tags Map(LowCardinality(String), String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS model LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS host LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS policy LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS provider LowCardinality(String)`,
	// Sentinel -1 = unpriced (cost is never negative), mirroring the
	// upstream_* timing sentinel — pre-cost rows read back as unpriced.
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS cost_nanos Int64 DEFAULT -1`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS cost_breakdown Map(LowCardinality(String), Int64)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS pricing LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS project_id String`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS project LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS team_id String`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS team LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS principal_kind LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS principal_id String`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS principal LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS credential_kind LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS credential_id String`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS relay_key LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS pool_id String`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS account_id String`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS refusal LowCardinality(String)`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS lane_account_id String`,
	`ALTER TABLE usage_events ADD COLUMN IF NOT EXISTS via_account_id String`,
	// Scoped reads (one project's events, one team's, one key's) filter on
	// columns the ORDER BY does not lead with, so without a skip index every
	// partition in the window is read.
	`ALTER TABLE usage_events ADD INDEX IF NOT EXISTS idx_project_id project_id TYPE bloom_filter GRANULARITY 4`,
	`ALTER TABLE usage_events ADD INDEX IF NOT EXISTS idx_team_id team_id TYPE bloom_filter GRANULARITY 4`,
	`ALTER TABLE usage_events ADD INDEX IF NOT EXISTS idx_relay_key_hash relay_key_hash TYPE bloom_filter GRANULARITY 4`,
	`ALTER TABLE usage_events ADD INDEX IF NOT EXISTS idx_lane_account_id lane_account_id TYPE bloom_filter GRANULARITY 4`,
}

// ensureSchema creates the table if absent, then verifies its columns match
// what insertBatch writes. CREATE TABLE IF NOT EXISTS is a silent no-op
// against a pre-existing table (e.g. an older usage_events schema), which
// would make every insert fail forever. Rather than auto-drop (destructive),
// fail fast with an actionable error so the operator resolves it.
func ensureSchema(ctx context.Context, conn clickhouse.Conn, retentionDays int) error {
	if err := conn.Exec(ctx, createTableSQL); err != nil {
		return fmt.Errorf("usage/clickhouse: create table: %w", err)
	}

	for _, stmt := range alterTableSQL {
		if err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("usage/clickhouse: alter table: %w", err)
		}
	}

	rows, err := conn.Query(ctx,
		"SELECT name FROM system.columns WHERE database = currentDatabase() AND table = ?", chTable)
	if err != nil {
		return fmt.Errorf("usage/clickhouse: describe %s: %w", chTable, err)
	}
	defer rows.Close()

	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("usage/clickhouse: scan column: %w", err)
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}

	var missing []string
	for _, c := range insertColumns {
		if !have[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf(
			"usage/clickhouse: table %q exists with an incompatible schema (missing columns: %s) — drop or rename it (or point RELAY_CH_DSN at a fresh database) so relay can create the current schema",
			chTable, strings.Join(missing, ", "))
	}
	return chttl.Apply(ctx, conn, chTable, "ts", retentionDays)
}

// Sink is the ClickHouse-backed implementation of usage.Sink, usage.Reader,
// and usage.Closer.
type Sink struct {
	conn clickhouse.Conn
	// native holds one inserter per WAL flush worker, since a ch-go client
	// serves one query at a time. Nil for an HTTP DSN, whose inserts go
	// through conn's pool.
	native chan *nativeInserter
	wal    *wal.Writer[usage.Event]
	log    *slog.Logger
}

// New opens a ClickHouse connection, ensures the schema exists, constructs
// the WAL segment queue, and drains any segments left from a previous run.
func New(cfg Config) (*Sink, error) { return new(Builder).Build(cfg) }

func (b *Builder) Build(cfg Config) (*Sink, error) {
	cfg.applyDefaults()

	opts, err := clickhouse.ParseDSN(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("usage/clickhouse: parse DSN: %w", err)
	}
	opts.MaxOpenConns = 4
	opts.MaxIdleConns = 2
	opts.ConnMaxLifetime = time.Hour
	// zstd unless the DSN sets compress= explicitly: consecutive agent
	// requests repeat long prefixes, so block compression on batched
	// inserts cuts relay→CH bandwidth sharply.
	if opts.Compression == nil {
		opts.Compression = &clickhouse.Compression{Method: clickhouse.CompressionZSTD}
	}

	// Server-side async insert: CH coalesces concurrent INSERTs into larger
	// MergeTree parts, avoiding one-part-per-INSERT merge amplification.
	// wait_for_async_insert=1 preserves back-pressure / error visibility.
	if opts.Settings == nil {
		opts.Settings = clickhouse.Settings{}
	}
	opts.Settings["async_insert"] = 1
	opts.Settings["wait_for_async_insert"] = 1

	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("usage/clickhouse: open: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := conn.Ping(pingCtx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("usage/clickhouse: ping: %w", err)
	}

	if err := ensureSchema(pingCtx, conn, cfg.RetentionDays); err != nil {
		_ = conn.Close()
		return nil, err
	}

	s := &Sink{
		conn: conn,
		log:  slog.Default(),
	}
	if opts.Protocol == clickhouse.Native {
		var database string
		if err := conn.QueryRow(pingCtx, "SELECT currentDatabase()").Scan(&database); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("usage/clickhouse: current database: %w", err)
		}
		s.native = make(chan *nativeInserter, flushWorkers)
		for range flushWorkers {
			s.native <- newNativeInserter(opts, database)
		}
	}

	s.wal, err = b.stream.Open(walConfig(cfg, s.log), s.insertBatch)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	return s, nil
}

// Write appends ev to the WAL. The call returns as soon as the event is
// durable on the local filesystem; CH delivery is asynchronous.
func (s *Sink) Write(ev usage.Event) error {
	return s.wal.Write(ev)
}

// WriteBatch appends evs to the WAL with one flush to disk.
func (s *Sink) WriteBatch(evs []usage.Event) error {
	return s.wal.WriteBatch(evs)
}

// Close flushes the WAL and closes the ClickHouse connection.
func (s *Sink) Close() error {
	if err := s.wal.Close(); err != nil {
		s.log.Warn("usage/clickhouse: wal close", "err", err)
	}
	// After shutdown or handoff no flush holds an old inserter.
	for range cap(s.native) {
		(<-s.native).close()
	}
	return s.conn.Close()
}

// Dropped returns the number of events dropped due to WAL maxSegments cap.
func (s *Sink) Dropped() uint64 {
	return s.wal.Dropped()
}

// insertBatch is the flushFn injected into the segmentQueue. It performs a
// single CH batch insert for all events in the slice.
func (s *Sink) insertBatch(events []usage.Event) error {
	if len(events) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if s.native != nil {
		n := <-s.native
		defer func() { s.native <- n }()
		return n.insert(ctx, events)
	}
	batch, err := s.conn.PrepareBatch(ctx, insertSQL)
	if err != nil {
		return fmt.Errorf("prepare batch: %w", err)
	}

	for _, ev := range events {
		if err := batch.Append(insertValues(ev)...); err != nil {
			return fmt.Errorf("append row: %w", err)
		}
	}

	return batch.Send()
}

// insertValues returns ev's column values in insertColumns order, for the
// HTTP protocol's row-wise batch.
func insertValues(ev usage.Event) []any {
	// Sentinel -1 means "no upstream timing available" in Int64 columns.
	var upStart, upRespStart, upRespEnd int64 = -1, -1, -1
	if ev.Upstream != nil {
		upStart = ev.Upstream.Start
		upRespStart = ev.Upstream.ResponseStart
		upRespEnd = ev.Upstream.ResponseEnd
	}

	tokens := map[string]int64(ev.Tokens)
	if tokens == nil {
		tokens = map[string]int64{}
	}
	extras := ev.Extras
	if extras == nil {
		extras = map[string]string{}
	}
	tags := ev.Tags
	if tags == nil {
		tags = map[string]string{}
	}

	streamed := uint8(0)
	if ev.Streamed {
		streamed = 1
	}

	// Sentinel -1 = unpriced (cost is never negative; a priced $0 stays 0).
	costNanos := int64(-1)
	if ev.CostNanos != nil {
		costNanos = *ev.CostNanos
	}
	costBreakdown := ev.CostBreakdown
	if costBreakdown == nil {
		costBreakdown = map[string]int64{}
	}

	return []any{
		ev.RequestID,
		ev.Source,
		ev.Timestamp,
		uint16(ev.Status),
		ev.DurationMs,
		streamed,
		ev.FinishReason,
		uint16(ev.Attempts),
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
		tokens,
		extras,
		tags,
		ev.Model,
		ev.Host,
		ev.Policy,
		ev.Provider,
		costNanos,
		costBreakdown,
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
	}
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

	where, args := buildWhere(q, allRows)

	sql := fmt.Sprintf(
		"SELECT request_id, source, ts, status, duration_ms, streamed, finish_reason, attempts, error_kind, error_message, upstream_start, upstream_response_start, upstream_response_end, relay_key_hash, policy_id, model_id, requested_model, host_id, host_key_id, tokens, extras, tags, model, host, policy, provider, cost_nanos, cost_breakdown, pricing, project_id, project, team_id, team, principal_kind, principal_id, principal, credential_kind, credential_id, relay_key, pool_id, account_id, refusal, lane_account_id, via_account_id FROM %s%s ORDER BY ts DESC, request_id DESC LIMIT %d",
		chTable, where, limit,
	)

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("usage/clickhouse: events query: %w", err)
	}
	defer rows.Close()

	var events []usage.Event
	for rows.Next() {
		var (
			ev          usage.Event
			streamed    uint8
			status      uint16
			attempts    uint16
			upStart     int64
			upRespStart int64
			upRespEnd   int64
			tokens      map[string]int64
			extras      map[string]string
			tags        map[string]string
			costNanos   int64
			costBkdn    map[string]int64
		)
		if err := rows.Scan(
			&ev.RequestID,
			&ev.Source,
			&ev.Timestamp,
			&status,
			&ev.DurationMs,
			&streamed,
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
			&tokens,
			&extras,
			&tags,
			&ev.Model,
			&ev.Host,
			&ev.Policy,
			&ev.Provider,
			&costNanos,
			&costBkdn,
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
		); err != nil {
			return nil, fmt.Errorf("usage/clickhouse: scan event: %w", err)
		}
		ev.Status = int(status)
		ev.Streamed = streamed == 1
		ev.Attempts = int(attempts)
		ev.Tokens = sdkusage.Tokens(tokens)
		ev.Extras = extras
		if len(tags) > 0 {
			ev.Tags = tags
		}
		if upStart != -1 {
			ev.Upstream = &sdkusage.UpstreamTiming{
				Start:         upStart,
				ResponseStart: upRespStart,
				ResponseEnd:   upRespEnd,
			}
		}
		if costNanos >= 0 {
			ev.CostNanos = &costNanos
			if len(costBkdn) > 0 {
				ev.CostBreakdown = costBkdn
			}
		}
		events = append(events, ev)
	}
	return events, rows.Err()
}

// rowSet is which rows a query reads: an event listing every row, an aggregate (Summary/TimeSeries/Facet) the rows usage.Event.Aggregated keeps.
type rowSet int

const (
	allRows rowSet = iota
	usageRows
	usageAndRefusals
)

// aggregateRows is the row set of an aggregate over q grouped by groupBy (usage.CountsRefused).
func aggregateRows(q usage.EventQuery, groupBy string) rowSet {
	if usage.CountsRefused(q, groupBy) {
		return usageAndRefusals
	}
	return usageRows
}

// buildWhere generates the WHERE clause and positional args for an EventQuery.
// An aggregate's row set excludes LogOnly events — pre-upstream rejections,
// status 0 + error_kind — which belong to the logs view, not usage stats,
// except relay refusals when it counts them. Event listings keep them all.
func buildWhere(q usage.EventQuery, rows rowSet) (string, []any) {
	var clauses []string
	var args []any

	in := func(col string, vals []string) {
		if len(vals) == 0 {
			return
		}
		ph := make([]string, len(vals))
		for i, v := range vals {
			ph[i] = "?"
			args = append(args, v)
		}
		clauses = append(clauses, col+" IN ("+strings.Join(ph, ",")+")")
	}

	// Lower bound: From if set, else relative Since. Upper bound: To.
	if !q.From.IsZero() {
		clauses = append(clauses, "ts >= ?")
		args = append(args, q.From)
	} else if q.Since > 0 {
		clauses = append(clauses, fmt.Sprintf("ts >= now() - INTERVAL %d SECOND", int64(q.Since.Seconds())))
	}
	if !q.To.IsZero() {
		clauses = append(clauses, "ts <= ?")
		args = append(args, q.To)
	}
	if !q.Before.IsZero() {
		clauses = append(clauses, "ts < ?")
		args = append(args, q.Before)
	}
	if !q.CursorTS.IsZero() {
		clauses = append(clauses, "(ts, request_id) < (?, ?)")
		args = append(args, q.CursorTS, q.CursorID)
	}
	if q.RequestID != "" {
		clauses = append(clauses, "request_id = ?")
		args = append(args, q.RequestID)
	}
	// Read scope is a disjunction, not another IN filter: the caller's
	// projects OR their own traffic.
	if len(q.ScopeProjectID) > 0 || len(q.ScopeRelayKeyHash) > 0 || len(q.ScopePrincipalID) > 0 {
		scopeIn := func(col string, vals []string) string {
			if len(vals) == 0 {
				return ""
			}
			ph := make([]string, len(vals))
			for i, v := range vals {
				ph[i] = "?"
				args = append(args, v)
			}
			return col + " IN (" + strings.Join(ph, ",") + ")"
		}
		var or []string
		for _, c := range []string{
			scopeIn("project_id", q.ScopeProjectID),
			scopeIn("relay_key_hash", q.ScopeRelayKeyHash),
			scopeIn("principal_id", q.ScopePrincipalID),
		} {
			if c != "" {
				or = append(or, c)
			}
		}
		clauses = append(clauses, "("+strings.Join(or, " OR ")+")")
	}
	in("relay_key_hash", q.RelayKeyHash)
	in("policy_id", q.PolicyID)
	in("pool_id", q.PoolID)
	in("account_id", q.AccountID)
	in("lane_account_id", q.LaneAccountID)
	in("via_account_id", q.ViaAccountID)
	in("project_id", q.ProjectID)
	in("team_id", q.TeamID)
	in("principal_id", q.PrincipalID)
	in("model_id", q.ModelID)
	in("host_id", q.HostID)
	in("source", q.Source)
	in("finish_reason", q.FinishReason)
	in("error_kind", q.ErrorKind)
	in("refusal", q.Refusal)
	if q.StatusMin > 0 {
		clauses = append(clauses, "status >= ?")
		args = append(args, uint16(q.StatusMin))
	}
	if q.StatusMax > 0 {
		clauses = append(clauses, "status <= ?")
		args = append(args, uint16(q.StatusMax))
	}
	if len(q.Status) > 0 {
		ph := make([]string, len(q.Status))
		for i, v := range q.Status {
			ph[i] = "?"
			args = append(args, uint16(v))
		}
		clauses = append(clauses, "status IN ("+strings.Join(ph, ",")+")")
	}
	in("host_key_id", q.HostKeyID)
	in("requested_model", q.RequestedModel)
	in("model", q.Model)
	in("host", q.Host)
	in("policy", q.Policy)
	in("provider", q.Provider)
	in("relay_key", q.RelayKey)
	for _, k := range sortedTagKeys(q.Tags) {
		vals := q.Tags[k]
		if len(vals) == 0 {
			continue
		}
		args = append(args, k)
		ph := make([]string, len(vals))
		for i, v := range vals {
			ph[i] = "?"
			args = append(args, v)
		}
		clauses = append(clauses, "tags[?] IN ("+strings.Join(ph, ",")+")")
	}
	if q.Streamed != nil {
		v := uint8(0)
		if *q.Streamed {
			v = 1
		}
		clauses = append(clauses, "streamed = ?")
		args = append(args, v)
	}
	if q.ErrorsOnly != nil {
		if *q.ErrorsOnly {
			clauses = append(clauses, "(status >= 400 OR error_kind != '')")
		} else {
			clauses = append(clauses, "(status < 400 AND error_kind = '')")
		}
	}
	if q.AttemptsMin > 0 {
		clauses = append(clauses, "attempts >= ?")
		args = append(args, uint16(q.AttemptsMin))
	}
	if q.DurationMsMin > 0 {
		clauses = append(clauses, "duration_ms >= ?")
		args = append(args, q.DurationMsMin)
	}
	if q.DurationMsMax > 0 {
		clauses = append(clauses, "duration_ms <= ?")
		args = append(args, q.DurationMsMax)
	}
	if q.TTFTMsMin > 0 || q.TTFTMsMax > 0 {
		// Sentinel -1 means no upstream timing; exclude those rows.
		clauses = append(clauses, "upstream_response_start >= 0")
		if q.TTFTMsMin > 0 {
			clauses = append(clauses, "intDiv(upstream_response_start, 1000) >= ?")
			args = append(args, q.TTFTMsMin)
		}
		if q.TTFTMsMax > 0 {
			clauses = append(clauses, "intDiv(upstream_response_start, 1000) <= ?")
			args = append(args, q.TTFTMsMax)
		}
	}
	if q.Q != "" {
		needle := "%" + q.Q + "%"
		clauses = append(clauses, "(request_id ILIKE ? OR model_id ILIKE ? OR requested_model ILIKE ? OR source ILIKE ?)")
		args = append(args, needle, needle, needle, needle)
	}

	// Mirrors usage.Event.Aggregated.
	switch rows {
	case usageRows:
		clauses = append(clauses, "refusal = '' AND NOT (status = 0 AND error_kind != '')")
	case usageAndRefusals:
		clauses = append(clauses, "NOT (status = 0 AND error_kind != '' AND refusal = '')")
	}

	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// sortedTagKeys gives the tag filter a deterministic clause order (map
// iteration is randomized).
func sortedTagKeys(tags map[string][]string) []string {
	if len(tags) == 0 {
		return nil
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
