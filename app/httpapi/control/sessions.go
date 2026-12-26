// Sessions read-side endpoints: the usage records that share an account and a session id, with the title, metadata and parent their requests sent. A caller reads the sessions of the records /usage/events shows them.
//
//	GET /sessions                             sessions with a matching request, newest activity first
//	GET /sessions/stats                       figures across those with a counted request
//	GET /sessions/{account_id}/{session_id}   one session and a page of its turns, oldest first

package control

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"golang.org/x/sync/errgroup"

	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/usage"
)

type sessionListInput struct {
	UsageFilterInput
	Limit  int    `query:"limit" doc:"Cap on returned sessions (page size). Default 100, max 1000."`
	Cursor string `query:"cursor" doc:"Opaque pagination cursor from a previous response's next_cursor. Returns the next page; repeat the filters with it."`
}

type sessionListOutput struct {
	Body struct {
		Sessions   []usagelog.Session `json:"sessions" doc:"Matching sessions, the one with the newest matching request first."`
		NextCursor string             `json:"next_cursor,omitempty" doc:"Pass back as ?cursor= for the next page; absent on the last page."`
	}
}

// sessionCursor is a usagelog.SessionCursor as the opaque token spells it.
type sessionCursor struct {
	At        int64  `json:"at"`
	AccountID string `json:"account_id"`
	ID        string `json:"id"`
}

