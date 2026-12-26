//go:build integration

package inference

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/internal/storage/storagetest"
	usageclickhouse "github.com/wyolet/relay/pkg/usage/clickhouse"
	usagepostgres "github.com/wyolet/relay/pkg/usage/postgres"
)

// wantNoMarker checks that rows, the text of every row a store holds, are some and hold no request text.
func wantNoMarker(t *testing.T, rows []string) {
	t.Helper()
	if len(rows) == 0 {
		t.Fatal("nothing stored")
	}
	for _, row := range rows {
		if strings.Contains(row, marker) {
			t.Errorf("the store holds request text: %s", row)
		}
	}
}

func TestIntegration_PostgresUsageHoldsNoRequestText(t *testing.T) {
	dsn := storagetest.DB(t)
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	query := func(t *testing.T, sql string) []string {
		t.Helper()
		rows, err := conn.Query(t.Context(), sql)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	eachMarkedRequest(t, func(t *testing.T, ev usagelog.Event) {
		sink, err := usagepostgres.New(t.Context(), usagepostgres.Config{DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		if err := sink.Write(ev); err != nil {
			t.Fatal(err)
		}
		if err := sink.Close(); err != nil {
			t.Fatal(err)
		}
		var stored []string
		for _, table := range query(t, `SELECT table_name::text FROM information_schema.tables WHERE table_schema = 'public' AND table_name LIKE 'usage%'`) {
			stored = append(stored, query(t, `SELECT r::text FROM `+pgx.Identifier{table}.Sanitize()+` r`)...)
		}
		wantNoMarker(t, stored)
	})
}

func TestIntegration_ClickHouseUsageHoldsNoRequestText(t *testing.T) {
	server := os.Getenv("RELAY_TEST_CH_DSN")
	if server == "" {
		t.Skip("RELAY_TEST_CH_DSN unset; skipping live ClickHouse check")
	}
	opts, err := clickhouse.ParseDSN(server)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := clickhouse.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	db := fmt.Sprintf("relay_usage_text_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		if err := conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db); err != nil {
			t.Errorf("drop database %s: %v", db, err)
		}
		_ = conn.Close()
	})
	if err := conn.Exec(t.Context(), "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + db
	query := func(t *testing.T, sql string) []string {
		t.Helper()
		var out []string
		rows, err := conn.Query(t.Context(), sql)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	eachMarkedRequest(t, func(t *testing.T, ev usagelog.Event) {
		sink, err := usageclickhouse.New(usageclickhouse.Config{DSN: u.String(), WALDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if err := sink.Write(ev); err != nil {
			t.Fatal(err)
		}
		if err := sink.Close(); err != nil {
			t.Fatal(err)
		}
		var stored []string
		for _, table := range query(t, "SELECT name FROM system.tables WHERE database = '"+db+"' AND engine LIKE '%MergeTree'") {
			stored = append(stored, query(t, "SELECT toString(tuple(*)) FROM "+db+".`"+table+"`")...)
		}
		wantNoMarker(t, stored)
	})
}
