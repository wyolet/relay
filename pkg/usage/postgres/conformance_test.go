//go:build integration

package postgres

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/usagetest"
)

func TestIntegration_Conformance(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL conformance")
	}
	usagetest.Run(t, func(t *testing.T, events []usage.Event) usage.Reader {
		ctx := context.Background()
		table := fmt.Sprintf("usage_events_conformance_%d", time.Now().UnixNano())
		s, err := New(ctx, Config{DSN: dsn, Table: table})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		// Cleanups run last-registered first: the table is dropped while the pool is still open.
		t.Cleanup(func() { _ = s.Close() })
		t.Cleanup(func() { dropTables(s.pool, table) })
		// insertBatch is synchronous; Write would leave the rows to the flush ticker.
		usagetest.WriteInPairs(t, events, s.insertBatch)
		return s
	})
}

func dropTables(pool *pgxpool.Pool, table string) {
	_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+table+", "+sessionsTable(table))
}

func TestIntegration_SessionRetention(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL retention check")
	}
	table := fmt.Sprintf("usage_events_retention_%d", time.Now().UnixNano())
	s, err := New(t.Context(), Config{DSN: dsn, Table: table, RetentionDays: 1, FlushInterval: time.Hour})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	t.Cleanup(func() { dropTables(s.pool, table) })
	usagetest.RunSessionRetention(t, s, func(events []usage.Event) {
		t.Helper()
		if err := s.insertBatch(events); err != nil {
			t.Fatalf("insertBatch: %v", err)
		}
	}, s.prune)
}

func TestIntegration_SessionErase(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL erase check")
	}
	table := fmt.Sprintf("usage_events_erase_%d", time.Now().UnixNano())
	s, err := New(t.Context(), Config{DSN: dsn, Table: table, FlushInterval: time.Hour})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	t.Cleanup(func() { dropTables(s.pool, table) })
	usagetest.RunSessionErase(t, s, func(events []usage.Event) { usagetest.WriteInPairs(t, events, s.insertBatch) })
}

// Two pods flush the same sessions at once, each batch in its own order: no batch is lost to a deadlock.
func TestIntegration_ConcurrentSessionWrites(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL concurrency check")
	}
	table := fmt.Sprintf("usage_events_concurrent_%d", time.Now().UnixNano())
	s, err := New(t.Context(), Config{DSN: dsn, Table: table, RetentionDays: 1, FlushInterval: time.Hour})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	t.Cleanup(func() { dropTables(s.pool, table) })

	const writers, rounds, sessions = 3, 20, 50
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for round := range rounds {
				var events []usage.Event
				for i := range sessions {
					n := i
					if w%2 == 1 {
						n = sessions - 1 - i
					}
					title := fmt.Sprintf("round %d", round)
					events = append(events, usage.Event{RequestID: fmt.Sprintf("%d-%d-%d", w, round, n), Timestamp: time.Now().UTC(),
						Status: 200, LaneAccountID: "acct", SessionID: fmt.Sprintf("s-%02d", n), SessionTitle: &title})
				}
				if err := s.insertBatch(events); err != nil {
					t.Errorf("writer %d round %d: %v", w, round, err)
				}
				s.prune()
			}
		})
	}
	wg.Wait()
	got, err := usage.ReadSession(t.Context(), s, "acct", "s-07", usage.EventQuery{})
	if err != nil || got == nil || got.Requests != writers*rounds || got.Title != fmt.Sprintf("round %d", rounds-1) {
		t.Fatalf("session = %+v, %v", got, err)
	}
}

// While the session indexes cannot finish, a sink starts, a second one starts beside it, and both store and read records. A build that was cut short is made good by a later sink.
func TestIntegration_SessionIndexBuildHoldsNothingBack(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL index check")
	}
	ctx := t.Context()
	table := fmt.Sprintf("usage_events_index_%d", time.Now().UnixNano())
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	t.Cleanup(func() { dropTables(pool, table) })
	open := func() *Sink {
		t.Helper()
		s, err := New(ctx, Config{DSN: dsn, Table: table, FlushInterval: time.Hour})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return s
	}
	indexState := func() (exists, valid bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT count(*) > 0, count(*) FILTER (WHERE indisvalid) = 2 FROM pg_index WHERE indexrelid IN (to_regclass($1), to_regclass($2))", table+"_session_idx", table+"_response_idx").Scan(&exists, &valid); err != nil {
			t.Fatal(err)
		}
		return exists, valid
	}

	// A concurrent build waits for every older snapshot.
	reader, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(context.Background()) }()
	if _, err := reader.Exec(ctx, "SELECT count(*) FROM pg_class"); err != nil {
		t.Fatal(err)
	}

	first := open()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if started, _ := indexState(); started {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the index build did not start")
		}
	}
	second := open()
	for i, s := range []*Sink{first, second} {
		ev := usage.Event{RequestID: fmt.Sprint(i), Timestamp: time.Now().UTC(), Status: 200, LaneAccountID: "acct", SessionID: "s"}
		if err := s.insertBatch([]usage.Event{ev}); err != nil {
			t.Fatalf("insertBatch during the build: %v", err)
		}
		if got, err := usage.ReadSession(ctx, s, "acct", "s", usage.EventQuery{}); err != nil || got == nil || got.Requests != int64(i+1) {
			t.Fatalf("session during the build = %+v, %v", got, err)
		}
	}
	if _, valid := indexState(); valid {
		t.Fatal("the build finished while it was held back: this test shows nothing")
	}
	_ = first.Close()
	_ = second.Close()
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	for deadline := time.Now().Add(20 * time.Second); ; {
		if _, valid := indexState(); valid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no later sink completed the index")
		}
		s := open()
		time.Sleep(200 * time.Millisecond)
		_ = s.Close()
	}
}

// Pods that start together on a table from an earlier version all get a working sink: one pod's index build and another's ALTER would otherwise wait on each other.
func TestIntegration_SinksStartTogetherOnAnOldTable(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_PG_DSN unset; skipping live PostgreSQL startup check")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for range 10 {
		table := fmt.Sprintf("usage_events_together_%d", time.Now().UnixNano())
		t.Cleanup(func() { dropTables(pool, table) })
		if _, err := pool.Exec(ctx, fmt.Sprintf(createTableSQL, table)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "ALTER TABLE "+table+" DROP COLUMN IF EXISTS session_id, DROP COLUMN IF EXISTS request_shape"); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				s, err := New(ctx, Config{DSN: dsn, Table: table, FlushInterval: time.Hour})
				if err != nil {
					t.Errorf("New: %v", err)
					return
				}
				_ = s.Close()
			})
		}
		wg.Wait()
	}
}