func encodeSessionCursor(c usagelog.SessionCursor) string {
	raw, _ := json.Marshal(sessionCursor{At: c.LastSeen.UnixNano(), AccountID: c.AccountID, ID: c.ID}) // strings and a number always encode
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodeSessionCursor reverses encodeSessionCursor: nil for no cursor, a 400 for a malformed one.
func decodeSessionCursor(s string) (*usagelog.SessionCursor, error) {
	if s == "" {
		return nil, nil
	}
	var c sessionCursor
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.AccountID == "" || c.ID == "" {
		return nil, huma.Error400BadRequest("invalid cursor")
	}
	return &usagelog.SessionCursor{LastSeen: time.Unix(0, c.At).UTC(), AccountID: c.AccountID, ID: c.ID}, nil
}

type sessionStatsInput struct {
	UsageFilterInput
}

type sessionStatsOutput struct {
	Body usagelog.SessionStats
}

type sessionGetInput struct {
	AccountID string `path:"account_id" doc:"Id of the account the session's requests ran in, percent-encoded."`
	SessionID string `path:"session_id" doc:"The session's id as the caller sent it, percent-encoded."`
	Limit     int    `query:"limit" doc:"Cap on returned turns (page size). Default 20, max 100."`
	Cursor    string `query:"cursor" doc:"Opaque pagination cursor from a previous response's next_cursor. Returns the next (newer) page of turns."`
}

// SessionFields are the members of a listed session. The type has none of its methods: huma cannot extend a body that embeds a type with methods.
type SessionFields usagelog.Session

// sessionWithTurns is a session and one page of its turns.
type sessionWithTurns struct {
	SessionFields
	RunningCalls []usagelog.RunningCall `json:"running_calls" doc:"The calls that were running in the session's newest canonical request, in the order they were made, at most the latest 100. Empty when none was, or no request told. Stored with request capture off too."`
	Turns        []sessionTurn          `json:"turns" doc:"The session's requests by start time, the oldest first. Failed and refused requests are turns, requests that only count tokens are not."`
	NextCursor   string                 `json:"next_cursor,omitempty" doc:"Pass back as ?cursor= for the next page of turns; absent on the last page."`
}

type sessionGetOutput struct {
	Body sessionWithTurns
}

func registerSessions(api huma.API, d Deps, protect huma.Middlewares) {
	if d.UsageReader == nil {
		return
	}

	huma.Register(api, huma.Operation{
		OperationID: "sessions_list",
		Method:      http.MethodGet,
		Path:        "/sessions",
		Summary:     "List sessions, newest activity first, filterable",
		Description: "Returns the sessions with at least one request matching the " +
			"filters and the time window of the usage endpoints; without since or " +
			"from the window is the last hour. first_seen, last_seen and the numbers " +
			"of a row cover the matching requests only. The numbers are those of " +
			"/usage/summary for the same filters grouped by session_id, without the " +
			"requests that only count tokens; a session whose every matching request " +
			"is left out of them is listed with 0 requests. The title, metadata and " +
			"parent are the session's own, stored with request capture off too, and " +
			"returned to every caller who may read one of its requests. A request without an account or a session " +
			"id is in no session. Lists what the caller may read in /usage/events.",
		Tags:        []string{"sessions"},
		Middlewares: protect,
		Errors:      []int{400, 401, 500},
	}, func(ctx context.Context, in *sessionListInput) (*sessionListOutput, error) {
		q, err := in.toEventQuery()
		if err != nil {
			return nil, err
		}
		q.Limit = usage.SessionLimit(in.Limit)
		after, err := decodeSessionCursor(in.Cursor)
		if err != nil {
			return nil, err
		}
		sc, err := scopeOf(ctx, d.Authz, d.Catalog, "usage")
		if err != nil {
			return nil, err
		}
		out := &sessionListOutput{}
		out.Body.Sessions = []usagelog.Session{}
		if !scopeEventQuery(&q, sc) {
			return out, nil
		}
		found, err := d.UsageReader.Sessions(ctx, usagelog.SessionQuery{EventQuery: q, After: after})
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		if len(found) > 0 {
			out.Body.Sessions = found
		}
		if len(found) == q.Limit {
			out.Body.NextCursor = encodeSessionCursor(found[len(found)-1].Cursor())
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "sessions_stats",
		Method:      http.MethodGet,
		Path:        "/sessions/stats",
		Summary:     "Average, median, 95th percentile and maximum across sessions",
		Description: "Returns the number of sessions in which a request ran, and " +
			"figures across them for the cost, all tokens, the requests and the cache hit " +
			"share of a session, for the filters and time window of /sessions and over all " +
			"its pages; without since or from the window is the last hour. A session's " +
			"numbers are those of its row in the list, so they cover the matching requests " +
			"only. sessions can be lower than the number of rows in the list: a session " +
			"listed with 0 requests, for example because relay refused all of them, they only " +
			"counted tokens, or they ended without an answer from the provider, is not in " +
			"these figures. unpriced_sessions is the " +
			"number of sessions with a request that has no cost: they are in the cost " +
			"figures with the cost of their other requests, 0 when there are none. " +
			"Covers what the caller may read in /usage/events.",
		Tags:        []string{"sessions"},
		Middlewares: protect,
		Errors:      []int{400, 401, 500},
	}, func(ctx context.Context, in *sessionStatsInput) (*sessionStatsOutput, error) {
		q, err := in.toEventQuery()
		if err != nil {
			return nil, err
		}
		sc, err := scopeOf(ctx, d.Authz, d.Catalog, "usage")
		if err != nil {
			return nil, err
		}
		if !scopeEventQuery(&q, sc) {
			return &sessionStatsOutput{}, nil
		}
		stats, err := d.UsageReader.SessionStats(ctx, q)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		return &sessionStatsOutput{Body: stats}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "sessions_get",
		Method:      http.MethodGet,
		Path:        "/sessions/{account_id}/{session_id}",
		Summary:     "Fetch one session with its numbers and a page of its turns",
		Description: "Returns the session a caller named with session_config, or a known " +
			"client named in its headers, over every usage record still kept that the " +
			"caller may read in /usage/events: its " +
			"title, metadata and parent, and the requests, errors, tokens and cost " +
			"worked out from the records. Requests " +
			"that only count tokens and requests that never reached an upstream are " +
			"not in the numbers. running_calls holds the calls its newest canonical " +
			"request reported as running. turns holds a page of the session's requests, the " +
			"oldest first by start time, each with the messages that are new in it and " +
			"the answer when request capture stored them and the caller may read " +
			"them in /logs/{request_id}, or with the reason why not; the numbers " +
			"cover every page. 404 when no record of the session is left or the " +
			"caller may read none of them.",
		Tags:        []string{"sessions"},
		Middlewares: protect,
		Errors:      []int{400, 401, 404, 500},
	}, func(ctx context.Context, in *sessionGetInput) (*sessionGetOutput, error) {
		var page usagelog.EventQuery
		if in.Cursor != "" {
			ts, id, err := decodeCursor(in.Cursor)
			if err != nil {
				return nil, err
			}
			page.CursorTS, page.CursorID = ts, id
		}
		page.Limit = in.Limit
		sc, err := scopeOf(ctx, d.Authz, d.Catalog, "usage")
		if err != nil {
			return nil, err
		}
		notFound := huma.Error404NotFound("no session " + in.SessionID + " in account " + in.AccountID)
		var q usagelog.EventQuery
		if !scopeEventQuery(&q, sc) {
			return nil, notFound
		}
		s, err := usage.ReadSession(ctx, d.UsageReader, in.AccountID, in.SessionID, q)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		if s == nil {
			return nil, notFound
		}
		scopeEventQuery(&page, sc)
		var (
			running []usage.RunningCall
			events  []usagelog.Event
			more    bool
		)
		g, gctx := errgroup.WithContext(ctx)
		g.Go(func() (err error) {
			running, err = usage.ReadRunningCalls(gctx, d.UsageReader, in.AccountID, in.SessionID, q)
			return err
		})
		g.Go(func() (err error) {
			events, more, err = usage.ReadTurns(gctx, d.UsageReader, in.AccountID, in.SessionID, page)
			return err
		})
		if err := g.Wait(); err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		logs, err := scopeOf(ctx, d.Authz, d.Catalog, "logs")
		if err != nil {
			return nil, err
		}
		out := &sessionGetOutput{Body: sessionWithTurns{SessionFields: SessionFields(*s), RunningCalls: running}}
		if out.Body.Turns, err = readTurns(ctx, d, logs, turnPage{accountID: in.AccountID, sessionID: in.SessionID, query: page, events: events}); err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		if more {
			last := events[len(events)-1]
			out.Body.NextCursor = encodeCursor(last.Timestamp, last.RequestID)
		}
		return out, nil
	})
}
