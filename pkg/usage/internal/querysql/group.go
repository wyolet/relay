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

	bySession bool
}

// Select lists the columns that tell the groups apart, each under the collation clause given.
func (g Grouping) Select(collate string) string {
	s := fmt.Sprintf("(%s) %s AS grp", g.Expr, collate)
	if g.bySession {
		s += fmt.Sprintf(", (lane_account_id) %s AS grp_account", collate)
	}
	return s
}

// Names lists the columns of Select by name, each after prefix.
func (g Grouping) Names(prefix string) string {
	if g.bySession {
		return prefix + "grp, " + prefix + "grp_account"
	}
	return prefix + "grp"
}

// inSession matches the events usage.BySession finds a session on.
const inSession = "session_id != '' AND lane_account_id != ''"

// Group splits the aggregated events by dim, with nothing to split by when it is "" or usage.GroupByNone. By session, a group is an account and a session id, and an event without both is left out.
func (s Store) Group(q usage.EventQuery, dim, distinct string) (Grouping, error) {
	g, err := s.Facet(q, dim)
	if err != nil {
		return Grouping{}, err
	}
	if usage.BySession(dim) {
		g.bySession = true
		g.Where += " AND " + inSession
	}
	if distinct == "" {
		return g, nil
	}
	col, ok := usage.DistinctColumn(distinct)
	if !ok {
		return Grouping{}, fmt.Errorf("usage/%s: invalid distinct %q", s.Dialect, distinct)
	}
	present := col + " != ''"
	if usage.BySession(distinct) {
		col, present = "(lane_account_id, session_id)", inSession
	}
	if s.Dialect == Postgres {
		g.Distinct = fmt.Sprintf(",\n    (count(DISTINCT %s) FILTER (WHERE %s))::bigint AS distinct_count", col, present)
	} else {
		g.Distinct = fmt.Sprintf(",\n    toInt64(uniqExactIf(%s, %s)) AS distinct_count", col, present)
	}
	return g, nil
}

// Facet splits the aggregated events by the values of dim's column alone, the empty one included.
func (s Store) Facet(q usage.EventQuery, dim string) (Grouping, error) {
	var g Grouping
	d := s.Dialect
	if dim != "" && !usage.IsValidGroupBy(dim) {
		return g, fmt.Errorf("usage/%s: invalid groupBy %q", d, dim)
	}
	g.Where, g.Args = s.Aggregate(q, dim)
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
