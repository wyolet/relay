//go:build integration

package clickhouse

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/usagetest"
)

func TestIntegration_Conformance(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_CH_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_CH_DSN unset; skipping live ClickHouse conformance")
	}
	usagetest.Run(t, func(t *testing.T, events []usage.Event) usage.Reader {
		s, err := New(Config{DSN: scratchDatabase(t, dsn), WALDir: t.TempDir()})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		// insertBatch is synchronous; Write would leave the rows to the WAL flush.
		usagetest.WriteInPairs(t, events, s.insertBatch)
		return s
	})
}

func TestIntegration_SessionRetention(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_CH_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_CH_DSN unset; skipping live ClickHouse retention check")
	}
	s, err := New(Config{DSN: scratchDatabase(t, dsn), WALDir: t.TempDir(), RetentionDays: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	// The first prune of the loop must not fall between the inserts.
	s.stopPrune()
	<-s.pruneDone

	write := func(events []usage.Event) {
		t.Helper()
		if err := s.insertBatch(events); err != nil {
			t.Fatalf("insertBatch: %v", err)
		}
	}
	usagetest.RunSessionRetention(t, s, write, func() {
		ctx := clickhouse.Context(t.Context(), clickhouse.WithSettings(clickhouse.Settings{"mutations_sync": 1}))
		if err := s.conn.Exec(ctx, "OPTIMIZE TABLE "+chTable+" FINAL"); err != nil {
			t.Fatalf("apply the events' TTL: %v", err)
		}
		if err := s.pruneSessions(ctx); err != nil {
			t.Fatalf("pruneSessions: %v", err)
		}
	})
}

func TestIntegration_SessionErase(t *testing.T) {
	dsn := os.Getenv("RELAY_TEST_CH_DSN")
	if dsn == "" {
		t.Skip("RELAY_TEST_CH_DSN unset; skipping live ClickHouse erase check")
	}
	s, err := New(Config{DSN: scratchDatabase(t, dsn), WALDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	usagetest.RunSessionErase(t, s, func(events []usage.Event) { usagetest.WriteInPairs(t, events, s.insertBatch) })
}

// scratchDatabase creates a database dropped at cleanup and returns dsn pointed at it. usage_events is addressed unqualified, so the fixture's fixed timestamps would otherwise mix with every other row on the server.
func scratchDatabase(t *testing.T, dsn string) string {
	t.Helper()
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	admin, err := clickhouse.Open(opts)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db := fmt.Sprintf("relay_conformance_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		defer admin.Close()
		if err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db); err != nil {
			t.Errorf("cleanup: drop database %s: %v", db, err)
		}
	})
	if err := admin.Exec(context.Background(), "CREATE DATABASE "+db); err != nil {
		t.Fatalf("create database: %v", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn url: %v", err)
	}
	u.Path = "/" + db
	return u.String()
}
