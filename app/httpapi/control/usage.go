// Usage read-side endpoints: surface the JSONL stream the post-flight
// observer writes via filtered + aggregated queries. Backed by a
// usagelog.Reader, so the store can swap (file today, ClickHouse later)
// without touching this layer.
//
//	GET /usage/events    raw events, newest first, filterable
//	GET /usage/summary   per-group aggregates over the filtered set

package control

import (
	"context"
	"encoding/base64"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/actor"
	"github.com/wyolet/relay/app/authz"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/meta"
)

// --- read scoping ---
//
// A caller reads the whole stream only when a binding at the global scope
// grants usage/logs read. Otherwise the stream narrows to what is
// attributable to them: events in a project they may see, events of a
// service account owned by a team they may see or by themselves, plus
// events they are the principal of. These are a disjunction, carried on the query as
// ScopeProjectID / ScopePrincipalID.

// readScope is the slice of the usage/log stream a caller may read.
// unrestricted is the whole stream; otherwise an event qualifies when its
// project or its principal is listed. Both lists empty means "no events at
// all", never "everything".
type readScope struct {
	unrestricted bool
	projectIDs   []string
	principalIDs []string
	keyHashes    []string
}

// allows reports whether one already-fetched event is inside the scope.
func (s readScope) allows(ev usagelog.Event) bool {
	return s.unrestricted ||
		slices.Contains(s.projectIDs, ev.ProjectID) ||
		slices.Contains(s.principalIDs, ev.PrincipalID) ||
		slices.Contains(s.keyHashes, ev.RelayKeyHash)
}

// scopeOf resolves the caller's read scope for kind ("usage" or "logs"). It
// is the authorization for these endpoints: an empty scope reads nothing.
func scopeOf(ctx context.Context, authzr authz.Authorizer, cat *appcatalog.Catalog, kind string) (readScope, error) {
	// A nil owner resolves to the global scope, so this passes only for a
	// binding that reaches every row — which is exactly "unrestricted".
	if authzr.Authorize(ctx, kind+".read", authz.Resource{Kind: kind}) == nil {
		return readScope{unrestricted: true}, nil
	}
	s, ok := authzr.(authz.Scoper)
	if !ok {
		return readScope{}, nil // cannot resolve scope → scope to nothing
	}
	var sc readScope
	if cat != nil {
		snap := cat.Current()
		for _, p := range snap.AllProjects() {
			if s.Visible(ctx, kind, "", meta.Owner{Kind: meta.OwnerProject, ID: p.Meta.ID}) {
				sc.projectIDs = append(sc.projectIDs, p.Meta.ID)
			}
		}
		// A service account a team owns itself sits in no project, so its traffic carries none: it reads by principal, to whoever reads the team's, disabled ones included.
		for _, t := range snap.AllTeams() {
			if team := (meta.Owner{Kind: meta.OwnerTeam, ID: t.Meta.ID}); s.Visible(ctx, kind, "", team) {
				sc.principalIDs = append(sc.principalIDs, snap.ServiceAccountIDsOwnedBy(team)...)
			}
		}
	}
	// Scope by principal rather than key hashes: the hash list grows with the
	// deployment, and a rotated key's old hash drops out once grace ends.
	if a := actor.From(ctx); a != nil && a.UserID != "" {
		sc.principalIDs = append(sc.principalIDs, a.UserID)
		// Events without a principal name only the key hash; the caller's
		// own key hashes (snapshot principal index, no Postgres) keep that
		// history readable to them.
		if cat != nil {
			snap := cat.Current()
			sc.keyHashes = snap.KeyHashesForUser(a.UserID)
			sc.principalIDs = append(sc.principalIDs, snap.ServiceAccountIDsOwnedBy(meta.Owner{Kind: meta.OwnerUser, ID: a.UserID})...)
		}
	}
	return sc, nil
}

// scopeEventQuery narrows q to sc. Returns false when the caller can match no
// events — the handler must short-circuit to an empty result, because an
// empty scope downstream means "unfiltered".
func scopeEventQuery(q *usagelog.EventQuery, sc readScope) bool {
	if sc.unrestricted {
		return true
	}
	if len(sc.projectIDs) == 0 && len(sc.principalIDs) == 0 && len(sc.keyHashes) == 0 {
		return false
	}
	q.ScopeProjectID, q.ScopePrincipalID = sc.projectIDs, sc.principalIDs
	q.ScopeRelayKeyHash = sc.keyHashes
	return true
}

