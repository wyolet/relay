package querysql

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/pkg/usage"
)

// scanRows checks positional column types without needing a database.
type scanRows struct {
	data [][]any
	err  error
}

func (s *scanRows) Next() bool { return len(s.data) > 0 }
func (s *scanRows) Err() error { return s.err }
func (s *scanRows) Scan(dest ...any) error {
	row := s.data[0]
	s.data = s.data[1:]
	if len(row) != len(dest) {
		return fmt.Errorf("got %d destinations for %d columns", len(dest), len(row))
	}
	for i, col := range row {
		dst := reflect.ValueOf(dest[i]).Elem()
		if dst.Type() != reflect.TypeOf(col) {
			return fmt.Errorf("column %d: %T into %s", i, col, dst.Type())
		}
		dst.Set(reflect.ValueOf(col))
	}
	return nil
}

func TestPostgresMergeAfterSeriesSort(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	point := func(id string, n int64, ttft *int64) []any {
		return []any{id, id + "-label", &at, at, n, n, n, n, n, n, n, n, n, n, ttft, ttft, ttft, ttft, ttft, n, n, at, at, n}
	}
	rows := &scanRows{data: [][]any{point("a", 1, new(int64(8))), point("b", 2, nil)}}
	result, index, err := Postgres.ReadSeries(rows, usage.TimeSeriesQuery{GroupBy: "host_id", Interval: time.Second, Distinct: "project_id"})
	if err != nil {
		t.Fatal(err)
	}
	tokens := &scanRows{data: [][]any{{"a", at, "input", int64(3)}, {"b", at, "input", int64(7)}, {"a", at.Add(time.Hour), "input", int64(99)}}}
	if err := index.Merge(tokens); err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 2 || result.Rows[0].Group["host_id"] != "b" || result.Labels["a"] != "a-label" {
		t.Fatalf("groups: %+v", result)
	}
	b, a := result.Rows[0].Points[0], result.Rows[1].Points[0]
	if a.Tokens["input"] != 3 || b.Tokens["input"] != 7 || a.TTFTMs == nil || a.TTFTMs.Avg != 8 || b.TTFTMs != nil || *a.Distinct != 1 || *b.Distinct != 2 {
		t.Fatalf("a=%+v b=%+v", a, b)
	}
}

func TestClickHouseSummaryKeepsIndependentRows(t *testing.T) {
	row := func(id string, n int64) []any {
		at := time.Unix(n, 0)
		return []any{id, n, n, n, n, n, map[string]int64{"input": n}, n, n, n, n, n, n, 1.9, 2.1, 3.3, 4.4, n, n, n, at, at}
	}
	result, index, err := ClickHouse.ReadSummary(&scanRows{data: [][]any{row("first", 5), row("second", 0)}}, "model", "")
	if err != nil || index != nil || len(result.Rows) != 2 {
		t.Fatalf("summary: %+v (%v)", result, err)
	}
	a, b := result.Rows[0], result.Rows[1]
	if a.Tokens["input"] != 5 || a.TTFTMs == nil || a.TTFTMs.Avg != 1 || b.TTFTMs != nil || a.Distinct != nil || result.From.Unix() != 0 || result.To.Unix() != 5 {
		t.Fatalf("summary: %+v", result)
	}
}

func TestReaderErrorsPropagate(t *testing.T) {
	lost := errors.New("connection lost")
	for _, d := range []Dialect{Postgres, ClickHouse} {
		if _, _, err := d.ReadSummary(&scanRows{err: lost}, "source", ""); !errors.Is(err, lost) {
			t.Errorf("%s summary: %v", d, err)
		}
		if _, _, err := d.ReadSeries(&scanRows{err: lost}, usage.TimeSeriesQuery{}); !errors.Is(err, lost) {
			t.Errorf("%s series: %v", d, err)
		}
		bad := func() Rows { return &scanRows{data: [][]any{{}}} }
		if _, _, err := d.ReadSummary(bad(), "source", ""); err == nil {
			t.Error("accepted malformed summary")
		}
		if _, _, err := d.ReadSeries(bad(), usage.TimeSeriesQuery{}); err == nil {
			t.Error("accepted malformed series")
		}
	}
}

// Same-typed columns can swap silently. Give each alias a distinct value
// and pass the projection in its actual SELECT order through the decoder.
func TestProjectionMatchesScanOrder(t *testing.T) {
	aliases := regexp.MustCompile(`\bAS (\w+)`)
	at := time.Unix(10, 0).UTC()
	for db, sql := range map[Dialect]string{Postgres: PostgresColumns, ClickHouse: ClickHouseColumns} {
		vals := map[string]any{
			"requests": int64(1), "error_count": int64(2), "errors_4xx": int64(3), "errors_5xx": int64(4), "throttled": int64(5),
			"avg_ms": int64(6), "p50": int64(7), "p95": int64(8), "p99": int64(9), "max_ms": int64(10),
			"cost_nanos": int64(16), "cost_nanos_sum": int64(16), "unpriced": int64(17), "first_seen": at, "last_seen": at.Add(time.Hour),
			"ttft_count": int64(1), "tokens": map[string]int64{},
		}
		for i, k := range []string{"ttft_avg", "ttft_p50", "ttft_p95", "ttft_p99", "ttft_max"} {
			n := int64(11 + i)
			if db == Postgres {
				vals[k] = &n
			} else if k == "ttft_max" {
				vals[k] = n
			} else {
				vals[k] = float64(n)
			}
		}
		var data []any
		for _, match := range aliases.FindAllStringSubmatch(sql, -1) {
			data = append(data, vals[match[1]])
		}
		got, _, err := db.ReadSummary(&scanRows{data: [][]any{data}}, usage.GroupByNone, "")
		if err != nil {
			t.Fatalf("%s: %v", db, err)
		}
		want := usage.SummaryRow{Group: map[string]string{}, Requests: 1, ErrorCount: 2, Errors4xx: 3, Errors5xx: 4, Throttled: 5, Tokens: map[string]int64{},
			DurationMs: usage.DurationStats{Avg: 6, P50: 7, P95: 8, P99: 9, Max: 10}, TTFTMs: &usage.DurationStats{Avg: 11, P50: 12, P95: 13, P99: 14, Max: 15},
			CostNanos: 16, Unpriced: 17, FirstSeen: at, LastSeen: at.Add(time.Hour)}
		if diff := cmp.Diff([]usage.SummaryRow{want}, got.Rows); diff != "" {
			t.Errorf("%s (-want +got) %s", db, diff)
		}
	}
}
