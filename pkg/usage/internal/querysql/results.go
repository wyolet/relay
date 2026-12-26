package querysql

import (
	"fmt"
	"time"

	"github.com/wyolet/relay/pkg/usage"
)

// Rows is the common read side of pgx and clickhouse-go. The caller closes it.
type Rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}

// Both aggregate queries select the same measures. Series add a bucket
// and, for labeled dimensions, the timestamp of the latest non-empty label.
type aggregateRow struct {
	group                  usage.GroupKey
	label                  string
	labelTime, first, last time.Time
	point                  usage.TimeSeriesPoint
}

// Bind the projection once per query. Scan reuses the destinations,
// while each returned point keeps its own token map and optional stats.
func (d Dialect) scanner(rows Rows, groupBy, distinct string, series bool) func() (aggregateRow, error) {
	var r aggregateRow
	var pgLabelTime *time.Time
	dest := make([]any, 0, 28)
	if usage.Grouped(groupBy) {
		dest = append(dest, &r.group.Value)
		if usage.BySession(groupBy) {
			dest = append(dest, &r.group.Account)
		}
		if _, ok := usage.LabelColumn(groupBy); ok {
			dest = append(dest, &r.label)
			if series {
				if d == Postgres {
					dest = append(dest, &pgLabelTime)
				} else {
					dest = append(dest, &r.labelTime)
				}
			}
		}
	}
	p := &r.point
	if series {
		dest = append(dest, &p.Bucket)
	}
	dest = append(dest, &p.Requests, &p.ErrorCount, &p.Errors4xx, &p.Errors5xx, &p.Throttled)
	if d == ClickHouse {
		dest = append(dest, &p.Tokens)
	}
	ms := &p.DurationMs
	dest = append(dest, &ms.Avg, &ms.P50, &ms.P95, &ms.P99, &ms.Max)
	// Postgres returns nullable integers. ClickHouse returns a sample count
	// and floating-point percentiles, which can be NaN when the count is zero.
	var pg struct{ avg, p50, p95, p99, max *int64 }
	var ch struct {
		count, max         int64
		avg, p50, p95, p99 float64
	}
	if d == Postgres {
		dest = append(dest, &pg.avg, &pg.p50, &pg.p95, &pg.p99, &pg.max)
	} else {
		dest = append(dest, &ch.count, &ch.avg, &ch.p50, &ch.p95, &ch.p99, &ch.max)
	}
	dest = append(dest, &p.CostNanos, &p.Unpriced, &r.first, &r.last)
	var count int64
	if distinct != "" {
		dest = append(dest, &count)
	}
	return func() (aggregateRow, error) {
		r = aggregateRow{}
		if err := rows.Scan(dest...); err != nil {
			return aggregateRow{}, err
		}
		if distinct != "" {
			p.Distinct = new(count)
		}
		if pgLabelTime != nil {
			r.labelTime = *pgLabelTime
		}
		if pg.avg != nil {
			p.TTFTMs = &usage.DurationStats{Avg: *pg.avg, P50: value(pg.p50), P95: value(pg.p95), P99: value(pg.p99), Max: value(pg.max)}
		} else if ch.count != 0 {
			p.TTFTMs = &usage.DurationStats{Avg: int64(ch.avg), P50: int64(ch.p50), P95: int64(ch.p95), P99: int64(ch.p99), Max: ch.max}
		}
		return r, nil
	}
}

