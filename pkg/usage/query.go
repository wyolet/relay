package usage

import (
	"context"
	"time"
)

// Sink consumes usage events. Implementations are expected to be
// non-blocking from the Emitter drain goroutine's perspective — slow
// I/O belongs inside the sink's own buffering, not in the caller.
//
// A backend that needs a graceful drain (flush buffered rows, close a
// remote connection) additionally implements Closer; the Emitter calls
// Close after draining at shutdown.
type Sink interface {
	// Write delivers one event. The error is logged by the Emitter;
	// returning non-nil does not stop subsequent events.
	Write(ev Event) error
}

// BatchWriter is the optional bulk path of a Sink: the Emitter hands each
// drained batch to WriteBatch in one call, and falls back to one Write per
// event for a Sink without it. The slice is reused once the call returns.
type BatchWriter interface {
	// WriteBatch delivers evs in order. An error may leave a prefix of the
	// batch written; the Emitter logs it and moves on, as for Write.
	WriteBatch(evs []Event) error
}

// Closer is the optional shutdown contract for a Sink. The Emitter
// type-asserts each sink for it on Close and, when present, calls Close
// after the queue drains — giving buffered/remote backends (ClickHouse,
// valkey) a chance to flush their final batch before exit.
type Closer interface {
	Close() error
}

// Reader is the read-side counterpart to Sink. Implementations satisfy
// this against whatever backing store carries usage events — JSONL file,
// ClickHouse, valkey, in-memory for tests. Consumers (HTTP endpoints,
// CLI) depend on the interface, not the backend.
type Reader interface {
	// Events returns raw events matching q, newest first or, with
	// q.OldestFirst, oldest first, capped at q.Limit.
	Events(ctx context.Context, q EventQuery) ([]Event, error)

	// Count returns how many events Events would match without a page limit, LogOnly events included; q.Limit and the cursor are ignored. Counting stops past limit (<= 0 counts all), so a caller passes cap+1 and reads n > cap as "more than cap".
	Count(ctx context.Context, q EventQuery, limit int) (int64, error)

	// Summary returns aggregated rows grouped by q.GroupBy. Each row
	// carries totals + latency percentiles over the events matching
	// the filter. Rows are sorted by Requests descending. LogOnly
	// events (pre-upstream rejections) are excluded from aggregation —
	// every backend must apply the Event.LogOnly predicate. The same
	// exclusion applies to TimeSeries; Events listings keep them.
	Summary(ctx context.Context, q SummaryQuery) (SummaryResult, error)

	// TimeSeries returns one or more series of time-bucketed aggregates
	// over the filtered set. With an empty GroupBy a single series is
	// returned; with a GroupBy dimension, one series per distinct value.
	// Buckets are aligned to the Unix epoch by q.Interval and ordered
	// oldest-first within each series.
	TimeSeries(ctx context.Context, q TimeSeriesQuery) (TimeSeriesResult, error)

	// Facet returns the most frequent values of q.Dim over the filtered set with their request counts, requests desc then value asc, capped at FacetLimit(q.Limit). It counts what Summary counts (LogOnly excluded) and nothing else; the empty value is a value like any other.
	Facet(ctx context.Context, q FacetQuery) ([]FacetValue, error)

	// Sessions returns the sessions with a request matching q, log-only requests included, the one with the newest matching request first. One session alone is the query for its account and its id.
	Sessions(ctx context.Context, q SessionQuery) ([]Session, error)

	// RunningCalls returns Event.RunningCalls of the newest event matching q that has them, nil when none has.
	RunningCalls(ctx context.Context, q EventQuery) ([]RunningCall, error)

	// SessionStats returns figures across every session Sessions finds for q with Requests above 0; q.Limit is ignored. Backends agree exactly on the same records.
	SessionStats(ctx context.Context, q EventQuery) (SessionStats, error)

	// EraseSessions clears what e reaches and returns how many of those sessions had a title or metadata. A backend that cannot returns ErrSessionEraseUnsupported when there is something to clear.
	EraseSessions(ctx context.Context, e SessionErase) (int64, error)
}

