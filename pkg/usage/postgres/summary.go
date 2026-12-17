package postgres

import (
	"context"
	"fmt"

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
	result, index, err := querysql.Postgres.ReadSummary(scalarRows, groupBy, q.Distinct)
	if err != nil {
		return usage.SummaryResult{}, err
	}
	if len(result.Rows) > 0 {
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

		if err := index.Merge(tokenRows); err != nil {
			return usage.SummaryResult{}, err
		}
	}
	return result, nil
}
