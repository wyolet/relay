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
	groupBy := q.GroupBy
	if groupBy != "" && !usage.IsValidGroupBy(groupBy) {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/clickhouse: invalid groupBy %q", groupBy)
	}
	selDistinct, err := distinctSelect(q.Distinct)
	if err != nil {
		return usage.TimeSeriesResult{}, err
	}

	where, args := querysql.ClickHouse.Aggregate(q.EventQuery, q.GroupBy)

	bucketExpr := fmt.Sprintf("toStartOfInterval(ts, INTERVAL %d second)", intervalSec)
	selCols := bucketExpr + " AS bucket"
	groupOrder := "bucket"
	grouped := usage.Grouped(groupBy)
	if grouped {
		grpExpr := groupBy
		if column, key, ok := usage.MapGroupKey(groupBy); ok {
			grpExpr = column + "[?]"
			// clickhouse-go substitutes ? placeholders in text order — the
			// group key appears in the SELECT list, ahead of the WHERE args.
			args = append([]any{key}, args...)
		}
		// Each bucket reports its latest slug and when it was seen; the newest across a series' buckets is the series label.
		if labelExpr, labelTSExpr, ok := latestLabelSQL(groupBy); ok {
			grpExpr += " AS grp, " + labelExpr + " AS lbl, " + labelTSExpr + " AS lbl_ts"
		} else {
			grpExpr += " AS grp"
		}
		selCols = grpExpr + ", " + selCols
		groupOrder = "grp, bucket"
	}

	sql := fmt.Sprintf(`
SELECT
    %s,
    toInt64(count())                AS requests,
    `+errorSelectSQL+`,
    sumMap(tokens)                  AS tokens,
    toInt64(avg(duration_ms))           AS avg_ms,
    toInt64(quantile(0.5)(duration_ms)) AS p50,
    toInt64(quantile(0.95)(duration_ms)) AS p95,
    toInt64(quantile(0.99)(duration_ms)) AS p99,
    max(duration_ms)                AS max_ms,
    `+ttftSelectSQL+`,
    `+costSelectSQL+`,
    min(ts)                         AS first_seen,
    max(ts)                         AS last_seen%s
FROM %s%s
GROUP BY %s
ORDER BY %s`,
		selCols, selDistinct, chTable, where, groupOrder, groupOrder)

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/clickhouse: timeseries query: %w", err)
	}
	defer rows.Close()
	result, _, err := querysql.ClickHouse.ReadSeries(rows, q)
	return result, err
}
