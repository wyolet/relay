// Log erasure: deletes the request/response bodies payload logging stored for a project and/or principal, and clears the title and metadata of their sessions. Usage events are left alone; they hold numbers and ids, not content.
//
//	POST /logs/erase   {"projectId": "...", "principalId": "..."}

package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/wyolet/relay/app/audit"
	"github.com/wyolet/relay/app/authz"
	"github.com/wyolet/relay/app/payloadlog"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/pkg/meta"
)

type logsEraseInput struct {
	Body struct {
		ProjectID   string `json:"projectId,omitempty" doc:"Erase what was logged for this project id."`
		PrincipalID string `json:"principalId,omitempty" doc:"Erase what was logged for this principal (user or service account) id. With projectId, only that principal's requests in that project."`
	}
}

type logsEraseOutput struct {
	Body struct {
		Requests uint64 `json:"requests" doc:"Captured requests matched and erased."`
		Sessions int64  `json:"sessions" doc:"Sessions whose title or metadata was cleared; ones that had neither are not counted."`
	}
}

func registerLogsErase(api huma.API, d Deps, protect huma.Middlewares) {
	if d.PayloadReader == nil && d.UsageReader == nil {
		return
	}
	huma.Register(api, huma.Operation{
		OperationID: "logs_erase",
		Method:      http.MethodPost,
		Path:        "/logs/erase",
		Summary:     "Erase captured bodies and session titles by project and/or principal",
		Description: "Deletes the captured request/response bodies of a project, " +
			"a principal, or one principal within a project, and returns once the " +
			"backend has deleted them. Clears the title and metadata of every " +
			"session with a kept usage record of that selection, also when other " +
			"principals or projects took part in it; a request that started before " +
			"the erase cannot set them again. Usage records (tokens, cost, timing, " +
			"ids) are kept. Admin only. 501 when a backend cannot erase what it " +
			"holds: the message names what is left, and the rest is erased.",
		Tags:        []string{"logs"},
		Middlewares: protect,
		Errors:      []int{400, 401, 403, 500, 501},
	}, func(ctx context.Context, in *logsEraseInput) (*logsEraseOutput, error) {
		started := time.Now()
		f := payloadlog.EraseFilter{ProjectID: in.Body.ProjectID, PrincipalID: in.Body.PrincipalID}
		res := eraseResource(f)
		if err := d.Authz.Authorize(ctx, "logs.erase", authz.Resource{Kind: res.Kind, ID: res.ID, Owner: res.Owner}); err != nil {
			return nil, mapAuthzErr(err)
		}
		// Under single mode every signed-in user passes Authorize; erasing
		// another tenant's captures stays an operator action.
		if !authz.IsAdmin(ctx) {
			audit.Record(ctx, "logs.erase", res, audit.StatusDenied)
			return nil, huma.Error403Forbidden("logs may only be erased by an admin")
		}
		if f.ProjectID == "" && f.PrincipalID == "" {
			return nil, huma.Error400BadRequest("projectId or principalId is required")
		}

		// Each is erased whatever became of the other. Titles go first, because rewriting the bodies can outlast the client.
		sessions, titlesErr := eraseTitles(ctx, d.UsageReader, usagelog.SessionErase{ProjectID: f.ProjectID, PrincipalID: f.PrincipalID, At: started})
		requests, bodiesErr := eraseBodies(ctx, d.PayloadReader, f)

		// A failed erase may have done all, some or nothing, so only the other's number is stated.
		counts := map[string]int64{}
		var erased []string
		if eraseOutcomeKnown(bodiesErr) {
			counts["requests"] = int64(requests)
			if requests > 0 {
				erased = append(erased, fmt.Sprintf("the bodies of %d requests", requests))
			}
		}
		if eraseOutcomeKnown(titlesErr) {
			counts["sessions"] = sessions
			if sessions > 0 {
				erased = append(erased, fmt.Sprintf("the title and metadata of %d sessions", sessions))
			}
		}
		audit.Counted(ctx, counts)
		if titlesErr == nil && bodiesErr == nil {
			audit.Record(ctx, "logs.erase", res, audit.StatusAllowed)
			out := &logsEraseOutput{}
			out.Body.Requests, out.Body.Sessions = requests, sessions
			return out, nil
		}
		msg := joinErrors("; ", titlesErr, bodiesErr)
		if len(erased) > 0 {
			msg += "; erased " + strings.Join(erased, " and ")
		}
		if !eraseOutcomeKnown(titlesErr) || !eraseOutcomeKnown(bodiesErr) {
			// Some of it may already be gone, so the attempt is recorded.
			audit.Record(ctx, "logs.erase", res, audit.StatusError)
			return nil, huma.Error500InternalServerError(msg)
		}
		if len(erased) > 0 {
			audit.Record(ctx, "logs.erase", res, audit.StatusAllowed)
		}
		return nil, huma.Error501NotImplemented(msg)
	})
}

func eraseTitles(ctx context.Context, r usagelog.Reader, e usagelog.SessionErase) (int64, error) {
	if r == nil {
		return 0, nil
	}
	return r.EraseSessions(ctx, e)
}

func eraseBodies(ctx context.Context, r payloadlog.Reader, f payloadlog.EraseFilter) (uint64, error) {
	if r == nil {
		return 0, nil
	}
	eraser, ok := r.(payloadlog.Eraser)
	if !ok {
		return 0, payloadlog.ErrEraseUnsupported
	}
	erased, err := eraser.Erase(ctx, f)
	return erased.Requests, err
}

func joinErrors(sep string, errs ...error) string {
	var msgs []string
	for _, err := range errs {
		if err != nil {
			msgs = append(msgs, err.Error())
		}
	}
	return strings.Join(msgs, sep)
}

// eraseOutcomeKnown reports whether an erase that ended with err is known to have erased all it reached or, on a backend that cannot erase, nothing.
func eraseOutcomeKnown(err error) bool {
	return err == nil || errors.Is(err, payloadlog.ErrEraseUnsupported) || errors.Is(err, usagelog.ErrSessionEraseUnsupported)
}

// eraseResource carries the filter into the audit row: the project as the
// owner, the principal as the id.
func eraseResource(f payloadlog.EraseFilter) audit.Resource {
	res := audit.Resource{Kind: "logs", ID: f.PrincipalID}
	if f.ProjectID != "" {
		res.Owner = &meta.Owner{Kind: meta.OwnerProject, ID: f.ProjectID}
	}
	return res
}
