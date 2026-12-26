// Package querysql translates usage queries for the two SQL readers. The
// query determines which events are visible. The dialect determines how
// parameters are bound and how stored values represent those events.
package querysql

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wyolet/relay/pkg/usage"
)

type Dialect string

const (
	Postgres   Dialect = "postgres"
	ClickHouse Dialect = "clickhouse"
)

// Store is a dialect with the name of the table that holds the store's session entries.
type Store struct {
	Dialect
	Sessions string
}

// Events includes log-only rows, including pre-upstream rejections.
func (s Store) Events(q usage.EventQuery) (string, []any) {
	return s.where(q, "")
}

// EventOrder is the ORDER BY list of q's events.
func (Store) EventOrder(q usage.EventQuery) string {
	if q.OldestFirst {
		return "ts ASC, request_id ASC"
	}
	return "ts DESC, request_id DESC"
}

// Aggregate mirrors Event.Aggregated. A refusal filter or grouping opts
// into counting refusals, even when no provider was reached.
func (s Store) Aggregate(q usage.EventQuery, groupBy string) (string, []any) {
	return s.where(q, aggregated(q, groupBy))
}

func aggregated(q usage.EventQuery, groupBy string) string {
	if usage.CountsRefused(q, groupBy) {
		return "NOT (status = 0 AND error_kind != '' AND refusal = '')"
	}
	return "refusal = '' AND NOT (status = 0 AND error_kind != '')"
}

// SessionEvents selects the events of the sessions q finds, and counted those of them the numbers cover, as usage.Sessions picks both.
func (s Store) SessionEvents(q usage.EventQuery) (where, counted string, args []any) {
	where, args = s.where(q, inSession)
	return where, "(" + aggregated(q, "session_id") + " AND source != '" + usage.SourceCount + "')", args
}

// RunningCalls selects the events matching q that tell which calls run.
func (s Store) RunningCalls(q usage.EventQuery) (string, []any) {
	return s.where(q, "running_calls != ''")
}

type predicate struct {
	dialect Dialect
	args    []any
	clauses []string
}

func (p *predicate) bind(v any) string {
	p.args = append(p.args, v)
	if p.dialect == Postgres {
		return "$" + strconv.Itoa(len(p.args))
	}
	return "?"
}

// time binds an instant to the nanosecond. The ClickHouse driver writes a time.Time in whole seconds, so there it is bound as a number, kept within what DateTime64(9) can hold.
func (p *predicate) time(t time.Time) string {
	if p.dialect == Postgres {
		return p.bind(t)
	}
	nanos := t.UnixNano()
	switch {
	case t.Before(time.Unix(0, 0)):
		nanos = 0
	case t.After(time.Unix(0, math.MaxInt64)):
		nanos = math.MaxInt64
	}
	return "fromUnixTimestamp64Nano(toInt64(" + p.bind(nanos) + "), 'UTC')"
}

func (p *predicate) add(expr string) { p.clauses = append(p.clauses, expr) }

// Postgres accepts a single typed array. ClickHouse binds each element.
func membership[T string | int16 | uint16](p *predicate, column string, values []T) string {
	if p.dialect == Postgres {
		return column + " = ANY(" + p.bind(values) + ")"
	}
	for _, v := range values {
		p.args = append(p.args, v)
	}
	return column + " IN (" + strings.Repeat("?,", len(values)-1) + "?)"
}

func (p *predicate) in(column string, values []string) {
	if len(values) > 0 {
		p.add(membership(p, column, values))
	}
}

// Access through any one of these grants is sufficient. All other
// filters narrow the union, including a caller-specified project filter.
func (p *predicate) scope(q *usage.EventQuery) {
	var grants []string
	grant := func(column string, values []string) {
		if len(values) > 0 {
			grants = append(grants, membership(p, column, values))
		}
	}
	grant("project_id", q.ScopeProjectID)
	grant("relay_key_hash", q.ScopeRelayKeyHash)
	grant("principal_id", q.ScopePrincipalID)
	if len(grants) > 0 {
		p.add("(" + strings.Join(grants, " OR ") + ")")
	}
}

// childrenOf matches the events of the sessions whose stored parent is one of parents. The collation and the last condition are those of the Postgres index on a session's events, which could not serve the lookup otherwise.
func (p *predicate) childrenOf(sessions string, parents []string) {
	if len(parents) == 0 {
		return
	}
	if p.dialect == Postgres {
		p.add(`(lane_account_id, session_id) IN (SELECT lane_account_id COLLATE "default", session_id COLLATE "default" FROM ` + sessions +
			" WHERE " + membership(p, "parent_id", parents) + ") AND session_id <> ''")
		return
	}
	p.add("(lane_account_id, session_id) IN (SELECT lane_account_id, session_id FROM " + sessions +
		" GROUP BY lane_account_id, session_id HAVING " + membership(p, "max(parent_id).3", parents) + ")")
}

func (p *predicate) smallInt(n int) string {
	if p.dialect == Postgres {
		return p.bind(int16(n))
	}
	return p.bind(uint16(n))
}

func statuses[T int16 | uint16](p *predicate, values []int) string {
	codes := make([]T, len(values))
	for i, n := range values {
		codes[i] = T(n)
	}
	return membership(p, "status", codes)
}

