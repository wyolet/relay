package usage

import (
	"cmp"
	"fmt"
	"net/http"
	"sort"
	"time"
)

// measurements accumulates the same counters for a whole group or one
// bucket of its time series. Time bounds and labels belong to the caller.
type measurements struct {
	count            int64
	errs             errorCounts
	tokens           map[string]int64
	latencies, ttfts []int64
	cost, unpriced   int64
	distinct         distinctValues
}

func (m *measurements) add(ev *Event, distinct string) {
	if m.count == 0 {
		m.tokens = map[string]int64{}
		m.distinct = newDistinctValues(distinct)
	}
	m.count++
	m.distinct.add(*ev, distinct)
	m.errs.add(ev.Status)
	for k, v := range ev.Tokens {
		m.tokens[k] += v
	}
	m.latencies = append(m.latencies, ev.DurationMs)
	if ttft, ok := ttftUs(*ev); ok {
		m.ttfts = append(m.ttfts, ttft)
	}
	if ev.CostNanos != nil {
		m.cost += *ev.CostNanos
	} else {
		m.unpriced++
	}
}

// Summarize groups the (already-filtered) events by groupBy and builds
// per-group totals + latency percentiles, sorted by request count desc.
// LogOnly events (pre-upstream rejections) are skipped — they belong to
// the logs view, not usage stats — except relay refusals when grouping by
// refusal. Returns an error for an unknown groupBy dimension.
func Summarize(events []Event, groupBy string) (SummaryResult, error) {
	return SummarizeWithDistinct(events, groupBy, "", groupBy == "refusal")
}

