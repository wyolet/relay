package clickhouse

import (
	"context"
	"fmt"
	"time"

	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/internal/querysql"
)

// TimeSeries buckets matched events by q.Interval (epoch-aligned via
// toStartOfInterval), optionally split into one series per q.GroupBy
// value. Empty buckets are not emitted. Series are ordered by total
// requests desc; points within a series oldest-first.
func (s *Sink) TimeSeries(ctx context.Context, q usage.TimeSeriesQuery) (usage.TimeSeriesResult, error) {
	if q.Interval <= 0 {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/clickhouse: interval must be > 0")
	}
	intervalSec := int64(q.Interval / time.Second)
	if intervalSec <= 0 {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/clickhouse: interval must be >= 1s")
	}
	g, err := querysql.ClickHouse.Group(q.EventQuery, q.GroupBy, q.Distinct)
	if err != nil {
		return usage.TimeSeriesResult{}, err
	}
	bucketExpr := fmt.Sprintf("toStartOfInterval(ts, INTERVAL %d second)", intervalSec)
	selPrefix, grpCols, selLabel := "", "", ""
	if g.Expr != "" {
		selPrefix = g.Expr + " AS grp, "
		grpCols = "grp, "
	}
	if g.Label != "" {
		selLabel = g.Label + " AS lbl, " + g.LabelTime + " AS lbl_ts, "
	}
	sql := fmt.Sprintf(`
SELECT %s%s%s AS bucket,`+querysql.ClickHouseColumns+`%s
FROM %s%s
GROUP BY %sbucket
ORDER BY %sbucket`,
		selPrefix, selLabel, bucketExpr, g.Distinct, chTable, g.Where, grpCols, grpCols)

	rows, err := s.conn.Query(ctx, sql, g.Args...)
	if err != nil {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/clickhouse: timeseries query: %w", err)
	}
	defer rows.Close()
	result, _, err := querysql.ClickHouse.ReadSeries(rows, q)
	return result, err
}
