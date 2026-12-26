//go:build integration

// Live PostgreSQL round-trip smoke. Runs only with -tags=integration AND
// RELAY_TEST_PG_DSN set (else skipped). Validates schema DDL, CopyFrom column
// mapping, and reader SQL against a real server.
//
//	RELAY_TEST_PG_DSN=postgres://user:pass@host/db \
//	  go test -tags=integration ./pkg/usage/postgres/ -run Integration -v

package postgres

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/wyolet/relay/pkg/usage"
	sdkusage "github.com/wyolet/relay/sdk/usage"
)

func costPtr(n int64) *int64 { return &n }

func TestIntegration_RoundTrip(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL smoke")
	}

	ctx := context.Background()

	// The table lives on a database other runs may share.
	table := fmt.Sprintf("usage_events_smoke_%d", time.Now().UnixNano())
	s, err := New(ctx, Config{
		DSN:           dsn,
		RetentionDays: 90,
		FlushInterval: 200 * time.Millisecond,
		Table:         table,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() {
		_, _ = s.pool.Exec(ctx, "DROP TABLE IF EXISTS "+table)
		s.Close()
	}()

	// Unique marker so repeated runs don't interfere.
	marker := "smoke-" + time.Now().Format("20060102T150405.000000000")
	now := time.Now().UTC().Truncate(time.Microsecond)

	events := []usage.Event{
		{
			RequestID: marker + "-1", Source: "pipeline", Timestamp: now,
			Status: 200, DurationMs: 123, Streamed: true, FinishReason: "stop",
			Attempts: 1, ModelID: marker, PolicyID: "p1",
			Upstream: &sdkusage.UpstreamTiming{Start: 100, ResponseStart: 200, ResponseEnd: 300},
			Tokens:   sdkusage.Tokens{"input": 10, "output": 5},
			Extras:   map[string]string{"client_ip": "1.2.3.4"},
			Tags:     map[string]string{"session_id": "s1", "leg": "bytepass"},
			Model:    "gpt-4o", Host: "openai", Policy: "default",
			Provider: "openai", Pricing: "openai-gpt-4o", RelayKey: "indexer-prod",
			CostNanos:     costPtr(7_500_000),
			CostBreakdown: map[string]int64{"tokens.input": 5_000_000, "tokens.output": 2_500_000},
		},
		{
			RequestID: marker + "-2", Source: "pipeline", Timestamp: now.Add(time.Second),
			Status: 500, DurationMs: 50, ModelID: marker, PolicyID: "p1",
			ErrorKind: "upstream_5xx",
			Tags:      map[string]string{"session_id": "s1", "leg": "translate"},
			Model:     "gpt-4o", Host: "azure", Policy: "default",
			Provider: "openai",
		},
	}
	for _, ev := range events {
		if err := s.Write(ev); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}

	// Wait for flush tick.
	q := usage.EventQuery{Since: time.Hour, ModelID: []string{marker}, Limit: 10}
	var got []usage.Event
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, err = s.Events(ctx, q)
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		if len(got) == 2 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 events back, got %d", len(got))
	}

	// Newest-first.
	if got[0].RequestID != marker+"-2" || got[1].RequestID != marker+"-1" {
		t.Fatalf("not newest-first: %s, %s", got[0].RequestID, got[1].RequestID)
	}

	e1 := got[1]
	if e1.Status != 200 || e1.DurationMs != 123 || !e1.Streamed || e1.FinishReason != "stop" {
		t.Fatalf("scalar round-trip mismatch: %+v", e1)
	}
	if e1.Upstream == nil || e1.Upstream.ResponseEnd != 300 {
		t.Fatalf("upstream round-trip mismatch: %+v", e1.Upstream)
	}
	if e1.Tokens["input"] != 10 || e1.Tokens["output"] != 5 {
		t.Fatalf("tokens round-trip mismatch: %+v", e1.Tokens)
	}
	if e1.Extras["client_ip"] != "1.2.3.4" {
		t.Fatalf("extras round-trip mismatch: %+v", e1.Extras)
	}
	if e1.Tags["session_id"] != "s1" || e1.Tags["leg"] != "bytepass" {
		t.Fatalf("tags round-trip mismatch: %+v", e1.Tags)
	}
	if e1.Model != "gpt-4o" || e1.Host != "openai" || e1.Policy != "default" {
		t.Fatalf("slug round-trip mismatch: %+v", e1)
	}
	if e1.Provider != "openai" || e1.Pricing != "openai-gpt-4o" {
		t.Fatalf("provider/pricing round-trip mismatch: %+v", e1)
	}
	if e1.RelayKey != "indexer-prod" || got[0].RelayKey != "" {
		t.Fatalf("relay_key round-trip mismatch: %q / %q", e1.RelayKey, got[0].RelayKey)
	}
	if e1.CostNanos == nil || *e1.CostNanos != 7_500_000 ||
		e1.CostBreakdown["tokens.input"] != 5_000_000 || e1.CostBreakdown["tokens.output"] != 2_500_000 {
		t.Fatalf("cost round-trip mismatch: %+v", e1)
	}
	if got[0].CostNanos != nil {
		t.Fatalf("event-2 is unpriced; NULL must map to nil, got %+v", got[0].CostNanos)
	}
	if got[0].Upstream != nil {
		t.Fatalf("event-2 had no upstream timing; want nil, got %+v", got[0].Upstream)
	}

	// Summary aggregation.
	res, err := s.Summary(ctx, usage.SummaryQuery{
		EventQuery: q, GroupBy: "model_id",
	})
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("want 1 group, got %d", len(res.Rows))
	}
	row := res.Rows[0]
	if row.Group["model_id"] != marker {
		t.Fatalf("group key: %+v", row.Group)
	}
	if row.Requests != 2 || row.ErrorCount != 1 {
		t.Fatalf("requests/errors: %d/%d", row.Requests, row.ErrorCount)
	}
	if row.Tokens["input"] != 10 || row.Tokens["output"] != 5 {
		t.Fatalf("summary tokens: %+v", row.Tokens)
	}
	if row.DurationMs.P50 <= 0 {
		t.Fatalf("p50 not computed: %+v", row.DurationMs)
	}
	if row.TTFTMs == nil {
		t.Fatal("summary ttft_ms: want stats (one event has upstream timing), got nil")
	}
	if row.CostNanos != 7_500_000 || row.Unpriced != 1 {
		t.Fatalf("summary cost: cost=%d unpriced=%d", row.CostNanos, row.Unpriced)
	}

	// New group dimension: error_kind splits the error row from the success.
	byErr, err := s.Summary(ctx, usage.SummaryQuery{EventQuery: q, GroupBy: "error_kind"})
	if err != nil {
		t.Fatalf("Summary by error_kind: %v", err)
	}
	if len(byErr.Rows) != 2 {
		t.Fatalf("error_kind groups: want 2 (\"\" + upstream_5xx), got %+v", byErr.Rows)
	}

	// Slug dimensions: group by the denormalized host slug; filter on it.
	byHost, err := s.Summary(ctx, usage.SummaryQuery{EventQuery: q, GroupBy: "host"})
	if err != nil {
		t.Fatalf("Summary by host: %v", err)
	}
	if len(byHost.Rows) != 2 {
		t.Fatalf("host groups: want 2 (openai + azure), got %+v", byHost.Rows)
	}

	// Provider: both events share one provider slug; group + filter on it.
	byProv, err := s.Summary(ctx, usage.SummaryQuery{EventQuery: q, GroupBy: "provider"})
	if err != nil {
		t.Fatalf("Summary by provider: %v", err)
	}
	if len(byProv.Rows) != 1 || byProv.Rows[0].Group["provider"] != "openai" {
		t.Fatalf("provider groups: %+v", byProv.Rows)
	}
	pvq := q
	pvq.Provider = []string{"openai"}
	provFiltered, err := s.Events(ctx, pvq)
	if err != nil || len(provFiltered) != 2 {
		t.Fatalf("provider filter: err=%v rows=%+v", err, provFiltered)
	}
	// Relay key: one keyed event, one keyless; group + filter on the slug.
	byKey, err := s.Summary(ctx, usage.SummaryQuery{EventQuery: q, GroupBy: "relay_key"})
	if err != nil {
		t.Fatalf("Summary by relay_key: %v", err)
	}
	if len(byKey.Rows) != 2 {
		t.Fatalf("relay_key groups: want 2 (indexer-prod + \"\"), got %+v", byKey.Rows)
	}
	kq := q
	kq.RelayKey = []string{"indexer-prod"}
	keyFiltered, err := s.Events(ctx, kq)
	if err != nil || len(keyFiltered) != 1 || keyFiltered[0].RequestID != marker+"-1" {
		t.Fatalf("relay_key filter: err=%v rows=%+v", err, keyFiltered)
	}
	hq := q
	hq.Host = []string{"azure"}
	hostFiltered, err := s.Events(ctx, hq)
	if err != nil || len(hostFiltered) != 1 || hostFiltered[0].RequestID != marker+"-2" {
		t.Fatalf("host filter: err=%v rows=%+v", err, hostFiltered)
	}

	// Tag filter narrows to the matching event only.
	tq := q
	tq.Tags = map[string][]string{"leg": {"translate"}}
	tagged, err := s.Events(ctx, tq)
	if err != nil || len(tagged) != 1 || tagged[0].RequestID != marker+"-2" {
		t.Fatalf("tag filter: err=%v rows=%+v", err, tagged)
	}

	// Dynamic tag group dimension splits by tag value.
	byLeg, err := s.Summary(ctx, usage.SummaryQuery{EventQuery: q, GroupBy: "tags.leg"})
	if err != nil {
		t.Fatalf("Summary by tags.leg: %v", err)
	}
	if len(byLeg.Rows) != 2 {
		t.Fatalf("tags.leg groups: want 2 (bytepass + translate), got %+v", byLeg.Rows)
	}

	// TimeSeries: both events within one hour-bucket, single series.
	ts, err := s.TimeSeries(ctx, usage.TimeSeriesQuery{EventQuery: q, Interval: time.Hour})
	if err != nil {
		t.Fatalf("TimeSeries: %v", err)
	}
	if len(ts.Rows) != 1 || ts.Rows[0].Group != nil {
		t.Fatalf("want 1 ungrouped series, got %d rows: %+v", len(ts.Rows), ts.Rows)
	}
	var reqs, errs, errs5xx, cost, unpriced int64
	var sawTTFT bool
	tokens := map[string]int64{}
	for _, p := range ts.Rows[0].Points {
		reqs += p.Requests
		errs += p.ErrorCount
		errs5xx += p.Errors5xx
		cost += p.CostNanos
		unpriced += p.Unpriced
		if p.TTFTMs != nil {
			sawTTFT = true
		}
		for k, v := range p.Tokens {
			tokens[k] += v
		}
	}
	if reqs != 2 || errs != 1 || errs5xx != 1 {
		t.Fatalf("timeseries totals: reqs=%d errs=%d 5xx=%d", reqs, errs, errs5xx)
	}
	if !sawTTFT {
		t.Fatal("timeseries: no bucket carried ttft_ms")
	}
	if tokens["input"] != 10 || tokens["output"] != 5 {
		t.Fatalf("timeseries tokens: %+v", tokens)
	}
	if cost != 7_500_000 || unpriced != 1 {
		t.Fatalf("timeseries cost: cost=%d unpriced=%d", cost, unpriced)
	}

	// Grouped by model_id yields one series carrying the group key.
	tsg, err := s.TimeSeries(ctx, usage.TimeSeriesQuery{EventQuery: q, Interval: time.Hour, GroupBy: "model_id"})
	if err != nil {
		t.Fatalf("TimeSeries grouped: %v", err)
	}
	if len(tsg.Rows) != 1 || tsg.Rows[0].Group["model_id"] != marker {
		t.Fatalf("grouped timeseries: %+v", tsg.Rows)
	}
	tsk, err := s.TimeSeries(ctx, usage.TimeSeriesQuery{EventQuery: q, Interval: time.Hour, GroupBy: "relay_key"})
	if err != nil {
		t.Fatalf("TimeSeries by relay_key: %v", err)
	}
	if len(tsk.Rows) != 2 {
		t.Fatalf("relay_key timeseries: want 2 series, got %+v", tsk.Rows)
	}

	// Keyset pagination: page size 1 walks newest→oldest with no repeats.
	pq := usage.EventQuery{Since: time.Hour, ModelID: []string{marker}, Limit: 1}
	p1, err := s.Events(ctx, pq)
	if err != nil || len(p1) != 1 || p1[0].RequestID != marker+"-2" {
		t.Fatalf("page1: err=%v rows=%+v", err, p1)
	}
	pq.CursorTS, pq.CursorID = p1[0].Timestamp, p1[0].RequestID
	p2, err := s.Events(ctx, pq)
	if err != nil || len(p2) != 1 || p2[0].RequestID != marker+"-1" {
		t.Fatalf("page2: err=%v rows=%+v", err, p2)
	}
	pq.CursorTS, pq.CursorID = p2[0].Timestamp, p2[0].RequestID
	if p3, err := s.Events(ctx, pq); err != nil || len(p3) != 0 {
		t.Fatalf("page3 should be empty: err=%v rows=%+v", err, p3)
	}
}

