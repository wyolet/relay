package querysql

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/wyolet/relay/pkg/usage"
)

func TestReadScopeAndFilters(t *testing.T) {
	at := time.Unix(1800000000, 0).UTC()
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
		{ClickHouse, " WHERE (ts, request_id) < (?, ?) AND (project_id IN (?,?) OR relay_key_hash IN (?) OR principal_id IN (?)) AND project_id IN (?) AND status IN (?,?) AND tags[?] IN (?,?) AND tags[?] IN (?)",
			[]any{at, "last", "a", "b", "own", "person", "chosen", uint16(200), uint16(429), "a", "", "start", "z", "end"}},
	} {
		where, args := tc.db.Events(q)
		if where != tc.where || !cmp.Equal(tc.args, args) {
			t.Errorf("%s: %s, args diff (-want +got) %s", tc.db, where, cmp.Diff(tc.args, args))
		}
	}
}

func TestAggregateRefusalSelection(t *testing.T) {
	for _, db := range []Dialect{Postgres, ClickHouse} {
		var q usage.EventQuery
		if where, args := db.Events(q); where != "" || len(args) != 0 {
			t.Fatal("unfiltered log listing has a predicate")
		}
		ordinary, _ := db.Aggregate(q, "source")
		refusal, _ := db.Aggregate(q, "refusal")
		q.Refusal = []string{"no_capacity"}
		filtered, _ := db.Aggregate(q, "source")
		if ordinary == refusal || !strings.HasSuffix(filtered, strings.TrimPrefix(refusal, " WHERE ")) {
			t.Fatalf("%s: ordinary %q, refusal %q, filtered %q", db, ordinary, refusal, filtered)
		}
	}
}

func TestGroupUsesBoundMapKeysAndAllowlistedDimensions(t *testing.T) {
	const key = "team name? '"
	q := usage.EventQuery{RequestID: "id"}
	for _, d := range []Dialect{Postgres, ClickHouse} {
		g, err := d.Group(q, "tags."+key, "project_id")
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
		if _, err := d.Group(q, "unknown", ""); err == nil {
			t.Errorf("%s accepted unrecognized group", d)
		}
		if _, err := d.Group(q, "model", "unknown"); err == nil {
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
		g, err := d.Group(q, "model_id", "")
		if err != nil {
			t.Fatal(err)
		}
		want := []any{q.From, q.To, q.Before, int16(200), int16(399), false, int16(2), int64(5), int64(10), int64(1), int64(4), "%needle%"}
		timing := "upstream_response_start IS NOT NULL"
		if d == ClickHouse {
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
