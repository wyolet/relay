package querysql

import "github.com/wyolet/relay/pkg/usage"

// ScanSessionStats reads the one row both stores answer usage.Reader.SessionStats with: the sessions, those with an unpriced request and those with a cache hit share; the sums of cost, tokens, requests and share, the last in usage.ShareUnits; then median, 95th percentile and maximum of each of the four.
func ScanSessionStats(row interface{ Scan(dest ...any) error }) (usage.SessionStats, error) {
	var out usage.SessionStats
	var share usage.SessionFigures
	var withShare, cost, tokens, requests, shareUnits int64
	if err := row.Scan(&out.Sessions, &out.UnpricedSessions, &withShare,
		&cost, &tokens, &requests, &shareUnits,
		&out.CostNanos.P50, &out.CostNanos.P95, &out.CostNanos.Max,
		&out.Tokens.P50, &out.Tokens.P95, &out.Tokens.Max,
		&out.Requests.P50, &out.Requests.P95, &out.Requests.Max,
		&share.P50, &share.P95, &share.Max); err != nil {
		return usage.SessionStats{}, err
	}
	out.CostNanos.SetAvg(cost, out.Sessions)
	out.Tokens.SetAvg(tokens, out.Sessions)
	out.Requests.SetAvg(requests, out.Sessions)
	if withShare > 0 {
		share.SetShareAvg(shareUnits, withShare)
		out.CacheHitShare = &share
	}
	return out, nil
}
