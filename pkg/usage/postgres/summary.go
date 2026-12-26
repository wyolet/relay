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
	g, err := s.query().Group(q.EventQuery, groupBy, q.Distinct)
	if err != nil {
		return usage.SummaryResult{}, err
	}
	// HAVING removes the default aggregate row for an empty window.
	selGroup, groupClause, orderClause := "", "HAVING count(*) > 0", "ORDER BY requests DESC"
	subGroup := ""
	if g.Expr != "" {
		// Match the other readers' bytewise tiebreak.
		selGroup = g.Select(`COLLATE "C"`) + ","
		subGroup = g.Names("sub.") + ", "
		groupClause = "GROUP BY " + g.Names("")
		orderClause += ", " + g.Names("")
	}
	selLabel := ""
	if g.Label != "" {
		selLabel = g.Label + " AS lbl,"
	}
	scalarSQL := fmt.Sprintf(`
SELECT %s%s`+querysql.PostgresColumns+`%s
FROM %s%s
%s
%s`,
		selGroup, selLabel, g.Distinct, s.cfg.Table, g.Where, groupClause, orderClause,
	)

	scalarRows, err := s.pool.Query(ctx, scalarSQL, g.Args...)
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
			subGroup, selGroup, s.cfg.Table, g.Where, subGroup,
		)
		tokenRows, err := s.pool.Query(ctx, tokenSQL, g.Args...)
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
