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
	g, err := s.query().Group(q.EventQuery, q.GroupBy, q.Distinct)
	if err != nil {
		return usage.TimeSeriesResult{}, err
	}
	bucketExpr := fmt.Sprintf("date_bin(interval '%d seconds', ts, TIMESTAMPTZ 'epoch')", intervalSec)
	selPrefix, grpCols, selLabel := "", "", ""
	subGrp := ""
	if g.Expr != "" {
		selPrefix = g.Select("") + ", "
		grpCols = g.Names("") + ", "
		subGrp = g.Names("sub.") + ", "
	}
	if g.Label != "" {
		selLabel = g.Label + " AS lbl, " + g.LabelTime + " AS lbl_ts, "
	}
	scalarSQL := fmt.Sprintf(`
SELECT %s%s%s AS bucket,`+querysql.PostgresColumns+`%s
FROM %s%s
GROUP BY %sbucket
ORDER BY %sbucket`,
		selPrefix, selLabel, bucketExpr, g.Distinct, s.cfg.Table, g.Where, grpCols, grpCols)

	scalarRows, err := s.pool.Query(ctx, scalarSQL, g.Args...)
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
			subGrp, selPrefix, bucketExpr, s.cfg.Table, g.Where, subGrp,
		)
		tokenRows, err := s.pool.Query(ctx, tokenSQL, g.Args...)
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
