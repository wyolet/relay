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
	g, err := chQuery.Group(q.EventQuery, groupBy, q.Distinct)
	if err != nil {
		return usage.SummaryResult{}, err
	}
	// HAVING removes the default aggregate row for an empty window.
	selGroup, groupClause, orderClause := "", "HAVING count() > 0", "ORDER BY requests DESC"
	if g.Expr != "" {
		selGroup = g.Select("") + ","
		groupClause = "GROUP BY " + g.Names("")
		orderClause += ", " + g.Names("")
	}
	selLabel := ""
	if g.Label != "" {
		selLabel = g.Label + " AS lbl,"
	}
	sql := fmt.Sprintf(`
SELECT %s%s`+querysql.ClickHouseColumns+`%s
FROM %s%s
%s
%s`,
		selGroup, selLabel, g.Distinct, chTable, g.Where, groupClause, orderClause)

	rows, err := s.conn.Query(ctx, sql, g.Args...)
	if err != nil {
		return usage.SummaryResult{}, fmt.Errorf("usage/clickhouse: summary query: %w", err)
	}
	defer rows.Close()
	result, _, err := querysql.ClickHouse.ReadSummary(rows, groupBy, q.Distinct)
	return result, err
}