// --- shared input filters ---

type UsageFilterInput struct {
	Since         string   `query:"since" doc:"Relative window (e.g. \"1h\", \"24h\", \"7d\"). Default \"1h\". Ignored when from is set."`
	From          string   `query:"from" doc:"Absolute lower bound (RFC3339). Overrides since."`
	To            string   `query:"to" doc:"Absolute upper bound (RFC3339)."`
	RequestID     string   `query:"request_id" doc:"Exact match on a single request id (deep-link one event)."`
	RelayKeyHash  []string `query:"relay_key_hash,explode" doc:"Match any of the given sha256 hashes of the inbound bearer."`
	PolicyID      []string `query:"policy_id,explode" doc:"Match any of the given Policy.metadata.id values."`
	PoolID        []string `query:"pool_id,explode" doc:"Match any of the given ids of the pool the serving credential was drawn from."`
	AccountID     []string `query:"account_id,explode" doc:"Match any of the given ids of the provider account the serving credential belongs to."`
	LaneAccountID []string `query:"lane_account_id,explode" doc:"Match any of the given ids of the account the request ran in and was charged to (its lane), not the serving credential's provider account."`
	ViaAccountID  []string `query:"via_account_id,explode" doc:"Match any of the given ids of the shared account the serving credential was reached through; account_id stays the real provider account."`
	ProjectID     []string `query:"project_id,explode" doc:"Match any of the given Project.metadata.id values."`
	TeamID        []string `query:"team_id,explode" doc:"Match any of the given Team.metadata.id values."`
	PrincipalID   []string `query:"principal_id,explode" doc:"Match any of the given principal ids (ServiceAccount.metadata.id or user id)."`
	ModelID       []string `query:"model_id,explode" doc:"Match any of the given Model.metadata.id values."`
	HostID        []string `query:"host_id,explode" doc:"Match any of the given Host.metadata.id values."`
	Source        []string `query:"source,explode" doc:"Match any of \"pipeline\" | \"proxy\" | \"ws\"."`
	FinishReason  []string `query:"finish_reason,explode" doc:"Match any of \"stop\" | \"length\" | \"tool_calls\" | \"content_filter\" | \"refusal\" | \"other\"."`
	ErrorKind     []string `query:"error_kind,explode" doc:"Match any of the given error_kind values."`
	Refusal       []string `query:"refusal,explode" enum:"model_not_allowed,host_not_reachable,no_capacity" doc:"Match requests relay refused itself, by any of the given classes: model_not_allowed, host_not_reachable, no_capacity."`
	SessionID     []string `query:"session_id,explode" doc:"Match any of the given session ids, in every account and on records without one; add lane_account_id for the session of one account."`
	ParentID      []string `query:"parent_id,explode" doc:"Match every request of the sessions started from any of the given session ids, also the requests that did not repeat the parent. An empty value matches the sessions without a parent."`
	StatusMin     int      `query:"status_min" doc:"Minimum HTTP status to include."`
	StatusMax     int      `query:"status_max" doc:"Maximum HTTP status to include."`

	HostKeyID      []string `query:"host_key_id,explode" doc:"Match any of the given host_key_id values: hashes of the upstream credential's value, not HostKey.metadata.id."`
	RequestedModel []string `query:"requested_model,explode" doc:"Match any of the model strings as the caller sent them."`
	Model          []string `query:"model,explode" doc:"Match any of the given model slugs (event-time metadata.name, denormalized)."`
	Host           []string `query:"host,explode" doc:"Match any of the given host slugs (event-time metadata.name, denormalized)."`
	Policy         []string `query:"policy,explode" doc:"Match any of the given policy slugs (event-time metadata.name, denormalized)."`
	Provider       []string `query:"provider,explode" doc:"Match any of the given provider slugs (event-time, denormalized)."`
	RelayKey       []string `query:"relay_key,explode" doc:"Match any of the given relay key slugs (event-time metadata.name, denormalized)."`
	Status         []int    `query:"status,explode" doc:"Match any of these exact HTTP status codes."`
	StatusClass    string   `query:"status_class" doc:"Convenience status band: \"2xx\" | \"4xx\" | \"5xx\". Sets status_min/max."`
	Streamed       string   `query:"streamed" enum:"true,false" doc:"true = only streamed responses, false = only non-streamed."`
	Error          string   `query:"error" enum:"true,false" doc:"true = only errors (status>=400 or error_kind set), false = only successes."`
	AttemptsMin    int      `query:"attempts_min" doc:"Minimum upstream try count (failover) — finds retried requests."`
	DurationMsMin  int64    `query:"duration_ms_min" doc:"Minimum total duration in ms (slow-request filter)."`
	DurationMsMax  int64    `query:"duration_ms_max" doc:"Maximum total duration in ms."`
	TTFTMsMin      int64    `query:"ttft_ms_min" doc:"Minimum upstream time-to-first-byte (ms); excludes requests with no upstream timing."`
	TTFTMsMax      int64    `query:"ttft_ms_max" doc:"Maximum upstream time-to-first-byte (ms)."`
	Q              string   `query:"q" doc:"Free-text substring across request_id, model_id, requested_model, source."`
	Tag            []string `query:"tag,explode" doc:"Caller-tag filter as \"key:value\" (repeatable). Same key repeated matches any of its values; different keys must all match."`
}

