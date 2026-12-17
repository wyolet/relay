package clickhouse

import (
	"context"
	"fmt"

	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/internal/querysql"
)

// Summary returns aggregated rows grouped by q.GroupBy.
func (s *Sink) Summary(ctx context.Context, q usage.SummaryQuery) (usage.SummaryResult, error) {
	groupBy := q.GroupBy
	if groupBy == "" {
		groupBy = "source"
	}
	if !usage.IsValidGroupBy(groupBy) {
		return usage.SummaryResult{}, fmt.Errorf("usage/clickhouse: invalid groupBy %q", groupBy)
	}
	selDistinct, err := distinctSelect(q.Distinct)
	if err != nil {
		return usage.SummaryResult{}, err
	}

	grouped := usage.Grouped(groupBy)
	selGroup, groupClause, orderClause := "", ungroupedHaving, "ORDER BY requests DESC"
	var preArgs []any
	if grouped {
		grpExpr := groupBy // column name matches the GroupBy value in this schema
		if column, key, ok := usage.MapGroupKey(groupBy); ok {
			// <map>[?] binds the key (never spliced into SQL text); a missing
			// key yields '' (Map default), matching the other backends.
			grpExpr = column + "[?]"
			preArgs = []any{key}
		}
		selGroup, groupClause = grpExpr+" AS grp,", "GROUP BY grp"
		orderClause += ", grp"
	}
	labelExpr, _, labeled := latestLabelSQL(groupBy)
	if labeled {
		selGroup += " " + labelExpr + " AS lbl,"
	}

	where, args := querysql.ClickHouse.Aggregate(q.EventQuery, groupBy)
	// clickhouse-go substitutes ? placeholders in text order — the group
	// key appears in the SELECT list, ahead of the WHERE args.
	args = append(preArgs, args...)

	sql := fmt.Sprintf(`
SELECT
    %s
    toInt64(count())                    AS requests,
    `+errorSelectSQL+`,
    sumMap(tokens)                      AS tokens,
    toInt64(avg(duration_ms))           AS avg_ms,
    toInt64(quantile(0.5)(duration_ms)) AS p50,
    toInt64(quantile(0.95)(duration_ms)) AS p95,
    toInt64(quantile(0.99)(duration_ms)) AS p99,
    max(duration_ms)                    AS max_ms,
    `+ttftSelectSQL+`,
    `+costSelectSQL+`,
    min(ts)                             AS first_seen,
    max(ts)                             AS last_seen%s
FROM %s%s
%s
%s`,
		selGroup, selDistinct, chTable, where, groupClause, orderClause)

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return usage.SummaryResult{}, fmt.Errorf("usage/clickhouse: summary query: %w", err)
	}
	defer rows.Close()
	result, _, err := querysql.ClickHouse.ReadSummary(rows, groupBy, q.Distinct)
	return result, err
}