func (s Store) where(q usage.EventQuery, aggregate string) (string, []any) {
	d := s.Dialect
	p := predicate{dialect: d}
	if !q.From.IsZero() {
		p.add("ts >= " + p.time(q.From))
	} else if q.Since > 0 {
		if d == Postgres {
			p.add("ts >= now() - (" + p.bind(q.Since.Seconds()) + " * interval '1 second')")
		} else {
			p.add(fmt.Sprintf("ts >= now() - INTERVAL %d SECOND", int64(q.Since.Seconds())))
		}
	}
	if !q.To.IsZero() {
		p.add("ts <= " + p.time(q.To))
	}
	if !q.Before.IsZero() {
		p.add("ts < " + p.time(q.Before))
	}
	if !q.CursorTS.IsZero() {
		side := "<"
		if q.OldestFirst {
			side = ">"
		}
		p.add("(ts, request_id) " + side + " (" + p.time(q.CursorTS) + ", " + p.bind(q.CursorID) + ")")
	}
	if q.RequestID != "" {
		p.add("request_id = " + p.bind(q.RequestID))
	}
	p.scope(&q)
	p.in("relay_key_hash", q.RelayKeyHash)
	p.in("policy_id", q.PolicyID)
	p.in("pool_id", q.PoolID)
	p.in("account_id", q.AccountID)
	p.in("lane_account_id", q.LaneAccountID)
	p.in("via_account_id", q.ViaAccountID)
	p.in("project_id", q.ProjectID)
	p.in("team_id", q.TeamID)
	p.in("principal_id", q.PrincipalID)
	p.in("model_id", q.ModelID)
	p.in("host_id", q.HostID)
	p.in("source", q.Source)
	if len(q.NotSource) > 0 {
		p.add("NOT (" + membership(&p, "source", q.NotSource) + ")")
	}
	p.in("finish_reason", q.FinishReason)
	p.in("error_kind", q.ErrorKind)
	p.in("refusal", q.Refusal)
	p.in("session_id", q.SessionID)
	p.in("response_id", q.ResponseID)
	p.childrenOf(s.Sessions, q.ParentID)
	if q.StatusMin > 0 {
		p.add("status >= " + p.smallInt(q.StatusMin))
	}
	if q.StatusMax > 0 {
		p.add("status <= " + p.smallInt(q.StatusMax))
	}
	if len(q.Status) > 0 {
		if d == Postgres {
			p.add(statuses[int16](&p, q.Status))
		} else {
			p.add(statuses[uint16](&p, q.Status))
		}
	}
	p.in("host_key_id", q.HostKeyID)
	p.in("requested_model", q.RequestedModel)
	p.in("model", q.Model)
	p.in("host", q.Host)
	p.in("policy", q.Policy)
	p.in("provider", q.Provider)
	p.in("relay_key", q.RelayKey)
	for _, key := range slices.Sorted(maps.Keys(q.Tags)) {
		vals := q.Tags[key]
		if len(vals) == 0 {
			continue
		}
		if d == Postgres {
			p.in("COALESCE(tags->>"+p.bind(key)+", '')", vals)
		} else {
			p.in("tags["+p.bind(key)+"]", vals)
		}
	}
	if q.Streamed != nil {
		var v any = *q.Streamed
		if d == ClickHouse {
			v = uint8(0)
			if *q.Streamed {
				v = uint8(1)
			}
		}
		p.add("streamed = " + p.bind(v))
	}
	if q.ErrorsOnly != nil {
		if *q.ErrorsOnly {
			p.add("(status >= 400 OR error_kind != '')")
		} else {
			p.add("(status < 400 AND error_kind = '')")
		}
	}
	if q.AttemptsMin > 0 {
		p.add("attempts >= " + p.smallInt(q.AttemptsMin))
	}
	if q.DurationMsMin > 0 {
		p.add("duration_ms >= " + p.bind(q.DurationMsMin))
	}
	if q.DurationMsMax > 0 {
		p.add("duration_ms <= " + p.bind(q.DurationMsMax))
	}
	if q.TTFTMsMin > 0 || q.TTFTMsMax > 0 {
		expr := "(upstream_response_start / 1000)"
		if d == Postgres {
			p.add("upstream_response_start IS NOT NULL")
		} else {
			p.add("upstream_response_start >= 0")
			expr = "intDiv(upstream_response_start, 1000)"
		}
		if q.TTFTMsMin > 0 {
			p.add(expr + " >= " + p.bind(q.TTFTMsMin))
		}
		if q.TTFTMsMax > 0 {
			p.add(expr + " <= " + p.bind(q.TTFTMsMax))
		}
	}
	if q.Q != "" {
		needle := "%" + q.Q + "%"
		first := p.bind(needle)
		if d == ClickHouse {
			p.args = append(p.args, needle, needle, needle)
		}
		p.add(fmt.Sprintf("(request_id ILIKE %[1]s OR model_id ILIKE %[1]s OR requested_model ILIKE %[1]s OR source ILIKE %[1]s)", first))
	}
	if aggregate != "" {
		p.add(aggregate)
	}
	if len(p.clauses) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(p.clauses, " AND "), p.args
}