func (f UsageFilterInput) toEventQuery() (usagelog.EventQuery, error) {
	since, err := parseSince(f.Since)
	if err != nil {
		return usagelog.EventQuery{}, err
	}
	from, err := parseTime("from", f.From)
	if err != nil {
		return usagelog.EventQuery{}, err
	}
	to, err := parseTime("to", f.To)
	if err != nil {
		return usagelog.EventQuery{}, err
	}
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		return usagelog.EventQuery{}, huma.Error400BadRequest("`to` must not be before `from`")
	}

	statusMin, statusMax := f.StatusMin, f.StatusMax
	switch f.StatusClass {
	case "":
		// no band
	case "2xx":
		statusMin, statusMax = 200, 299
	case "4xx":
		statusMin, statusMax = 400, 499
	case "5xx":
		statusMin, statusMax = 500, 599
	default:
		return usagelog.EventQuery{}, huma.Error400BadRequest("`status_class` must be 2xx, 4xx, or 5xx")
	}

	streamed, err := parseTriBool("streamed", f.Streamed)
	if err != nil {
		return usagelog.EventQuery{}, err
	}
	errorsOnly, err := parseTriBool("error", f.Error)
	if err != nil {
		return usagelog.EventQuery{}, err
	}

	tags, err := parseTagFilters(f.Tag)
	if err != nil {
		return usagelog.EventQuery{}, err
	}

	return usagelog.EventQuery{
		Since:          since,
		From:           from,
		To:             to,
		RequestID:      f.RequestID,
		RelayKeyHash:   f.RelayKeyHash,
		PolicyID:       f.PolicyID,
		PoolID:         f.PoolID,
		AccountID:      f.AccountID,
		LaneAccountID:  f.LaneAccountID,
		ViaAccountID:   f.ViaAccountID,
		ProjectID:      f.ProjectID,
		TeamID:         f.TeamID,
		PrincipalID:    f.PrincipalID,
		ModelID:        f.ModelID,
		HostID:         f.HostID,
		Source:         f.Source,
		FinishReason:   f.FinishReason,
		ErrorKind:      f.ErrorKind,
		Refusal:        f.Refusal,
		SessionID:      f.SessionID,
		ParentID:       f.ParentID,
		StatusMin:      statusMin,
		StatusMax:      statusMax,
		Status:         f.Status,
		HostKeyID:      f.HostKeyID,
		RequestedModel: f.RequestedModel,
		Model:          f.Model,
		Host:           f.Host,
		Policy:         f.Policy,
		Provider:       f.Provider,
		RelayKey:       f.RelayKey,
		Streamed:       streamed,
		ErrorsOnly:     errorsOnly,
		AttemptsMin:    f.AttemptsMin,
		DurationMsMin:  f.DurationMsMin,
		DurationMsMax:  f.DurationMsMax,
		TTFTMsMin:      f.TTFTMsMin,
		TTFTMsMax:      f.TTFTMsMax,
		Q:              f.Q,
		Tags:           tags,
	}, nil
}