// A table from before the relay_key column is upgraded in place by New, and its rows read back keyless.
func TestIntegration_EnsureSchemaAddsRelayKey(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL schema check")
	}
	ctx := context.Background()
	table := fmt.Sprintf("usage_events_upgrade_%d", time.Now().UnixNano())

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()
	defer func() { _, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS "+table) }()

	// The older schema is this file's DDL cut before the new column, so the fixture can't drift from the current one.
	withoutKey := strings.SplitN(fmt.Sprintf(createTableSQL, table), ",\n    relay_key ", 2)[0] + "\n)"
	if _, err := pool.Exec(ctx, withoutKey); err != nil {
		t.Fatalf("create table without relay_key: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (request_id, ts, credential_id) VALUES ('old-1', $1, 'k1')`, table), now); err != nil {
		t.Fatalf("insert old row: %v", err)
	}

	s, err := New(ctx, Config{DSN: dsn, FlushInterval: 200 * time.Millisecond, Table: table})
	if err != nil {
		t.Fatalf("New on a table without relay_key: %v", err)
	}
	defer s.Close()

	got, err := s.Events(ctx, usage.EventQuery{RequestID: "old-1"})
	if err != nil || len(got) != 1 {
		t.Fatalf("Events: err=%v rows=%+v", err, got)
	}
	if got[0].CredentialID != "k1" || got[0].RelayKey != "" {
		t.Fatalf("old row: credential_id=%q relay_key=%q, want k1 and empty", got[0].CredentialID, got[0].RelayKey)
	}
}

// A table from before pool_id and account_id is upgraded in place by New: its rows read back without them, and new rows carry and filter on both.
func TestIntegration_EnsureSchemaAddsPoolAndAccount(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL schema check")
	}
	ctx := context.Background()
	table := fmt.Sprintf("usage_events_pool_upgrade_%d", time.Now().UnixNano())

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()
	defer func() { _, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS "+table) }()

	withoutPool := strings.SplitN(fmt.Sprintf(createTableSQL, table), ",\n    pool_id ", 2)[0] + "\n)"
	if _, err := pool.Exec(ctx, withoutPool); err != nil {
		t.Fatalf("create table without pool_id: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (request_id, ts, policy_id) VALUES ('old-1', $1, 'p1')`, table), now); err != nil {
		t.Fatalf("insert old row: %v", err)
	}

	s, err := New(ctx, Config{DSN: dsn, FlushInterval: 200 * time.Millisecond, Table: table})
	if err != nil {
		t.Fatalf("New on a table without pool_id: %v", err)
	}
	defer s.Close()

	got, err := s.Events(ctx, usage.EventQuery{RequestID: "old-1"})
	if err != nil || len(got) != 1 {
		t.Fatalf("Events: err=%v rows=%+v", err, got)
	}
	if got[0].PolicyID != "p1" || got[0].PoolID != "" || got[0].AccountID != "" {
		t.Fatalf("old row: policy_id=%q pool_id=%q account_id=%q, want p1 and empty", got[0].PolicyID, got[0].PoolID, got[0].AccountID)
	}

	ev := usage.Event{RequestID: "new-1", Timestamp: now.Add(time.Second), PolicyID: "p1", PoolID: "pool-1", AccountID: "acct-1"}
	if err := s.insertBatch([]usage.Event{ev}); err != nil {
		t.Fatalf("insertBatch: %v", err)
	}
	got, err = s.Events(ctx, usage.EventQuery{PoolID: []string{"pool-1"}, AccountID: []string{"acct-1"}})
	if err != nil || len(got) != 1 {
		t.Fatalf("Events by pool and account: err=%v rows=%+v", err, got)
	}
	if got[0].RequestID != "new-1" || got[0].PoolID != "pool-1" || got[0].AccountID != "acct-1" {
		t.Fatalf("new row: %+v", got[0])
	}
}

// A table from before refusal, lane_account_id, via_account_id and the session columns is upgraded in place by New: its rows read back without them, and new rows carry and filter on them.
func TestIntegration_EnsureSchemaAddsRefusalAndLane(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL schema check")
	}
	ctx := context.Background()
	table := fmt.Sprintf("usage_events_refusal_upgrade_%d", time.Now().UnixNano())

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()
	defer func() { _, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS "+table) }()

	older := strings.SplitN(fmt.Sprintf(createTableSQL, table), ",\n    refusal ", 2)[0] + "\n)"
	if _, err := pool.Exec(ctx, older); err != nil {
		t.Fatalf("create table without refusal: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (request_id, ts, error_kind) VALUES ('old-1', $1, 'rate_limited')`, table), now); err != nil {
		t.Fatalf("insert old row: %v", err)
	}

	s, err := New(ctx, Config{DSN: dsn, FlushInterval: 200 * time.Millisecond, Table: table})
	if err != nil {
		t.Fatalf("New on a table without refusal: %v", err)
	}
	defer s.Close()

	got, err := s.Events(ctx, usage.EventQuery{RequestID: "old-1"})
	if err != nil || len(got) != 1 {
		t.Fatalf("Events: err=%v rows=%+v", err, got)
	}
	if got[0].ErrorKind != "rate_limited" || got[0].Refusal != "" || got[0].LaneAccountID != "" || got[0].ViaAccountID != "" ||
		got[0].SessionID != "" || got[0].ResponseID != "" || got[0].LastMessageID != "" || got[0].Seq != nil || got[0].RequestShape != "" {
		t.Fatalf("old row: %+v", got[0])
	}

	ev := usage.Event{RequestID: "new-1", Timestamp: now.Add(time.Second), ErrorKind: "rate_limited", Refusal: "no_capacity", LaneAccountID: "lane-1", ViaAccountID: "via-1"}
	if err := s.insertBatch([]usage.Event{ev}); err != nil {
		t.Fatalf("insertBatch: %v", err)
	}
	got, err = s.Events(ctx, usage.EventQuery{Refusal: []string{"no_capacity"}, LaneAccountID: []string{"lane-1"}, ViaAccountID: []string{"via-1"}})
	if err != nil || len(got) != 1 || got[0].RequestID != "new-1" || got[0].Refusal != "no_capacity" || got[0].LaneAccountID != "lane-1" || got[0].ViaAccountID != "via-1" {
		t.Fatalf("Events by refusal, lane and shared account: err=%v rows=%+v", err, got)
	}
}
