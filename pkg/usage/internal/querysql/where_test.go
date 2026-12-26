package querysql

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/wyolet/relay/pkg/usage"
)

func store(d Dialect) Store { return Store{Dialect: d, Sessions: "sessions"} }

func TestReadScopeAndFilters(t *testing.T) {
	at := time.Unix(1800000000, 123456789).UTC()
	q := usage.EventQuery{
		CursorTS: at, CursorID: "last",
		ScopeProjectID: []string{"a", "b"}, ScopeRelayKeyHash: []string{"own"}, ScopePrincipalID: []string{"person"},
		ProjectID: []string{"chosen"}, Status: []int{200, 429},
		Tags: map[string][]string{"z": {"end"}, "a": {"", "start"}, "skip": {}},
	}
	for _, tc := range []struct {
		db    Dialect
		where string
		args  []any
	}{
		{Postgres, " WHERE (ts, request_id) < ($1, $2) AND (project_id = ANY($3) OR relay_key_hash = ANY($4) OR principal_id = ANY($5)) AND project_id = ANY($6) AND status = ANY($7) AND COALESCE(tags->>$8, '') = ANY($9) AND COALESCE(tags->>$10, '') = ANY($11)",
			[]any{at, "last", q.ScopeProjectID, q.ScopeRelayKeyHash, q.ScopePrincipalID, q.ProjectID, []int16{200, 429}, "a", q.Tags["a"], "z", q.Tags["z"]}},
		{ClickHouse, " WHERE (ts, request_id) < (fromUnixTimestamp64Nano(toInt64(?), 'UTC'), ?) AND (project_id IN (?,?) OR relay_key_hash IN (?) OR principal_id IN (?)) AND project_id IN (?) AND status IN (?,?) AND tags[?] IN (?,?) AND tags[?] IN (?)",
			[]any{int64(1800000000123456789), "last", "a", "b", "own", "person", "chosen", uint16(200), uint16(429), "a", "", "start", "z", "end"}},
	} {
		where, args := store(tc.db).Events(q)
		if where != tc.where || !cmp.Equal(tc.args, args) {
			t.Errorf("%s: %s, args diff (-want +got) %s", tc.db, where, cmp.Diff(tc.args, args))
		}
	}
}

func TestAggregateRefusalSelection(t *testing.T) {
	for _, db := range []Store{store(Postgres), store(ClickHouse)} {
		var q usage.EventQuery
		if where, args := db.Events(q); where != "" || len(args) != 0 {
			t.Fatal("unfiltered log listing has a predicate")
		}
		ordinary, _ := db.Aggregate(q, "source")
		refusal, _ := db.Aggregate(q, "refusal")
		q.Refusal = []string{"no_capacity"}
		filtered, _ := db.Aggregate(q, "source")
		if ordinary == refusal || !strings.HasSuffix(filtered, strings.TrimPrefix(refusal, " WHERE ")) {
			t.Fatalf("%s: ordinary %q, refusal %q, filtered %q", db.Dialect, ordinary, refusal, filtered)
		}
	}
}

func TestGroupUsesBoundMapKeysAndAllowlistedDimensions(t *testing.T) {
	const key = "team name? '"
	q := usage.EventQuery{RequestID: "id"}
	for _, d := range []Dialect{Postgres, ClickHouse} {
		g, err := store(d).Group(q, "tags."+key, "project_id")
		if err != nil {
			t.Fatal(err)
		}
		args := []any{"id", key}
		expr := "COALESCE(tags->>$2, '')"
		if d == ClickHouse {
			args = []any{key, "id"}
			expr = "tags[?]"
		}
		if g.Expr != expr || !cmp.Equal(g.Args, args) || !strings.Contains(g.Distinct, "project_id") {
			t.Fatalf("%s grouping = %+v", d, g)
		}
		if _, err := store(d).Group(q, "unknown", ""); err == nil {
			t.Errorf("%s accepted unrecognized group", d)
		}
		if _, err := store(d).Group(q, "model", "unknown"); err == nil {
			t.Errorf("%s accepted unrecognized distinct column", d)
		}
	}
}

func TestBoundsAndSearchBindings(t *testing.T) {
	from := time.Unix(100, 0).UTC()
	q := usage.EventQuery{From: from, Since: time.Hour, To: from.Add(time.Hour), Before: from.Add(time.Minute),
		StatusMin: 200, StatusMax: 399, AttemptsMin: 2, DurationMsMin: 5, DurationMsMax: 10,
		TTFTMsMin: 1, TTFTMsMax: 4, Streamed: new(false), ErrorsOnly: new(false), Q: "needle"}
	for _, d := range []Dialect{Postgres, ClickHouse} {
		g, err := store(d).Group(q, "model_id", "")
		if err != nil {
			t.Fatal(err)
		}
		want := []any{q.From, q.To, q.Before, int16(200), int16(399), false, int16(2), int64(5), int64(10), int64(1), int64(4), "%needle%"}
		timing := "upstream_response_start IS NOT NULL"
		if d == ClickHouse {
			want[0], want[1], want[2] = int64(100e9), int64(3700e9), int64(160e9)
			want[3], want[4], want[5], want[6] = uint16(200), uint16(399), uint8(0), uint16(2)
			want = append(want, "%needle%", "%needle%", "%needle%")
			timing = "upstream_response_start >= 0"
		}
		if diff := cmp.Diff(want, g.Args); diff != "" {
			t.Errorf("%s args (-want +got): %s", d, diff)
		}
		if strings.Contains(g.Where, "now()") || !strings.Contains(g.Where, timing) || !strings.Contains(g.Where, "status < 400 AND error_kind = ''") || g.Label == "" || g.LabelTime == "" {
			t.Errorf("%s: %+v", d, g)
		}
	}
}

