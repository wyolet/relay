package clickhouse

import (
	"context"
	"fmt"

	"github.com/wyolet/relay/pkg/usage"
	"github.com/wyolet/relay/pkg/usage/internal/querysql"
)

// Facet counts q.Dim's values in one GROUP BY, labelling id dimensions with their latest non-empty event-time slug.
func (s *Sink) Facet(ctx context.Context, q usage.FacetQuery) ([]usage.FacetValue, error) {
	if !usage.IsValidFacetDim(q.Dim) {
		return nil, fmt.Errorf("usage/clickhouse: invalid facet dim %q", q.Dim)
	}
	g, err := querysql.ClickHouse.Group(q.EventQuery, q.Dim, "")
	if err != nil {
		return nil, err
	}
	if g.Label == "" {
		g.Label = "''"
	}
	sql := fmt.Sprintf(`
SELECT %s AS v, %s AS lbl, toInt64(count()) AS requests
FROM %s%s
GROUP BY v
ORDER BY requests DESC, v
LIMIT %d`, g.Expr, g.Label, chTable, g.Where, usage.FacetLimit(q.Limit))

	rows, err := s.conn.Query(ctx, sql, g.Args...)
	if err != nil {
		return nil, fmt.Errorf("usage/clickhouse: facet query: %w", err)
	}
	defer rows.Close()

	var out []usage.FacetValue
	for rows.Next() {
		var fv usage.FacetValue
		if err := rows.Scan(&fv.Value, &fv.Label, &fv.Requests); err != nil {
			return nil, fmt.Errorf("usage/clickhouse: scan facet: %w", err)
		}
		out = append(out, fv)
	}
	return out, rows.Err()
}
