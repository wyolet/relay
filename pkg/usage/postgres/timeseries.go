package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/internal/querysql"
)

// TimeSeries buckets matched events by q.Interval (date_bin, epoch-aligned),
// optionally split into one series per q.GroupBy value. Like Summary, token
// sums come from a second jsonb_each_text query merged in Go. Empty buckets
// are not emitted; series are ordered by total requests desc, points
// oldest-first.
func (s *Sink) TimeSeries(ctx context.Context, q usage.TimeSeriesQuery) (usage.TimeSeriesResult, error) {
	if q.Interval <= 0 {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/postgres: interval must be > 0")
	}
	intervalSec := int64(q.Interval / time.Second)
	if intervalSec <= 0 {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/postgres: interval must be >= 1s")
	}
	groupBy := q.GroupBy
	if groupBy != "" && !usage.IsValidGroupBy(groupBy) {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/postgres: invalid groupBy %q", groupBy)
	}
	selDistinct, err := distinctSelect(q.Distinct)
	if err != nil {
		return usage.TimeSeriesResult{}, err
	}

	where, args := querysql.Postgres.Aggregate(q.EventQuery, q.GroupBy)
	bucketExpr := fmt.Sprintf("date_bin(interval '%d seconds', ts, TIMESTAMPTZ 'epoch')", intervalSec)

	grouped := usage.Grouped(groupBy)
	selPrefix, grpCols, subGrp := "", "", ""
	if grouped {
		var grpExpr string
		grpExpr, args = groupExpr(groupBy, args)
		selPrefix = grpExpr + " AS grp, "
		grpCols = "grp, "
		subGrp = "sub.grp, "
	}
	// Each bucket reports its latest slug and when it was seen; the newest across a series' buckets is the series label. Scalar query only: the label is an aggregate.
	selLabel := ""
	labelExpr, labelTSExpr, labeled := latestLabelSQL(groupBy)
	if labeled {
		selLabel = labelExpr + " AS lbl, " + labelTSExpr + " AS lbl_ts, "
	}

	scalarSQL := fmt.Sprintf(`
SELECT
    %s%s%s AS bucket,
    count(*)::bigint                              AS requests,
    `+errorSelectSQL+`,
    trunc(avg(duration_ms))::bigint               AS avg_ms,
    (percentile_cont(0.5) WITHIN GROUP (ORDER BY duration_ms))::bigint  AS p50,
    (percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms))::bigint AS p95,
    (percentile_cont(0.99) WITHIN GROUP (ORDER BY duration_ms))::bigint AS p99,
    max(duration_ms)                              AS max_ms,
    `+ttftSelectSQL+`,
    `+costSelectSQL+`,
    min(ts)                                       AS first_seen,
    max(ts)                                       AS last_seen%s
FROM %s%s
GROUP BY %sbucket
ORDER BY %sbucket`,
		selPrefix, selLabel, bucketExpr, selDistinct, s.cfg.Table, where, grpCols, grpCols)

	scalarRows, err := s.pool.Query(ctx, scalarSQL, args...)
	if err != nil {
		return usage.TimeSeriesResult{}, fmt.Errorf("usage/postgres: timeseries scalar query: %w", err)
	}
	defer scalarRows.Close()
	result, index, err := querysql.Postgres.ReadSeries(scalarRows, q)
	if err != nil {
		return usage.TimeSeriesResult{}, err
	}
	if len(result.Rows) > 0 {
		tokenSQL := fmt.Sprintf(`
SELECT %ssub.bucket, kv.key, sum(kv.value::bigint)::bigint
FROM (SELECT %s%s AS bucket, tokens FROM %s%s) AS sub
CROSS JOIN LATERAL jsonb_each_text(sub.tokens) AS kv
GROUP BY %ssub.bucket, kv.key`,
			subGrp, selPrefix, bucketExpr, s.cfg.Table, where, subGrp,
		)
		tokenRows, err := s.pool.Query(ctx, tokenSQL, args...)
		if err != nil {
			return usage.TimeSeriesResult{}, fmt.Errorf("usage/postgres: timeseries token query: %w", err)
		}
		defer tokenRows.Close()

		if err := index.Merge(tokenRows); err != nil {
			return usage.TimeSeriesResult{}, err
		}
	}
	return result, nil
}