// A bound past what DateTime64(9) holds stays a bound: it matches everything, not a wrapped-around instant.
func TestTimesPastTheClickHouseRange(t *testing.T) {
	_, args := store(ClickHouse).Events(usage.EventQuery{
		From: time.Date(1, 2, 3, 0, 0, 0, 0, time.UTC), To: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC),
	})
	if diff := cmp.Diff([]any{int64(0), int64(math.MaxInt64)}, args); diff != "" {
		t.Errorf("args (-want +got): %s", diff)
	}
}

func TestOldestFirstWithoutASource(t *testing.T) {
	at := time.Unix(1800000000, 1).UTC()
	q := usage.EventQuery{CursorTS: at, CursorID: "last", OldestFirst: true, NotSource: []string{"count"}}
	for _, tc := range []struct {
		db    Dialect
		where string
		args  []any
	}{
		{Postgres, " WHERE (ts, request_id) > ($1, $2) AND NOT (source = ANY($3))", []any{at, "last", q.NotSource}},
		{ClickHouse, " WHERE (ts, request_id) > (fromUnixTimestamp64Nano(toInt64(?), 'UTC'), ?) AND NOT (source IN (?))", []any{int64(1800000000000000001), "last", "count"}},
	} {
		where, args := store(tc.db).Events(q)
		if where != tc.where || !cmp.Equal(tc.args, args) {
			t.Errorf("%s: %s, args diff (-want +got) %s", tc.db, where, cmp.Diff(tc.args, args))
		}
		if order := store(tc.db).EventOrder(q); order != "ts ASC, request_id ASC" {
			t.Errorf("%s: order %q", tc.db, order)
		}
	}
}

// The parents bind where their subquery stands: between the filters before and after it.
func TestSessionFilterBindings(t *testing.T) {
	q := usage.EventQuery{SessionID: []string{"s"}, ResponseID: []string{"r"}, ParentID: []string{"p", "q"}, StatusMin: 200}
	for _, tc := range []struct {
		db    Dialect
		where string
		args  []any
	}{
		{Postgres, ` WHERE session_id = ANY($1) AND response_id = ANY($2) AND (lane_account_id, session_id) IN (SELECT lane_account_id COLLATE "default", session_id COLLATE "default" FROM sessions WHERE parent_id = ANY($3)) AND session_id <> '' AND status >= $4`,
			[]any{q.SessionID, q.ResponseID, q.ParentID, int16(200)}},
		{ClickHouse, " WHERE session_id IN (?) AND response_id IN (?) AND (lane_account_id, session_id) IN (SELECT lane_account_id, session_id FROM sessions GROUP BY lane_account_id, session_id HAVING max(parent_id).3 IN (?,?)) AND status >= ?",
			[]any{"s", "r", "p", "q", uint16(200)}},
	} {
		where, args := store(tc.db).Events(q)
		if where != tc.where || !cmp.Equal(tc.args, args) {
			t.Errorf("%s: %s, args diff (-want +got) %s", tc.db, where, cmp.Diff(tc.args, args))
		}
	}
}

func TestSessionTokensMergeByAccountAndID(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	row := func(id, account string, n int64) []any {
		return []any{id, account, n, n, n, n, n, n, n, n, n, n, (*int64)(nil), (*int64)(nil), (*int64)(nil), (*int64)(nil), (*int64)(nil), n, n, at, at}
	}
	result, index, err := Postgres.ReadSummary(&scanRows{data: [][]any{row("s", "a", 2), row("s", "b", 1)}}, "session_id", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := index.Merge(&scanRows{data: [][]any{{"s", "b", "input", int64(7)}, {"s", "a", "input", int64(3)}}}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []struct {
		account string
		input   int64
	}{{"a", 3}, {"b", 7}} {
		row := result.Rows[i]
		if diff := cmp.Diff(map[string]string{"lane_account_id": want.account, "session_id": "s"}, row.Group); diff != "" || row.Tokens["input"] != want.input {
			t.Errorf("row %d: %v tokens %v, want account %s with %d", i, row.Group, row.Tokens, want.account, want.input)
		}
	}
}
