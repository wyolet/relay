package file

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/wyolet/relay/pkg/usage"
)

var _ usage.Reader = (*Reader)(nil)

// Reader is a usage.Reader backed by the same JSONL file Sink writes to.
// Linear scan per query — fine for dogfood files (MB range, thousands of
// events). For production-scale (millions of events, GB-scale files), use
// the ClickHouse backend instead.
type Reader struct {
	path string
}

// NewReader constructs a Reader for path. Path must match the Sink the
// relay is currently writing to.
func NewReader(path string) *Reader {
	return &Reader{path: path}
}

// Events streams the file, applies filters, returns the newest matching
// events up to q.Limit.
func (r *Reader) Events(_ context.Context, q usage.EventQuery) ([]usage.Event, error) {
	all, err := r.scan()
	if err != nil {
		return nil, err
	}
	return usage.WithoutSessionFields(usage.SortAndLimit(usage.FilterEvents(all, q), q)), nil
}

// Count streams the file and counts the events Events would match, up to limit.
func (r *Reader) Count(_ context.Context, q usage.EventQuery, limit int) (int64, error) {
	all, err := r.scan()
	if err != nil {
		return 0, err
	}
	return usage.CountEvents(all, q, limit), nil
}

// Summary streams the file, applies filters, builds per-group aggregates
// including latency percentiles.
func (r *Reader) Summary(_ context.Context, q usage.SummaryQuery) (usage.SummaryResult, error) {
	all, err := r.scan()
	if err != nil {
		return usage.SummaryResult{}, err
	}
	return usage.SummarizeWithDistinct(usage.FilterEvents(all, q.EventQuery), q.GroupBy, q.Distinct, usage.CountsRefused(q.EventQuery, q.GroupBy))
}

// TimeSeries streams the file, applies filters, and buckets the matching
// events into time series via usage.Bucketize.
func (r *Reader) TimeSeries(_ context.Context, q usage.TimeSeriesQuery) (usage.TimeSeriesResult, error) {
	all, err := r.scan()
	if err != nil {
		return usage.TimeSeriesResult{}, err
	}
	res, err := usage.BucketizeWithDistinct(usage.FilterEvents(all, q.EventQuery), q.Interval, q.GroupBy, q.Distinct, usage.CountsRefused(q.EventQuery, q.GroupBy))
	if err != nil {
		return usage.TimeSeriesResult{}, err
	}
	res.Interval = q.Interval.String()
	return res, nil
}

// Facet streams the file, applies filters, and counts q.Dim's values via usage.TopValues.
func (r *Reader) Facet(_ context.Context, q usage.FacetQuery) ([]usage.FacetValue, error) {
	all, err := r.scan()
	if err != nil {
		return nil, err
	}
	return usage.TopValues(usage.FilterEvents(all, q.EventQuery), q.Dim, q.Limit, usage.CountsRefused(q.EventQuery, q.Dim))
}

// Sessions streams the file and builds the matching sessions from its events.
func (r *Reader) Sessions(_ context.Context, q usage.SessionQuery) ([]usage.Session, error) {
	all, err := r.scan()
	if err != nil {
		return nil, err
	}
	return usage.Sessions(all, q)
}

// RunningCalls streams the file and returns the calls its newest matching event reports as running.
func (r *Reader) RunningCalls(_ context.Context, q usage.EventQuery) ([]usage.RunningCall, error) {
	all, err := r.scan()
	if err != nil {
		return nil, err
	}
	return usage.NewestRunningCalls(all, q), nil
}

// SessionStats streams the file and works out the figures across the matching sessions.
func (r *Reader) SessionStats(_ context.Context, q usage.EventQuery) (usage.SessionStats, error) {
	all, err := r.scan()
	if err != nil {
		return usage.SessionStats{}, err
	}
	return usage.SessionStatsOf(all, q), nil
}

// EraseSessions refuses when a reached session has a title or metadata: the file is only appended to.
func (r *Reader) EraseSessions(_ context.Context, e usage.SessionErase) (int64, error) {
	all, err := r.scan()
	if err != nil {
		return 0, err
	}
	return 0, usage.RefuseSessionErase(all, e)
}

// scan reads every event in the file (no filter/limit; callers evaluate
// via usage.FilterEvents). A missing file yields an empty slice, not an
// error — useful at boot before any request has fired.
func (r *Reader) scan() ([]usage.Event, error) {
	f, err := os.Open(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("usage/file.Reader: open %q: %w", r.path, err)
	}
	defer f.Close()

	var out []usage.Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev usage.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			// Skip malformed lines silently — better to lose one event
			// than to fail the whole query.
			continue
		}
		out = append(out, ev)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("usage/file.Reader: scan: %w", err)
	}
	return out, nil
}
