//go:build integration

package postgres

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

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
	got, err := s.Session(t.Context(), "acct", "s-07")
	if err != nil || got == nil || got.Requests != writers*rounds || got.Title != fmt.Sprintf("round %d", rounds-1) {
		t.Fatalf("session = %+v, %v", got, err)
	}
}