// EventQuery filters the raw event stream. All fields are optional;
// zero values mean "no filter on this dimension."
type EventQuery struct {
	// Time bounds. Lower bound resolution: From if set, else now()-Since,
	// else unbounded. Upper bound: To if set, else unbounded. From/To are
	// absolute and take precedence over the relative Since.
	Since time.Duration
	From  time.Time
	To    time.Time
	// Before is an exclusive upper bound (ts < Before), ANDed with To. It lets two adjacent windows split on one instant without counting an event on it twice.
	Before time.Time

	// RequestID is an exact single-value lookup (deep-link one event).
	RequestID string

	// Categorical filters — match any value in the slice (SQL IN / set
	// membership). Empty slice means no filter on that dimension.
	RelayKeyHash  []string
	PolicyID      []string
	PoolID        []string
	AccountID     []string
	LaneAccountID []string
	ViaAccountID  []string
	ProjectID     []string
	TeamID        []string
	PrincipalID   []string
	ModelID       []string
	HostID        []string
	Source        []string // "pipeline" | "proxy" | "ws" | "count" | "otlp"
	FinishReason  []string
	ErrorKind     []string
	Refusal       []string
	SessionID     []string
	ResponseID    []string

	// NotSource leaves out the events of the listed sources.
	NotSource []string

	// ParentID matches every request of the sessions whose stored parent is listed, whichever of their requests named it. An empty value matches the sessions without a parent.
	ParentID []string

	// StatusMin / StatusMax restrict by HTTP status. Zero values mean
	// unbounded on that side. StatusMin=400 picks errors only;
	// StatusMin=200, StatusMax=299 picks successes only.
	StatusMin int
	StatusMax int
	// Status matches exact HTTP status codes (IN). Empty = no filter.
	// Composes with StatusMin/Max (AND).
	Status []int

	// More categorical filters (set membership; empty = no filter).
	HostKeyID      []string
	RequestedModel []string

	// Slug filters — match the denormalized entity names (Event.Model /
	// Host / Policy / Provider / RelayKey) recorded at event time.
	Model    []string
	Host     []string
	Policy   []string
	Provider []string
	RelayKey []string

	// Tags filters on caller-supplied event tags: key → accepted values.
	// AND across keys, OR within a key's values. An event with the key
	// missing matches only an explicit "" value. Nil/empty = no filter.
	Tags map[string][]string

	// Streamed / ErrorsOnly are tri-state: nil = no filter, else match the
	// bool. ErrorsOnly true matches status>=400 OR error_kind!="" (false
	// matches the complement — "successes only").
	Streamed   *bool
	ErrorsOnly *bool

	// AttemptsMin filters by upstream try count (failover). 0 = no filter.
	AttemptsMin int

	// DurationMsMin / DurationMsMax bound total request duration (ms).
	DurationMsMin int64
	DurationMsMax int64

	// TTFTMsMin / TTFTMsMax bound upstream time-to-first-byte (ms), derived
	// from Upstream.ResponseStart (µs from start). Events with no upstream
	// timing are excluded when either bound is set.
	TTFTMsMin int64
	TTFTMsMax int64

	// Q is a free-text needle matched (case-insensitive substring) against
	// request_id, model_id, requested_model, and source.
	Q string

	// Limit caps the number of events returned. <=0 → DefaultEventLimit.
	Limit int

	// ScopeProjectID / ScopeRelayKeyHash / ScopePrincipalID narrow the
	// stream to the slice of events the caller is authorized to read.
	// Unlike every other filter they are a DISJUNCTION: an event matches
	// when its project, its bearer hash or its principal is listed. All
	// empty means no scope narrowing — a caller who may read nothing must
	// be short-circuited by the handler, never passed through as
	// "unfiltered".
	ScopeProjectID    []string
	ScopeRelayKeyHash []string
	ScopePrincipalID  []string

	// CursorTS / CursorID implement keyset pagination for Events. When
	// CursorTS is non-zero, only events strictly older than the cursor are
	// returned — i.e. (ts, request_id) < (CursorTS, CursorID) under the
	// (ts DESC, request_id DESC) ordering; with OldestFirst, only strictly
	// newer ones. Set only on the Events path; ignored by Summary /
	// TimeSeries.
	CursorTS time.Time
	CursorID string

	// OldestFirst reverses the order of Events, and with it the side of the cursor a page is read from.
	OldestFirst bool
}

// SummaryQuery is EventQuery + group dimension. The filter fields are
// embedded so reader implementations can share filter logic.
type SummaryQuery struct {
	EventQuery

	// GroupBy is the dimension to group on. Valid values:
	// "relay_key_hash", "policy_id", "pool_id", "account_id", "lane_account_id", "via_account_id", "model_id", "host_id",
	// "host_key_id", "source", "finish_reason", "error_kind", "refusal",
	// "model", "host", "policy", "provider", "project", "team",
	// "principal", "relay_key" (event-time slugs), "project_id", "team_id",
	// "principal_id", "credential_id",
	// "session_id" (one group per lane_account_id and session_id, without the events that lack either),
	// or "tags.<key>" (dynamic, groups on a caller tag's value).
	// GroupByNone → one row over the whole filtered slice, Group {}.
	// Empty → "source".
	GroupBy string

	// Distinct, when set, is a ValidDistinct dimension whose distinct non-empty values each row counts in SummaryRow.Distinct. "session_id" counts an id once per lane_account_id.
	Distinct string
}

