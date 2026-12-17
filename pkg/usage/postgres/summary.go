package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/internal/querysql"
)

// Summary returns aggregated rows grouped by q.GroupBy. Token sums are
// computed by unnesting the jsonb map in SQL; latency percentiles use
// percentile_cont. Both queries share the same WHERE and are merged in Go.
func (s *Sink) Summary(ctx context.Context, q usage.SummaryQuery) (usage.SummaryResult, error) {
	groupBy := q.GroupBy
	if groupBy == "" {
		groupBy = "source"
	}
	if !usage.IsValidGroupBy(groupBy) {
		return usage.SummaryResult{}, fmt.Errorf("usage/postgres: invalid groupBy %q", groupBy)
	}
	selDistinct, err := distinctSelect(q.Distinct)
	if err != nil {
		return usage.SummaryResult{}, err
	}

	where, args := querysql.Postgres.Aggregate(q.EventQuery, groupBy)
	grouped := usage.Grouped(groupBy)
	selGroup, subGroup, groupClause, orderClause := "", "", ungroupedHaving, "ORDER BY requests DESC"
	if grouped {
		var grpExpr string
		grpExpr, args = groupExpr(groupBy, args)
		// The C collation orders the equal-count tiebreak bytewise, like the other backends.
		selGroup, subGroup, groupClause = "("+grpExpr+`) COLLATE "C" AS grp,`, "sub.grp, ", "GROUP BY grp"
		orderClause += ", grp"
	}
	// The label is an aggregate, so it joins the scalar query only, never the token subquery's row list.
	selLabel := ""
	labelExpr, _, labeled := latestLabelSQL(groupBy)
	if labeled {
		selLabel = labelExpr + " AS lbl,"
	}

	// Query 1: scalar aggregates + latency percentiles.
	scalarSQL := fmt.Sprintf(`
SELECT
    %s%s
    count(*)::bigint                                         AS requests,
    `+errorSelectSQL+`,
    trunc(avg(duration_ms))::bigint                          AS avg_ms,
    percentile_cont(0.5) WITHIN GROUP (ORDER BY duration_ms)::bigint AS p50,
    percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms)::bigint AS p95,
    percentile_cont(0.99) WITHIN GROUP (ORDER BY duration_ms)::bigint AS p99,
    max(duration_ms)                                         AS max_ms,
    `+ttftSelectSQL+`,
    `+costSelectSQL+`,
    min(ts)                                                  AS first_seen,
    max(ts)                                                  AS last_seen%s
FROM %s%s
%s
%s`,
		selGroup, selLabel, selDistinct, s.cfg.Table, where, groupClause, orderClause,
	)

	scalarRows, err := s.pool.Query(ctx, scalarSQL, args...)
	if err != nil {
		return usage.SummaryResult{}, fmt.Errorf("usage/postgres: summary scalar query: %w", err)
	}
	defer scalarRows.Close()

	type scalarRow struct {
		grp, label string
		requests   int64
		errs       errorCols
		avgMs      int64
		p50, p95   int64
		p99, maxMs int64
		ttft       ttftCols
		cost       int64
		unpriced   int64
		first      time.Time
		last       time.Time
		distinct   int64
	}
	var scalars []scalarRow
	for scalarRows.Next() {
		var r scalarRow
		dest := []any{&r.requests, &r.errs.total, &r.errs.c4xx, &r.errs.c5xx, &r.errs.throttled,
			&r.avgMs, &r.p50, &r.p95, &r.p99, &r.maxMs,
			&r.ttft.avg, &r.ttft.p50, &r.ttft.p95, &r.ttft.p99, &r.ttft.max,
			&r.cost, &r.unpriced,
			&r.first, &r.last}
		switch {
		case labeled:
			dest = append([]any{&r.grp, &r.label}, dest...)
		case grouped:
			dest = append([]any{&r.grp}, dest...)
		}
		if selDistinct != "" {
			dest = append(dest, &r.distinct)
		}
		if err := scalarRows.Scan(dest...); err != nil {
			return usage.SummaryResult{}, fmt.Errorf("usage/postgres: scan summary scalar: %w", err)
		}
		scalars = append(scalars, r)
	}
	if err := scalarRows.Err(); err != nil {
		return usage.SummaryResult{}, err
	}

	groupIdx := make(map[string]int, len(scalars))
	rows := make([]usage.SummaryRow, len(scalars))
	var labels usage.LatestLabels
	for i, r := range scalars {
		groupIdx[r.grp] = i
		labels.Add(r.grp, r.label, r.last)
		rows[i] = usage.SummaryRow{
			Group:      usage.GroupLabel(groupBy, r.grp),
			Requests:   r.requests,
			ErrorCount: r.errs.total,
			Errors4xx:  r.errs.c4xx,
			Errors5xx:  r.errs.c5xx,
			Throttled:  r.errs.throttled,
			Tokens:     map[string]int64{},
			DurationMs: usage.DurationStats{Avg: r.avgMs, P50: r.p50, P95: r.p95, P99: r.p99, Max: r.maxMs},
			TTFTMs:     r.ttft.stats(),
			FirstSeen:  r.first,
			LastSeen:   r.last,
			CostNanos:  r.cost,
			Unpriced:   r.unpriced,
			Distinct:   distinctCount(q.Distinct, r.distinct),
		}
	}

	// Query 2: token sums per group via jsonb_each_text. The filtered rows are
	// wrapped in a subquery so WHERE precedes the CROSS JOIN LATERAL.
	if len(scalars) > 0 {
		tokenSQL := fmt.Sprintf(`
SELECT %skv.key, sum(kv.value::bigint)::bigint
FROM (SELECT %s tokens FROM %s%s) AS sub
CROSS JOIN LATERAL jsonb_each_text(sub.tokens) AS kv
GROUP BY %skv.key`,
			subGroup, selGroup, s.cfg.Table, where, subGroup,
		)
		tokenRows, err := s.pool.Query(ctx, tokenSQL, args...)
		if err != nil {
			return usage.SummaryResult{}, fmt.Errorf("usage/postgres: summary token query: %w", err)
		}
		defer tokenRows.Close()

		for tokenRows.Next() {
			var grp, key string
			var val int64
			dest := []any{&key, &val}
			if grouped {
				dest = append([]any{&grp}, dest...)
			}
			if err := tokenRows.Scan(dest...); err != nil {
				return usage.SummaryResult{}, fmt.Errorf("usage/postgres: scan token row: %w", err)
			}
			if idx, ok := groupIdx[grp]; ok {
				rows[idx].Tokens[key] = val
			}
		}
		if err := tokenRows.Err(); err != nil {
			return usage.SummaryResult{}, err
		}
	}

	var result usage.SummaryResult
	result.Rows = rows
	result.Labels = labels.Map()
	for _, r := range rows {
		if result.From.IsZero() || r.FirstSeen.Before(result.From) {
			result.From = r.FirstSeen
		}
		if r.LastSeen.After(result.To) {
			result.To = r.LastSeen
		}
	}
	return result, nil
}
