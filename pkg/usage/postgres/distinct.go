package postgres

import (
	"fmt"

	"github.com/wyolet/relay/pkg/usage"
)

// distinctSelect is the trailing SELECT entry counting dim's distinct non-empty values, "" when dim is unset. The column comes from the usage.DistinctColumn allowlist.
func distinctSelect(dim string) (string, error) {
	if dim == "" {
		return "", nil
	}
	col, ok := usage.DistinctColumn(dim)
	if !ok {
		return "", fmt.Errorf("usage/postgres: invalid distinct %q", dim)
	}
	return fmt.Sprintf(",\n    (count(DISTINCT %s) FILTER (WHERE %s <> ''))::bigint AS distinct_count", col, col), nil
}