// parseTagFilters maps repeated "key:value" tag params to the EventQuery
// Tags filter (key → accepted values). A param without a ':' is a 400.
func parseTagFilters(raw []string) (map[string][]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	tags := make(map[string][]string, len(raw))
	for _, t := range raw {
		k, v, ok := strings.Cut(t, ":")
		if !ok || k == "" {
			return nil, huma.Error400BadRequest("invalid `tag` value (want key:value): " + t)
		}
		tags[k] = append(tags[k], v)
	}
	return tags, nil
}

// parseTriBool maps an optional "true"/"false" query value to a *bool:
// empty → nil (no filter). huma rejects pointer query params, so tri-state
// bools cross the wire as a string and resolve here.
func parseTriBool(name, v string) (*bool, error) {
	switch v {
	case "":
		return nil, nil
	case "true":
		b := true
		return &b, nil
	case "false":
		b := false
		return &b, nil
	default:
		return nil, huma.Error400BadRequest("`" + name + "` must be true or false")
	}
}

// effectiveWindow returns the wall-clock span the query covers, used to
// guard the time-series bucket count. From/To take precedence over Since.
func effectiveWindow(q usagelog.EventQuery) time.Duration {
	if !q.From.IsZero() {
		end := q.To
		if end.IsZero() {
			end = time.Now()
		}
		return end.Sub(q.From)
	}
	return q.Since
}

// requestedWindow is the span the query asked for, used when the result
// carries none of its own: readers derive from/to from the events they
// saw, so an empty result would otherwise report a zero window.
func requestedWindow(q usagelog.EventQuery) (time.Time, time.Time) {
	to := q.To
	if to.IsZero() {
		to = time.Now()
	}
	from := q.From
	if from.IsZero() {
		from = to.Add(-q.Since)
	}
	return from, to
}

// --- /usage/events ---

type usageEventsInput struct {
	UsageFilterInput
	Limit  int    `query:"limit" doc:"Cap on returned events (page size). Default 100, max 10000."`
	Cursor string `query:"cursor" doc:"Opaque pagination cursor from a previous response's next_cursor. Returns the next (older) page."`
}

type usageEventsOutput struct {
	Body struct {
		Events []usagelog.Event `json:"events" doc:"Matching events, newest first."`
		// NextCursor is set when a full page was returned (more may exist);
		// pass it back as ?cursor= to fetch the next page. Empty on the
		// last page.
		NextCursor string `json:"next_cursor,omitempty" doc:"Pass back as ?cursor= for the next page; absent on the last page."`
	}
}

// --- /usage/summary ---

type usageSummaryInput struct {
	UsageFilterInput
	GroupBy     string `query:"group_by" doc:"\"source\" (default) | \"none\" (one row over the whole filtered set, group {}) | \"model\" | \"host\" | \"policy\" | \"provider\" | \"project\" | \"team\" | \"principal\" | \"relay_key\" (event-time slugs) | \"model_id\" | \"host_id\" | \"policy_id\" | \"pool_id\" | \"account_id\" | \"lane_account_id\" | \"via_account_id\" | \"project_id\" | \"team_id\" | \"principal_id\" | \"credential_id\" | \"relay_key_hash\" | \"host_key_id\" | \"finish_reason\" | \"error_kind\" | \"refusal\" | \"session_id\" (a group per account and session, named by lane_account_id and session_id; requests without either are in none) | \"tags.<key>\" (group by a caller tag's value)."`
	Compare     string `query:"compare" doc:"\"previous\" (the only accepted value) adds each row's numbers over the window of equal length just before this one as previous, and that window's bounds as previous_from/previous_to (previous_to exclusive). Rows stay those of the requested window: a group without traffic in the previous window has no previous, and a group seen only there has no row. The window is resolved once (since counts back from the request time, an open to becomes that time); one with no start or a start after its end is a 400. Not combinable with compare_from/compare_to."`
	CompareFrom string `query:"compare_from" doc:"Start (RFC3339, inclusive) of an explicit window to compare rows with, instead of compare=previous; needs compare_to. Rows gain previous exactly as with compare=previous, and previous_from/previous_to echo this window. Its length may differ from the requested window's and it may overlap it: the caller picks it."`
	CompareTo   string `query:"compare_to" doc:"End (RFC3339, exclusive) of the explicit compare window; needs compare_from and must be after it."`

	Distinct string `query:"distinct" doc:"Adds distinct to each row: the number of distinct non-empty values of this dimension among the row's events. One of \"relay_key_hash\" | \"relay_key\" | \"principal_id\" | \"credential_id\" | \"pool_id\" | \"account_id\" | \"lane_account_id\" | \"via_account_id\" | \"project_id\" | \"team_id\" | \"model_id\" | \"host_id\" | \"session_id\" (an id counts once per account it is used in). Omitted means no distinct count."`
}

