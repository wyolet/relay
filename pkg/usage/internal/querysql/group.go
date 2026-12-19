package querysql

import (
	"fmt"

	"github.com/wyolet/relay/pkg/usage"
)

// Grouping holds the SQL expressions and their bindings together. Labels
// belong only to the scalar query, never the Postgres token subquery.
type Grouping struct {
	Expr, Label, LabelTime string
	Distinct, Where        string
	Args                   []any
}

func (d Dialect) Group(q usage.EventQuery, dim, distinct string) (Grouping, error) {
	var g Grouping
	if dim != "" && !usage.IsValidGroupBy(dim) {
		return g, fmt.Errorf("usage/%s: invalid groupBy %q", d, dim)
	}
	if distinct != "" {
		col, ok := usage.DistinctColumn(distinct)
		if !ok {
			return g, fmt.Errorf("usage/%s: invalid distinct %q", d, distinct)
		}
		if d == Postgres {
			g.Distinct = fmt.Sprintf(",\n    (count(DISTINCT %s) FILTER (WHERE %s <> ''))::bigint AS distinct_count", col, col)
		} else {
			g.Distinct = fmt.Sprintf(",\n    toInt64(uniqExactIf(%s, %s != '')) AS distinct_count", col, col)
		}
	}
	g.Where, g.Args = d.Aggregate(q, dim)
	if !usage.Grouped(dim) {
		return g, nil
	}
	g.Expr = dim
	if column, key, ok := usage.MapGroupKey(dim); ok {
		// The map key in SELECT precedes WHERE in ClickHouse. Postgres
		// placeholders explicitly number it after the filter parameters.
		if d == ClickHouse {
			g.Expr = column + "[?]"
			g.Args = append([]any{key}, g.Args...)
		} else {
			g.Args = append(g.Args, key)
			g.Expr = fmt.Sprintf("COALESCE(%s->>$%d, '')", column, len(g.Args))
		}
	}
	if col, ok := usage.LabelColumn(dim); ok {
		if d == Postgres {
			g.Label = fmt.Sprintf("COALESCE((array_agg(%s ORDER BY ts DESC) FILTER (WHERE %s <> ''))[1], '')", col, col)
			g.LabelTime = fmt.Sprintf("max(ts) FILTER (WHERE %s <> '')", col)
		} else {
			g.Label = fmt.Sprintf("argMaxIf(%s, ts, %s != '')", col, col)
			g.LabelTime = fmt.Sprintf("maxIf(ts, %s != '')", col)
		}
	}
	return g, nil
}