// DefaultEventLimit caps an unbounded Events query so a misconfigured
// caller doesn't try to deserialize the whole log file at once.
const DefaultEventLimit = 100

// MaxEventLimit clamps Limit to avoid OOM on a hostile request.
const MaxEventLimit = 10_000

// SummaryRow is one grouped aggregate. The Group map carries the
// grouping dimension(s) keyed by their column name — single-key today,
// extensible to multi-key grouping later without changing the type.
type SummaryRow struct {
	Group      map[string]string `json:"group"       doc:"The group's dimension values, keyed by dimension; empty for group_by=none."`
	Requests   int64             `json:"requests"    doc:"Requests in the group."`
	ErrorCount int64             `json:"error_count" doc:"Requests with status 400 or above; equals errors_4xx + errors_5xx."`
	// ErrorCount counts status >= 400 and always equals Errors4xx + Errors5xx: every status >= 500 (600+ included) lands in Errors5xx. Throttled counts status 429 and is a subset of Errors4xx.
	Errors4xx  int64            `json:"errors_4xx"  doc:"Requests with a 4xx status."`
	Errors5xx  int64            `json:"errors_5xx"  doc:"Requests with a status of 500 or above."`
	Throttled  int64            `json:"throttled"   doc:"Requests answered 429; part of errors_4xx."`
	Tokens     map[string]int64 `json:"tokens"      doc:"Token sums by kind."`
	DurationMs DurationStats    `json:"duration_ms" doc:"Request duration statistics in milliseconds."`
	// TTFTMs aggregates upstream time-to-first-byte (ms, derived from
	// Upstream.ResponseStart) over the subset of events that carry upstream
	// timing. Nil when no event in the group has it — a pointer so "no
	// samples" is distinguishable from "all-zero latency".
	TTFTMs    *DurationStats `json:"ttft_ms,omitempty" doc:"Upstream time-to-first-byte statistics in milliseconds; absent when no request carried upstream timing."`
	FirstSeen time.Time      `json:"first_seen"        doc:"Earliest request in the group."`
	LastSeen  time.Time      `json:"last_seen"         doc:"Latest request in the group."`
	// CostNanos sums Event.CostNanos over the group's priced events
	// (nano-USD). Unpriced counts the events that carried no cost stamp —
	// reported instead of folding them into the sum as silent zeros, so a
	// cost total always says how complete it is.
	CostNanos int64 `json:"cost_nanos" doc:"Cost of the priced requests, in nano-USD."`
	Unpriced  int64 `json:"unpriced"   doc:"Requests with no cost, left out of cost_nanos."`
	// Previous is the same group over the previous window, set only by SummaryWithPrevious. Nil when the group had no traffic there; a group seen only in the previous window has no row at all.
	Previous *SummaryPrevious `json:"previous,omitempty" doc:"The same group over the previous window, with compare=previous; absent when the group had no traffic there."`

	Distinct *int64 `json:"distinct,omitempty" doc:"Number of distinct non-empty values of the distinct dimension among this row's events (keyless traffic is not a key). Present only with distinct set."`
}

// DurationStats holds latency aggregates in milliseconds.
type DurationStats struct {
	Avg int64 `json:"avg" doc:"Mean."`
	P50 int64 `json:"p50" doc:"Median."`
	P95 int64 `json:"p95" doc:"95th percentile."`
	P99 int64 `json:"p99" doc:"99th percentile."`
	Max int64 `json:"max" doc:"Maximum."`
}

// SummaryResult wraps the rows with the resolved time range so the
// caller can render "events from X to Y" without re-deriving from
// the query.
type SummaryResult struct {
	Rows []SummaryRow `json:"rows" doc:"One row per group, by request count descending."`
	// Labels maps a group value to the latest non-empty event-time slug beside it when GroupBy is an id dimension (see LabelColumn); flat because the ids are UUIDs or hashes. Nil for any other grouping.
	Labels map[string]string `json:"labels,omitempty" doc:"For an id group_by: each group value's latest slug, or its current name. Absent for other groupings."`
	From   time.Time         `json:"from"             doc:"Start of the window."`
	To     time.Time         `json:"to"               doc:"End of the window."`
	// PreviousFrom / PreviousTo bound the window rows' Previous covers: the one the caller gave, or the requested window's length ending where it starts. PreviousTo is exclusive. Zero unless SummaryWithPrevious built the result.
	PreviousFrom time.Time `json:"previous_from,omitzero" doc:"Start of the window rows' previous covers; with a comparison only."`
	PreviousTo   time.Time `json:"previous_to,omitzero"   doc:"End (exclusive) of the window rows' previous covers; with a comparison only."`
}

