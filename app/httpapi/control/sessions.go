// Sessions read-side endpoint: one session of the usage records that carry its id, with the title, metadata and parent its requests sent.
//
//	GET /sessions/{account_id}/{session_id}

package control

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/usagelog"
)

type sessionGetInput struct {
	AccountID string `path:"account_id" doc:"Id of the account the session's requests ran in, percent-encoded."`
	SessionID string `path:"session_id" doc:"The session's id as the caller sent it, percent-encoded."`
}

type sessionGetOutput struct {
	Body usagelog.Session
}

func registerSessions(api huma.API, d Deps, protect huma.Middlewares) {
	if d.UsageReader == nil {
		return
	}

	huma.Register(api, huma.Operation{
		OperationID: "sessions_get",
		Method:      http.MethodGet,
		Path:        "/sessions/{account_id}/{session_id}",
		Summary:     "Fetch one session with its title and its numbers",
		Description: "Returns the session a caller named with session_config, or a known " +
			"client named in its headers, over every usage record still kept: its " +
			"title, metadata and parent, and the requests, errors, tokens and cost " +
			"worked out from the records. Requests " +
			"that only count tokens and requests that never reached an upstream are " +
			"not in the numbers. 404 when no record of the session is left, and for " +
			"a caller who may not read all usage.",
		Tags:        []string{"sessions"},
		Middlewares: protect,
		Errors:      []int{401, 404, 500},
	}, func(ctx context.Context, in *sessionGetInput) (*sessionGetOutput, error) {
		sc, err := scopeOf(ctx, d.Authz, d.Catalog, "usage")
		if err != nil {
			return nil, err
		}
		notFound := huma.Error404NotFound("no session " + in.SessionID + " in account " + in.AccountID)
		// The numbers cover the whole session, so a reader of part of the stream gets none of it.
		if !sc.unrestricted {
			return nil, notFound
		}
		s, err := d.UsageReader.Session(ctx, in.AccountID, in.SessionID)
		if err != nil {
			return nil, huma.Error500InternalServerError(err.Error())
		}
		if s == nil {
			return nil, notFound
		}
		return &sessionGetOutput{Body: *s}, nil
	})
}