// SummarizeWithDistinct is Summarize plus SummaryRow.Distinct over the distinct dimension (a ValidDistinct entry; "" for none). refusals counts relay's log-only refusals too (CountsRefused).
func SummarizeWithDistinct(events []Event, groupBy, distinct string, refusals bool) (SummaryResult, error) {
	if groupBy == "" {
		groupBy = "source"
	}
	if !IsValidGroupBy(groupBy) {
		return SummaryResult{}, fmt.Errorf("usage.Summarize: invalid group_by %q", groupBy)
	}
	if _, ok := DistinctColumn(distinct); distinct != "" && !ok {
		return SummaryResult{}, fmt.Errorf("usage.Summarize: invalid distinct %q", distinct)
	}

	type bucket struct {
		measurements
		first, last time.Time
	}
	groups := map[GroupKey]*bucket{}
	var labels LatestLabels
	from, to := time.Time{}, time.Time{}

	for _, ev := range events {
		if !ev.Aggregated(refusals) {
			continue
		}
		key, ok := groupOf(ev, groupBy)
		if !ok {
			continue
		}
		labels.addEvent(groupBy, key.Value, ev)
		b, ok := groups[key]
		if !ok {
			b = &bucket{first: ev.Timestamp, last: ev.Timestamp}
			groups[key] = b
		}
		b.add(&ev, distinct)
		if ev.Timestamp.Before(b.first) {
			b.first = ev.Timestamp
		}
		if ev.Timestamp.After(b.last) {
			b.last = ev.Timestamp
		}
		if from.IsZero() || ev.Timestamp.Before(from) {
			from = ev.Timestamp
		}
		if ev.Timestamp.After(to) {
			to = ev.Timestamp
		}
	}

	rows := make([]SummaryRow, 0, len(groups))
	for key, b := range groups {
		rows = append(rows, SummaryRow{
			Group:      GroupLabel(groupBy, key),
			Requests:   b.count,
			ErrorCount: b.errs.total,
			Errors4xx:  b.errs.c4xx,
			Errors5xx:  b.errs.c5xx,
			Throttled:  b.errs.throttled,
			Tokens:     b.tokens,
			DurationMs: durationStats(b.latencies),
			TTFTMs:     ttftStats(b.ttfts),
			FirstSeen:  b.first,
			LastSeen:   b.last,
			CostNanos:  b.cost,
			Unpriced:   b.unpriced,
			Distinct:   b.distinct.count(),
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Requests != rows[j].Requests {
			return rows[i].Requests > rows[j].Requests
		}
		return compareGroups(rows[i].Group, rows[j].Group, groupBy) < 0
	})
	return SummaryResult{Rows: rows, Labels: labels.Map(), From: from, To: to}, nil
}

// Bucketize groups the (already-filtered) events into time buckets of
// width interval, optionally split into one series per groupBy dimension.
// Buckets align to the Unix epoch (bucketStart = floor(unix/intervalSec));
// empty buckets are omitted. Points within a series are ordered
// oldest-first; series (rows) are ordered by total request count desc.
// Returns an error for a non-positive interval or unknown groupBy.
func Bucketize(events []Event, interval time.Duration, groupBy string) (TimeSeriesResult, error) {
	return BucketizeWithDistinct(events, interval, groupBy, "", groupBy == "refusal")
}

// BucketizeWithDistinct is Bucketize plus TimeSeriesPoint.Distinct over the distinct dimension (a ValidDistinct entry; "" for none). refusals counts relay's log-only refusals too (CountsRefused).
func BucketizeWithDistinct(events []Event, interval time.Duration, groupBy, distinct string, refusals bool) (TimeSeriesResult, error) {
	if interval <= 0 {
		return TimeSeriesResult{}, fmt.Errorf("usage.Bucketize: interval must be > 0")
	}
	if groupBy != "" && !IsValidGroupBy(groupBy) {
		return TimeSeriesResult{}, fmt.Errorf("usage.Bucketize: invalid group_by %q", groupBy)
	}
	if _, ok := DistinctColumn(distinct); distinct != "" && !ok {
		return TimeSeriesResult{}, fmt.Errorf("usage.Bucketize: invalid distinct %q", distinct)
	}
	intervalSec := int64(interval / time.Second)
	if intervalSec <= 0 {
		return TimeSeriesResult{}, fmt.Errorf("usage.Bucketize: interval must be >= 1s")
	}

	// series -> bucketUnix -> point
	series := map[GroupKey]map[int64]*measurements{}
	totals := map[GroupKey]int64{}
	var labels LatestLabels
	from, to := time.Time{}, time.Time{}

	for _, ev := range events {
		if !ev.Aggregated(refusals) {
			continue
		}
		sk, ok := groupOf(ev, groupBy)
		if !ok {
			continue
		}
		labels.addEvent(groupBy, sk.Value, ev)
		buckets, ok := series[sk]
		if !ok {
			buckets = map[int64]*measurements{}
			series[sk] = buckets
		}
		bu := ev.Timestamp.Unix() - (ev.Timestamp.Unix() % intervalSec)
		p, ok := buckets[bu]
		if !ok {
			p = &measurements{}
			buckets[bu] = p
		}
		p.add(&ev, distinct)
		totals[sk]++
		if from.IsZero() || ev.Timestamp.Before(from) {
			from = ev.Timestamp
		}
		if ev.Timestamp.After(to) {
			to = ev.Timestamp
		}
	}

	rows := make([]TimeSeriesRow, 0, len(series))
	for sk, buckets := range series {
		bus := make([]int64, 0, len(buckets))
		for bu := range buckets {
			bus = append(bus, bu)
		}
		sort.Slice(bus, func(i, j int) bool { return bus[i] < bus[j] })

		points := make([]TimeSeriesPoint, 0, len(bus))
		for _, bu := range bus {
			p := buckets[bu]
			points = append(points, TimeSeriesPoint{
				Bucket:     time.Unix(bu, 0).UTC(),
				Requests:   p.count,
				ErrorCount: p.errs.total,
				Errors4xx:  p.errs.c4xx,
				Errors5xx:  p.errs.c5xx,
				Throttled:  p.errs.throttled,
				Tokens:     p.tokens,
				DurationMs: durationStats(p.latencies),
				TTFTMs:     ttftStats(p.ttfts),
				CostNanos:  p.cost,
				Unpriced:   p.unpriced,
				Distinct:   p.distinct.count(),
			})
		}
		rows = append(rows, TimeSeriesRow{Group: GroupLabel(groupBy, sk), Points: points})
	}
	SortTimeSeriesRows(rows, totals, groupBy)

	return TimeSeriesResult{Rows: rows, Labels: labels.Map(), From: from, To: to}, nil
}

// errorCounts tallies ErrorCount and its status-class split for one row (invariant on SummaryRow).
type errorCounts struct {
	total, c4xx, c5xx, throttled int64
}

func (c *errorCounts) add(status int) {
	if status < 400 {
		return
	}
	c.total++
	if status < 500 {
		c.c4xx++
	} else {
		c.c5xx++
	}
	if status == http.StatusTooManyRequests {
		c.throttled++
	}
}

// SortTimeSeriesRows orders series by total request count desc, with the
// group value as a stable tiebreak. totals is keyed by the series key
// (the zero key for the single-series case). Shared
// by the in-memory Bucketize path and the SQL backends so all readers
// return series in the same order.
func SortTimeSeriesRows(rows []TimeSeriesRow, totals map[GroupKey]int64, groupBy string) {
	sort.Slice(rows, func(i, j int) bool {
		ti, tj := totals[labeledGroup(rows[i].Group, groupBy)], totals[labeledGroup(rows[j].Group, groupBy)]
		if ti != tj {
			return ti > tj
		}
		return compareGroups(rows[i].Group, rows[j].Group, groupBy) < 0
	})
}

// labeledGroup is the key GroupLabel built label from.
func labeledGroup(label map[string]string, groupBy string) GroupKey {
	key := GroupKey{Value: label[groupBy]}
	if BySession(groupBy) {
		key.Account = label["lane_account_id"]
	}
	return key
}

// compareGroups orders two groups by value, then by account.
func compareGroups(a, b map[string]string, groupBy string) int {
	ka, kb := labeledGroup(a, groupBy), labeledGroup(b, groupBy)
	return cmp.Or(cmp.Compare(ka.Value, kb.Value), cmp.Compare(ka.Account, kb.Account))
}