// TimeSeriesQuery is EventQuery + a bucket width + optional group
// dimension. Interval is required (zero is rejected by readers). GroupBy
// is optional: empty yields a single series, a valid dimension yields one
// series per distinct value.
type TimeSeriesQuery struct {
	EventQuery

	// Interval is the bucket width. Must be > 0.
	Interval time.Duration

	// GroupBy splits the result into one series per dimension value. Empty means a single series with a nil Group; GroupByNone means the same single series with Group {}. Otherwise IsValidGroupBy applies.
	GroupBy string

	// Distinct — see SummaryQuery.Distinct; counted per point in TimeSeriesPoint.Distinct.
	Distinct string
}

// TimeSeriesPoint is one time bucket's aggregates. Bucket is the bucket's
// start instant (UTC, epoch-aligned). Empty buckets are omitted — the
// frontend zero-fills gaps against the resolved From/To range.
type TimeSeriesPoint struct {
	Bucket     time.Time `json:"bucket"      doc:"Start of the bucket."`
	Requests   int64     `json:"requests"    doc:"Requests in the bucket."`
	ErrorCount int64     `json:"error_count" doc:"Requests with status 400 or above; equals errors_4xx + errors_5xx."`
	// Errors4xx / Errors5xx / Throttled — same invariant as SummaryRow: ErrorCount = Errors4xx + Errors5xx, Throttled (429) within Errors4xx.
	Errors4xx  int64            `json:"errors_4xx"  doc:"Requests with a 4xx status."`
	Errors5xx  int64            `json:"errors_5xx"  doc:"Requests with a status of 500 or above."`
	Throttled  int64            `json:"throttled"   doc:"Requests answered 429; part of errors_4xx."`
	Tokens     map[string]int64 `json:"tokens"      doc:"Token sums by kind."`
	DurationMs DurationStats    `json:"duration_ms" doc:"Request duration statistics in milliseconds."`
	// TTFTMs — see SummaryRow.TTFTMs; nil when no event in the bucket
	// carries upstream timing.
	TTFTMs *DurationStats `json:"ttft_ms,omitempty" doc:"Upstream time-to-first-byte statistics in milliseconds; absent when no request carried upstream timing."`
	// CostNanos / Unpriced — see SummaryRow.
	CostNanos int64 `json:"cost_nanos" doc:"Cost of the priced requests, in nano-USD."`
	Unpriced  int64 `json:"unpriced"   doc:"Requests with no cost, left out of cost_nanos."`

	Distinct *int64 `json:"distinct,omitempty" doc:"Number of distinct non-empty values of the distinct dimension among this bucket's events. Per-bucket values cannot be summed across buckets; use /usage/summary for a window total. Present only with distinct set."`
}

// TimeSeriesRow is one series. Group is nil for the single-series case, {} for GroupByNone, and carries the grouping dimension keyed by column name otherwise; omitzero drops only the nil case, so none still emits "group": {}.
type TimeSeriesRow struct {
	Group  map[string]string `json:"group,omitzero" doc:"The series' dimension values; absent without group_by."`
	Points []TimeSeriesPoint `json:"points"         doc:"Non-empty buckets in time order; zero-fill the gaps."`
}

// TimeSeriesResult wraps the series with the resolved interval (echoed as
// a string, e.g. "1h") and time range so the caller can zero-fill and
// label the axis without re-deriving from the query.
type TimeSeriesResult struct {
	Rows []TimeSeriesRow `json:"rows" doc:"One series per group, or a single series without group_by."`
	// Labels — see SummaryResult.Labels; the slug is the latest across the whole window, not per bucket.
	Labels   map[string]string `json:"labels,omitempty" doc:"For an id group_by: each series value's latest slug across the window."`
	Interval string            `json:"interval"         doc:"Bucket width, as requested."`
	From     time.Time         `json:"from"             doc:"Start of the window."`
	To       time.Time         `json:"to"               doc:"End of the window."`
}

// MaxBuckets caps the number of time buckets a single TimeSeries query may
// span (range / interval). Guards against a tiny interval over a huge
// range producing an unbounded result. The HTTP layer rejects with 400
// before hitting a backend.
const MaxBuckets = 5_000
