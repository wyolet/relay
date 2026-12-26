package usage

import (
	"math"
	"slices"

	sdkusage "github.com/wyolet/relay/sdk/usage"
)

// SessionStats are figures across the sessions Reader.Sessions finds for a query with at least one request in their row, without a page limit. The figures are 0 when there is no session.
type SessionStats struct {
	Sessions         int64           `json:"sessions"                  doc:"Sessions with at least one counted request, the ones the figures are taken over."`
	UnpricedSessions int64           `json:"unpriced_sessions"         doc:"Sessions with at least one counted request that has no cost. Their cost_nanos leaves those requests out, so it is lower than what they cost."`
	CostNanos        SessionFigures  `json:"cost_nanos"                doc:"Cost of a session's priced requests, in nano-USD."`
	Tokens           SessionFigures  `json:"tokens"                    doc:"All tokens of a session: input, cache_read, cache_creation and output."`
	Requests         SessionFigures  `json:"requests"                  doc:"Counted requests of a session."`
	CacheHitShare    *SessionFigures `json:"cache_hit_share,omitempty" doc:"Cache reads of a session divided by all its prompt tokens, over the sessions that have prompt tokens; absent when none has."`
}

// SessionFigures describe one number across sessions. A percentile is the smallest value that at least that share of the sessions does not exceed, so it is always the value of a session.
type SessionFigures struct {
	Avg float64 `json:"avg" doc:"Mean."`
	P50 float64 `json:"p50" doc:"Median: the lower of the two middle values when their number is even."`
	P95 float64 `json:"p95" doc:"95th percentile, the value of a session."`
	Max float64 `json:"max" doc:"Maximum."`
}

// ShareUnits is the number of equal parts a store counts a share in to sum it: a sum of fractions depends on the order they are added in, a sum of whole numbers does not.
const ShareUnits = 1e9

// SessionStatsOf evaluates q over the events of a scan-style backend.
func SessionStatsOf(events []Event, q EventQuery) SessionStats {
	var stats SessionStats
	var costs, tokens, requests []int64
	var shares []float64
	var shareUnits int64
	refusals := CountsRefused(q, sessionDim)
	for _, evs := range matchingSessions(events, q) {
		s := sessionOf(evs, refusals)
		if s.Requests == 0 {
			continue
		}
		stats.Sessions++
		if s.Unpriced > 0 {
			stats.UnpricedSessions++
		}
		costs = append(costs, s.CostNanos)
		tokens = append(tokens, sdkusage.Tokens(s.Tokens).PromptTokens()+s.Tokens["output"])
		requests = append(requests, s.Requests)
		if s.CacheHitShare != nil {
			shares = append(shares, *s.CacheHitShare)
			shareUnits += int64(math.RoundToEven(*s.CacheHitShare * ShareUnits))
		}
	}
	stats.CostNanos, stats.Tokens, stats.Requests = countFigures(costs), countFigures(tokens), countFigures(requests)
	if len(shares) > 0 {
		figures := rankFigures(shares)
		figures.SetShareAvg(shareUnits, int64(len(shares)))
		stats.CacheHitShare = &figures
	}
	return stats
}

func countFigures(values []int64) SessionFigures {
	figures := rankFigures(values)
	var sum int64
	for _, v := range values {
		sum += v
	}
	figures.SetAvg(sum, int64(len(values)))
	return figures
}

// rankFigures sorts values and sets every figure but the average.
func rankFigures[T int64 | float64](values []T) SessionFigures {
	n := len(values)
	if n == 0 {
		return SessionFigures{}
	}
	slices.Sort(values)
	percentile := func(p int) float64 { return float64(values[(n*p+99)/100-1]) }
	return SessionFigures{P50: percentile(50), P95: percentile(95), Max: float64(values[n-1])}
}

// SetAvg sets the average of n values from their sum.
func (f *SessionFigures) SetAvg(sum, n int64) {
	f.Avg = 0
	if n > 0 {
		f.Avg = float64(sum) / float64(n)
	}
}

// SetShareAvg sets the average of n shares from their sum in ShareUnits, each rounded half to even.
func (f *SessionFigures) SetShareAvg(sum, n int64) {
	f.Avg = 0
	if n > 0 {
		f.Avg = float64(sum) / (ShareUnits * float64(n))
	}
}