type usageSummaryOutput struct {
	Body usagelog.SummaryResult
}

// --- /usage/timeseries ---

type usageTimeSeriesInput struct {
	UsageFilterInput
	Interval string `query:"interval" doc:"Bucket width (e.g. \"5m\", \"1h\", \"1d\"). Required."`
	GroupBy  string `query:"group_by" doc:"Optional dimension to split series by: \"source\" | \"model\" | \"host\" | \"policy\" | \"provider\" | \"project\" | \"team\" | \"principal\" | \"relay_key\" (event-time slugs) | \"model_id\" | \"host_id\" | \"policy_id\" | \"pool_id\" | \"account_id\" | \"lane_account_id\" | \"via_account_id\" | \"project_id\" | \"team_id\" | \"principal_id\" | \"credential_id\" | \"relay_key_hash\" | \"host_key_id\" | \"finish_reason\" | \"error_kind\" | \"refusal\" | \"session_id\" (a group per account and session, named by lane_account_id and session_id; requests without either are in none) | \"tags.<key>\". Empty returns a single series; \"none\" returns that series with group {}."`
	Distinct string `query:"distinct" doc:"Adds distinct to each point: the number of distinct non-empty values of this dimension among the bucket's events. Per-bucket values cannot be summed across buckets (a value seen in two buckets counts in each); use /usage/summary for a window total. One of \"relay_key_hash\" | \"relay_key\" | \"principal_id\" | \"credential_id\" | \"pool_id\" | \"account_id\" | \"lane_account_id\" | \"via_account_id\" | \"project_id\" | \"team_id\" | \"model_id\" | \"host_id\" | \"session_id\" (an id counts once per account it is used in). Omitted means no distinct count."`
}

type usageTimeSeriesOutput struct {
	Body usagelog.TimeSeriesResult
}

// --- registration ---