func value(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

func (r *aggregateRow) extend(from, to *time.Time) {
	if from.IsZero() || r.first.Before(*from) {
		*from = r.first
	}
	if r.last.After(*to) {
		*to = r.last
	}
}

// ReadSummary returns the summary and, for Postgres, its pending token merge.
func (d Dialect) ReadSummary(rows Rows, groupBy, distinct string) (usage.SummaryResult, *TokenIndex, error) {
	var result usage.SummaryResult
	var index *TokenIndex
	if d == Postgres {
		result.Rows = []usage.SummaryRow{}
		index = newTokenIndex(groupBy, false)
	}
	var labels usage.LatestLabels
	scan := d.scanner(rows, groupBy, distinct, false)
	for rows.Next() {
		r, err := scan()
		if err != nil {
			if d == Postgres {
				return usage.SummaryResult{}, nil, fmt.Errorf("usage/postgres: scan summary scalar: %w", err)
			}
			return usage.SummaryResult{}, nil, fmt.Errorf("usage/clickhouse: scan summary: %w", err)
		}
		labels.Add(r.group.Value, r.label, r.last)
		r.extend(&result.From, &result.To)
		p := r.point
		if index != nil {
			p.Tokens = index.track(r.group, p.Bucket)
		}
		result.Rows = append(result.Rows, usage.SummaryRow{
			Group: usage.GroupLabel(groupBy, r.group), FirstSeen: r.first, LastSeen: r.last,
			Requests: p.Requests, ErrorCount: p.ErrorCount, Errors4xx: p.Errors4xx, Errors5xx: p.Errors5xx, Throttled: p.Throttled,
			DurationMs: p.DurationMs, TTFTMs: p.TTFTMs, Tokens: p.Tokens, CostNanos: p.CostNanos, Unpriced: p.Unpriced, Distinct: p.Distinct,
		})
	}
	err := rows.Err()
	if err != nil && d == Postgres {
		return usage.SummaryResult{}, nil, err
	}
	result.Labels = labels.Map()
	return result, index, err
}

// ReadSeries orders series by request count and keeps each bucket in query order.
func (d Dialect) ReadSeries(rows Rows, q usage.TimeSeriesQuery) (usage.TimeSeriesResult, *TokenIndex, error) {
	result := usage.TimeSeriesResult{Interval: q.Interval.String()}
	var index *TokenIndex
	if d == Postgres {
		index = newTokenIndex(q.GroupBy, true)
	}
	byGroup := map[usage.GroupKey]int{}
	totals := map[usage.GroupKey]int64{}
	var labels usage.LatestLabels
	scan := d.scanner(rows, q.GroupBy, q.Distinct, true)
	for rows.Next() {
		r, err := scan()
		if err != nil {
			if d == Postgres {
				return usage.TimeSeriesResult{}, nil, fmt.Errorf("usage/postgres: scan timeseries scalar: %w", err)
			}
			return usage.TimeSeriesResult{}, nil, fmt.Errorf("usage/clickhouse: scan timeseries: %w", err)
		}
		labels.Add(r.group.Value, r.label, r.labelTime)
		r.extend(&result.From, &result.To)
		i, ok := byGroup[r.group]
		if !ok {
			i = len(result.Rows)
			byGroup[r.group] = i
			result.Rows = append(result.Rows, usage.TimeSeriesRow{Group: usage.GroupLabel(q.GroupBy, r.group)})
		}
		p := r.point
		p.Bucket = p.Bucket.UTC()
		if index != nil {
			p.Tokens = index.track(r.group, p.Bucket)
		}
		result.Rows[i].Points = append(result.Rows[i].Points, p)
		totals[r.group] += p.Requests
	}
	if err := rows.Err(); err != nil {
		return usage.TimeSeriesResult{}, nil, err
	}
	usage.SortTimeSeriesRows(result.Rows, totals, q.GroupBy)
	result.Labels = labels.Map()
	return result, index, nil
}

// Postgres sums JSONB tokens in a second query. Index the maps themselves
// so reordering the series cannot change which point receives each sum.
type pointKey struct {
	group usage.GroupKey
	unix  int64
}

// TokenIndex joins Postgres token sums to the groups from the first query.
type TokenIndex struct {
	byPoint map[pointKey]map[string]int64
	groupBy string
	series  bool
}

func newTokenIndex(groupBy string, series bool) *TokenIndex {
	return &TokenIndex{byPoint: make(map[pointKey]map[string]int64), groupBy: groupBy, series: series}
}

func (idx *TokenIndex) track(group usage.GroupKey, bucket time.Time) map[string]int64 {
	tokens := make(map[string]int64)
	idx.byPoint[pointKey{group, bucket.Unix()}] = tokens
	return tokens
}

func (idx *TokenIndex) Merge(rows Rows) error {
	var group usage.GroupKey
	var key string
	var bucket time.Time
	var total int64
	var dest []any
	if usage.Grouped(idx.groupBy) {
		dest = append(dest, &group.Value)
	}
	if usage.BySession(idx.groupBy) {
		dest = append(dest, &group.Account)
	}
	if idx.series {
		dest = append(dest, &bucket)
	}
	dest = append(dest, &key, &total)
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			if idx.series {
				return fmt.Errorf("usage/postgres: scan timeseries token: %w", err)
			}
			return fmt.Errorf("usage/postgres: scan token row: %w", err)
		}
		if tokens := idx.byPoint[pointKey{group, bucket.Unix()}]; tokens != nil {
			tokens[key] = total
		}
	}
	return rows.Err()
}