func registerUsage(api huma.API, d Deps, protect huma.Middlewares) {
	if d.UsageReader == nil {
		return
	}

	huma.Register(api, huma.Operation{
		OperationID: "usage_events",
		Method:      http.MethodGet,
		Path:        "/usage/events",
		Summary:     "List recent usage events (newest first), filterable",
		Description: "Streams the post-flight usage JSONL store with " +
			"optional dimension filters. Returns raw events for inspection " +
			"and ad-hoc analysis; for aggregated views use /usage/summary.",
		Tags:        []string{"usage"},
		Middlewares: protect,
		Errors:      []int{400, 401, 500},
	}, func(ctx context.Context, in *usageEventsInput) (*usageEventsOutput, error) {
		q, err := in.toEventQuery()
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		q.Limit = in.Limit
		if in.Cursor != "" {
			ts, id, err := decodeCursor(in.Cursor)
			if err != nil {
				return nil, err
			}
			q.CursorTS, q.CursorID = ts, id
		}
		sc, err := scopeOf(ctx, d.Authz, d.Catalog, "usage")
		if err != nil {
			return nil, err
		}
		if !scopeEventQuery(&q, sc) {
			out := &usageEventsOutput{}
			out.Body.Events = []usagelog.Event{}
			return out, nil
		}
		events, err := d.UsageReader.Events(ctx, q)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		if events == nil {
			events = []usagelog.Event{}
		}
		out := &usageEventsOutput{}
		out.Body.Events = events
		// A full page implies more rows may exist — hand back a cursor
		// anchored at the oldest (last) returned event.
		if n := len(events); n > 0 && n == effectiveLimit(in.Limit) {
			last := events[n-1]
			out.Body.NextCursor = encodeCursor(last.Timestamp, last.RequestID)
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "usage_summary",
		Method:      http.MethodGet,
		Path:        "/usage/summary",
		Summary:     "Aggregated usage rows grouped by a chosen dimension",
		Description: "Filters the post-flight stream, groups by group_by, " +
			"and returns per-group totals (requests, tokens, latency " +
			"percentiles, TTFT percentiles when available, error count " +
			"with 4xx/5xx and throttled (429) counts). " +
			"Rows sorted by request count " +
			"descending. With an id group_by, `labels` maps each group " +
			"value to its latest slug in the window, else its current " +
			"catalog name, else (user principals) the username. " +
			"Requests rejected before reaching an upstream " +
			"(status 0 with an error kind) are excluded — see " +
			"/usage/events or /logs for those.",
		Tags:        []string{"usage"},
		Middlewares: protect,
		Errors:      []int{400, 401, 500},
	}, func(ctx context.Context, in *usageSummaryInput) (*usageSummaryOutput, error) {
		base, err := in.toEventQuery()
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		if in.GroupBy != "" && !usagelog.IsValidGroupBy(in.GroupBy) {
			return nil, huma.Error400BadRequest("invalid group_by: " + in.GroupBy)
		}
		if err := checkDistinct(in.Distinct); err != nil {
			return nil, err
		}
		compare, err := parseCompare(in.Compare, in.CompareFrom, in.CompareTo)
		if err != nil {
			return nil, err
		}
		sc, err := scopeOf(ctx, d.Authz, d.Catalog, "usage")
		if err != nil {
			return nil, err
		}
		from, to := requestedWindow(base)
		if !scopeEventQuery(&base, sc) {
			empty, err := emptySummary(base, compare)
			if err != nil {
				return nil, err
			}
			return &usageSummaryOutput{Body: empty}, nil
		}
		q := usagelog.SummaryQuery{EventQuery: base, GroupBy: in.GroupBy, Distinct: in.Distinct}
		res, err := readSummary(ctx, d.UsageReader, q, compare)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		if res.Rows == nil {
			res.Rows = []usagelog.SummaryRow{}
		}
		labelSummary(ctx, d.Catalog, userNames(d), in.GroupBy, &res)
		if res.From.IsZero() {
			res.From = from
		}
		if res.To.IsZero() {
			res.To = to
		}
		return &usageSummaryOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "usage_timeseries",
		Method:      http.MethodGet,
		Path:        "/usage/timeseries",
		Summary:     "Time-bucketed usage aggregates for charting",
		Description: "Buckets the filtered stream by `interval` (epoch-aligned) " +
			"and returns per-bucket requests, error_count (with 4xx/5xx " +
			"and throttled counts), token sums, duration_ms percentiles, and ttft_ms " +
			"percentiles (omitted when no event in the bucket has upstream " +
			"timing). " +
			"With `group_by` set, returns one series per dimension value for " +
			"stacked charts; empty returns a single series. With an id " +
			"group_by, `labels` names each series as /usage/summary does. Empty buckets are " +
			"omitted — zero-fill against the returned from/to range.",
		Tags:        []string{"usage"},
		Middlewares: protect,
		Errors:      []int{400, 401, 500},
	}, func(ctx context.Context, in *usageTimeSeriesInput) (*usageTimeSeriesOutput, error) {
		base, err := in.toEventQuery()
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		sc, err := scopeOf(ctx, d.Authz, d.Catalog, "usage")
		if err != nil {
			return nil, err
		}
		scopedOut := !scopeEventQuery(&base, sc)
		interval, err := parseInterval(in.Interval)
		if err != nil {
			return nil, err
		}
		if in.GroupBy != "" && !usagelog.IsValidGroupBy(in.GroupBy) {
			return nil, huma.Error400BadRequest("invalid group_by: " + in.GroupBy)
		}
		if err := checkDistinct(in.Distinct); err != nil {
			return nil, err
		}
		// Guard against a tiny interval over a large window producing an
		// unbounded number of buckets. The window is From..To when set,
		// else the relative Since (defaults to 1h).
		if int64(effectiveWindow(base)/interval) > usagelog.MaxBuckets {
			return nil, huma.Error400BadRequest(
				"interval too small for the requested window: would exceed the bucket cap — widen interval or shorten since")
		}
		if scopedOut {
			return &usageTimeSeriesOutput{Body: usagelog.TimeSeriesResult{Rows: []usagelog.TimeSeriesRow{}}}, nil
		}
		q := usagelog.TimeSeriesQuery{EventQuery: base, Interval: interval, GroupBy: in.GroupBy, Distinct: in.Distinct}
		res, err := d.UsageReader.TimeSeries(ctx, q)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		if res.Rows == nil {
			res.Rows = []usagelog.TimeSeriesRow{}
		}
		labelTimeSeries(ctx, d.Catalog, userNames(d), in.GroupBy, &res)
		return &usageTimeSeriesOutput{Body: res}, nil
	})
}

// effectiveLimit mirrors the reader-side clamp so the handler knows the
// page size actually applied — needed to decide whether a full page (and
// thus a next_cursor) was returned.
func effectiveLimit(limit int) int {
	if limit <= 0 {
		return usagelog.DefaultEventLimit
	}
	if limit > usagelog.MaxEventLimit {
		return usagelog.MaxEventLimit
	}
	return limit
}

// encodeCursor packs (ts, request_id) into an opaque base64url token.
// Nanosecond precision preserves the exact value the store returned, so
// the keyset comparison round-trips exactly.
func encodeCursor(ts time.Time, id string) string {
	raw := strconv.FormatInt(ts.UnixNano(), 10) + ":" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeCursor reverses encodeCursor. A malformed cursor is a 400.
func decodeCursor(s string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, "", huma.Error400BadRequest("invalid cursor")
	}
	ns, id, ok := strings.Cut(string(b), ":")
	if !ok {
		return time.Time{}, "", huma.Error400BadRequest("invalid cursor")
	}
	nanos, err := strconv.ParseInt(ns, 10, 64)
	if err != nil {
		return time.Time{}, "", huma.Error400BadRequest("invalid cursor")
	}
	return time.Unix(0, nanos).UTC(), id, nil
}

// parseTime parses an optional RFC3339 timestamp. Empty yields the zero
// time (no bound). field names the param for the error message.
func parseTime(field, raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, huma.Error400BadRequest("invalid `" + field + "` (want RFC3339): " + raw)
	}
	return t, nil
}

// parseInterval parses a required bucket width ("5m", "1h", "1d"). Unlike
// parseSince it has no default — empty or non-positive is a 400.
func parseInterval(raw string) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, huma.Error400BadRequest("`interval` is required (e.g. \"1h\", \"1d\")")
	}
	d, err := parseSpan(raw)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, huma.Error400BadRequest("`interval` must be positive")
	}
	return d, nil
}

// parseSince accepts "1h", "24h", "7d", or empty (defaults to 1h). A
// negative window is a 400.
func parseSince(raw string) (time.Duration, error) {
	d, err := parseSpan(raw)
	if err == nil && d < 0 {
		return 0, huma.Error400BadRequest("invalid `since` value: " + strings.TrimSpace(raw)).(error)
	}
	return d, err
}

// parseSpan parses a Go duration, or a plain day count with a d suffix
// ("7d", "1.5d"). Empty input returns 1h.
func parseSpan(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Hour, nil
	}
	invalid := huma.Error400BadRequest("invalid `since` value: " + raw).(error)
	// Go's time.ParseDuration doesn't accept day units.
	if n, ok := strings.CutSuffix(raw, "d"); ok {
		if n == "" || strings.Trim(n, "0123456789.") != "" {
			return 0, invalid
		}
		hours, err := time.ParseDuration(n + "h")
		if err != nil || hours > math.MaxInt64/24 {
			return 0, invalid
		}
		return hours * 24, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, invalid
	}
	return d, nil
}
