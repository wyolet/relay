package control

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/actor"
	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/authz"
	appcatalog "github.com/wyolet/relay/app/catalog"
	"github.com/wyolet/relay/app/catalog/catalogtest"
	"github.com/wyolet/relay/app/project"
	"github.com/wyolet/relay/app/role"
	"github.com/wyolet/relay/app/rolebinding"
	"github.com/wyolet/relay/app/team"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/internal/adapterspecs"
	"github.com/wyolet/relay/pkg/meta"
	"github.com/wyolet/relay/pkg/payload"
	v1 "github.com/wyolet/relay/sdk/v1"
)

var turnsStart = time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

// batchPayloads is a payload store that reads several records at once and remembers which it was asked for.
type batchPayloads struct {
	stored map[string]payload.BatchResult
	err    error
	asked  []string
}

func (b *batchPayloads) Get(context.Context, string) (payload.Record, error) {
	return payload.Record{}, errors.New("a session reads its bodies in one call")
}

func (b *batchPayloads) GetBatch(_ context.Context, requestIDs []string) (map[string]payload.BatchResult, error) {
	b.asked = append(b.asked, requestIDs...)
	found := map[string]payload.BatchResult{}
	for _, id := range requestIDs {
		if r, ok := b.stored[id]; ok {
			found[id] = r
		}
	}
	return found, b.err
}

func storedBatch(records ...payload.Record) *batchPayloads {
	b := &batchPayloads{stored: map[string]payload.BatchResult{}}
	for _, r := range records {
		b.stored[r.RequestID] = payload.BatchResult{Record: r}
	}
	return b
}

func turnEvent(id string, at time.Duration, edit func(*usagelog.Event)) usagelog.Event {
	ev := usagelog.Event{RequestID: id, Timestamp: turnsStart.Add(at), Status: 200, Source: "pipeline", RequestShape: "canonical", LaneAccountID: "acct", SessionID: "s"}
	if edit != nil {
		edit(&ev)
	}
	return ev
}

type turnsAnswer struct {
	Requests   int64           `json:"requests"`
	Title      string          `json:"title"`
	ParentID   string          `json:"parent_id"`
	Metadata   map[string]any  `json:"metadata"`
	Turns      json.RawMessage `json:"turns"`
	NextCursor string          `json:"next_cursor"`

	RunningCalls []usagelog.RunningCall `json:"running_calls"`

	turns []sessionTurn
	raw   string
}

func (a turnsAnswer) ids() []string {
	ids := []string{}
	for _, turn := range a.turns {
		ids = append(ids, turn.RequestID)
	}
	return ids
}

func (a turnsAnswer) contents() map[string]string {
	contents := map[string]string{}
	for _, turn := range a.turns {
		contents[turn.RequestID] = turn.Content
	}
	return contents
}

func turnsAPI(t *testing.T, d Deps, actors map[string]*actor.Actor) http.Handler {
	t.Helper()
	r, api := testAPI(t, actors)
	d.Adapters = adapter.NewRegistry(adapterspecs.Specs()...)
	registerSessions(api, d, nil)
	return r
}

func readSessionTurns(t *testing.T, h http.Handler, who, query string) turnsAnswer {
	t.Helper()
	w := scopeReq(t, h, who, http.MethodGet, "/sessions/acct/s?"+query, "")
	a := turnsAnswer{raw: w.Body.String()}
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%s: %d (%v): %s", query, w.Code, err, w.Body)
	}
	if err := json.Unmarshal(a.Turns, &a.turns); err != nil || a.turns == nil {
		t.Fatalf("turns = %s (%v), want an array", a.Turns, err)
	}
	return a
}

func gzipBytes(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const (
	canonicalRequest = `{"model":"m","input":[{"type":"message","role":"user","content":"hi"}]}`
	canonicalAnswer  = `{"id":"g1","model":"m","status":"completed","output":[{"type":"message","id":"m1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}`
	hiMessages       = `[{"type":"message","role":"user","content":"hi"}]`
	chatMessages     = `[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]`
	chatUserMessages = `[{"role":"user","content":"hi"}]`
	chatStream       = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hel\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	anthropicAnswer = `{"id":"a1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
)

func TestSessionTurns_Content(t *testing.T) {
	for _, tc := range []struct {
		name       string
		edit       func(*usagelog.Event)
		stored     *payload.BatchResult
		content    string
		messages   string
		text       string // of the reply; "-" for an answer without a reply member
		incomplete bool
	}{
		{name: "canonical", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest), ResponseBody: []byte(canonicalAnswer)}},
			content: "available", messages: hiMessages, text: "hello"},
		{name: "a string input", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"input":"hi"}`), ResponseBody: []byte(canonicalAnswer)}},
			content: "available", messages: `["hi"]`, text: "hello"},
		{name: "chat, streamed", edit: func(ev *usagelog.Event) { ev.RequestShape = "openai" },
			stored:  &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"messages":` + chatMessages + `,"stream":true}`), ResponseBody: []byte(chatStream)}},
			content: "available", messages: chatUserMessages, text: "hello"},
		{name: "chat, streamed and compressed", edit: func(ev *usagelog.Event) { ev.RequestShape = "openai" },
			stored:  &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"messages":` + chatMessages + `}`), ResponseBody: gzipBytes(t, chatStream)}},
			content: "available", messages: chatUserMessages, text: "hello"},
		{name: "responses", edit: func(ev *usagelog.Event) { ev.RequestShape = "openai_responses" },
			stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"input":[{"role":"user","content":"hi"}]}`),
				ResponseBody: []byte(`{"id":"r1","object":"response","status":"completed","model":"m","output":[{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello","annotations":[]}]}]}`)}},
			content: "available", messages: `[{"role":"user","content":"hi"}]`, text: "hello"},
		{name: "answered in another shape", edit: func(ev *usagelog.Event) {
			ev.RequestShape, ev.Extras = "openai", map[string]string{"response_shape": "anthropic"}
		}, stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"messages":` + chatMessages + `}`), ResponseBody: []byte(anthropicAnswer)}},
			content: "available", messages: chatUserMessages, text: "hello"},
		{name: "failed", edit: func(ev *usagelog.Event) { ev.Status, ev.ErrorKind = 502, "upstream_error" },
			stored:  &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest), ResponseBody: []byte(`{"error":{"message":"overloaded"}}`)}},
			content: "available", messages: hiMessages},
		{name: "a cut answer", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest), ResponseBody: []byte(canonicalAnswer[:50]), ResponseTruncated: true}},
			content: "available", messages: hiMessages, incomplete: true},
		{name: "a stream that broke off", edit: func(ev *usagelog.Event) { ev.RequestShape = "openai" },
			stored:  &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"messages":` + chatMessages + `}`), ResponseBody: []byte(chatStream[:bytes.Index([]byte(chatStream), []byte("\n\n"))+2])}},
			content: "available", messages: chatUserMessages, text: "hel", incomplete: true},
		{name: "a request without messages", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"model":"m"}`), ResponseBody: []byte(canonicalAnswer)}},
			content: "available", messages: `[]`, text: "hello"},

		{name: "messages that are null", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"input":null}`), ResponseBody: []byte(canonicalAnswer)}},
			content: "available", messages: `[]`, text: "hello"},
		{name: "a member sent twice", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"input":{"a":1},"conversation":"c","conversation":null,"input":["hi"]}`), ResponseBody: []byte(canonicalAnswer)}},
			content: "available", messages: `["hi"]`, text: "hello"},
		{name: "an escaped member name", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"inp\u0075t":["hi"]}`), ResponseBody: []byte(canonicalAnswer)}},
			content: "available", messages: `["hi"]`, text: "hello"},
		{name: "a body cut inside its messages", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest[:50]), ResponseBody: []byte(canonicalAnswer)}},
			content: "unreadable", text: "hello"},
		{name: "a body cut after its messages", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest[:len(canonicalRequest)-1]), ResponseBody: []byte(canonicalAnswer)}},
			content: "unreadable", text: "hello"},
		{name: "a body with more after it", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest + "{}"), ResponseBody: []byte(canonicalAnswer)}},
			content: "unreadable", text: "hello"},

		{name: "nothing stored", content: "not_captured", text: "-"},
		{name: "a record without a request body", stored: &payload.BatchResult{}, content: "not_captured", text: "-", incomplete: true},
		{name: "a cut request", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest[:30]), RequestTruncated: true, ResponseBody: []byte(canonicalAnswer)}},
			content: "truncated", text: "hello"},
		{name: "a request that cannot be rebuilt", stored: &payload.BatchResult{Record: payload.Record{ResponseBody: []byte(canonicalAnswer)}, Err: payload.ErrIntegrity},
			content: "unreadable", text: "hello"},
		{name: "a record without a shape", edit: func(ev *usagelog.Event) { ev.RequestShape = "" },
			stored:  &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest), ResponseBody: []byte(canonicalAnswer)}},
			content: "unreadable", text: "-"},
		{name: "an unknown shape", edit: func(ev *usagelog.Event) { ev.RequestShape = "telegram" },
			stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(canonicalRequest)}}, content: "unreadable", text: "-"},
		{name: "a body that is not JSON", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte("hi"), ResponseBody: []byte(canonicalAnswer)}},
			content: "unreadable", text: "hello"},
		{name: "messages that are no list", stored: &payload.BatchResult{Record: payload.Record{RequestBody: []byte(`{"input":{"a":1}}`), ResponseBody: []byte(canonicalAnswer)}},
			content: "unreadable", text: "hello"},
		{name: "a body of another owner", stored: &payload.BatchResult{Record: payload.Record{ProjectID: "p-other", RequestBody: []byte(canonicalRequest), ResponseBody: []byte(canonicalAnswer)}},
			content: "not_captured", text: "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := turnEvent("r-1", 0, tc.edit)
			store := &batchPayloads{stored: map[string]payload.BatchResult{}}
			if tc.stored != nil {
				store.stored["r-1"] = *tc.stored
			}
			h := turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: &fakeUsageReader{events: []usagelog.Event{ev}}, PayloadReader: store}, scopeActors)
			turn := readSessionTurns(t, h, "root", "").turns[0]

			if turn.Content != tc.content || turn.Shape != ev.RequestShape || turn.ReplyIncomplete != tc.incomplete {
				t.Errorf("content %q, shape %q, reply_incomplete %v, want %q, %q, %v", turn.Content, turn.Shape, turn.ReplyIncomplete, tc.content, ev.RequestShape, tc.incomplete)
			}
			messages := ""
			if turn.Messages != nil {
				raw, err := json.Marshal(turn.Messages)
				if err != nil {
					t.Fatal(err)
				}
				messages = string(raw)
			}
			if messages != tc.messages {
				t.Errorf("messages = %s, want %s", messages, tc.messages)
			}
			if text := replyText(t, turn); text != tc.text {
				t.Errorf("reply = %q, want %q", text, tc.text)
			}
		})
	}
}

func replyText(t *testing.T, turn sessionTurn) string {
	t.Helper()
	if turn.Reply == nil {
		return "-"
	}
	text := ""
	for _, raw := range turn.Reply {
		var item struct {
			Type    string
			Content []struct{ Text string }
		}
		if err := json.Unmarshal(raw, &item); err != nil || item.Type != "message" {
			t.Fatalf("reply item %s (%v), want a canonical message", raw, err)
		}
		for _, part := range item.Content {
			text += part.Text
		}
	}
	return text
}

// Turns come in the order they started, whatever their seq, their history and the reply they name.
func TestSessionTurns_OrderedByStartAlone(t *testing.T) {
	seq := func(n int64, last string) func(*usagelog.Event) {
		return func(ev *usagelog.Event) { ev.Seq, ev.LastMessageID = new(n), last }
	}
	reader := &fakeUsageReader{events: []usagelog.Event{
		turnEvent("a-third", 3*time.Millisecond, seq(3, "msg_unknown")),
		turnEvent("z-first", time.Millisecond, seq(5, "")),
		turnEvent("counting", time.Millisecond, func(ev *usagelog.Event) { ev.Source = "count" }),
		turnEvent("m-second", 2*time.Millisecond, seq(3, "")),
		turnEvent("failed", 4*time.Millisecond, func(ev *usagelog.Event) { ev.Status, ev.ErrorKind = 502, "upstream_error" }),
		turnEvent("refused", 5*time.Millisecond, func(ev *usagelog.Event) {
			ev.Status, ev.ErrorKind, ev.Refusal = 429, "rate_limited", "no_capacity"
		}),
	}}
	store := storedBatch(
		payload.Record{RequestID: "z-first", RequestBody: []byte(`{"input":["a","b","c"]}`), ResponseBody: []byte(canonicalAnswer)},
		payload.Record{RequestID: "a-third", RequestBody: []byte(`{"input":["a"]}`)},
	)
	h := turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors)
	got := readSessionTurns(t, h, "root", "")
	if diff := cmp.Diff([]string{"z-first", "m-second", "a-third", "failed", "refused"}, got.ids()); diff != "" {
		t.Fatalf("turns (-want +got):\n%s", diff)
	}
	if third := got.turns[2]; *third.Seq != 3 || third.LastMessageID != "msg_unknown" || third.Content != "available" || third.BaseRequestID != "z-first" || len(third.Messages) != 0 {
		t.Errorf("third turn = %+v, want seq 3, the last_message_id as sent and nothing new in its shorter history", third)
	}
}

func TestSessionTurns_Pages(t *testing.T) {
	reader, store := &fakeUsageReader{}, storedBatch()
	want := []string{}
	for i := range 130 {
		id := fmt.Sprintf("r-%03d", i)
		want = append(want, id)
		reader.events = append(reader.events, turnEvent(id, time.Duration(i/3)*time.Millisecond, nil))
		store.stored[id] = payload.BatchResult{Record: payload.Record{RequestID: id, RequestBody: []byte(canonicalRequest)}}
	}
	h := turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors)
	for query, sizes := range map[string][]int{
		"":           {20, 20, 20, 20, 20, 20, 10},
		"limit=100":  {100, 30},
		"limit=1000": {100, 30},
		"limit=65":   {65, 65},
	} {
		t.Run(query, func(t *testing.T) {
			got, gotSizes := []string{}, []int{}
			for cursor := ""; ; {
				store.asked = nil
				page := readSessionTurns(t, h, "root", query+cursor)
				read := want[max(0, len(got)-20) : len(got)+len(page.turns)]
				if !slices.Equal(store.asked, read) {
					t.Errorf("bodies read: %v, want those of the page and of the 20 turns before it %v", store.asked, read)
				}
				if page.Requests != 130 {
					t.Errorf("requests = %d, want all 130 on every page", page.Requests)
				}
				got, gotSizes = append(got, page.ids()...), append(gotSizes, len(page.turns))
				if page.NextCursor == "" || len(got) > len(want) {
					break
				}
				cursor = "&cursor=" + page.NextCursor
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("turns over all pages (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(sizes, gotSizes); diff != "" {
				t.Errorf("page sizes (-want +got):\n%s", diff)
			}
		})
	}
	wantAPIError(t, scopeReq(t, h, "root", http.MethodGet, "/sessions/acct/s?cursor=!!", ""), http.StatusBadRequest, "", "invalid cursor")
}

// A backend that would search everything it holds for one body is not asked for any.
func TestSessionTurns_BackendWithoutBatchReads(t *testing.T) {
	reader := &fakeUsageReader{events: []usagelog.Event{turnEvent("r-1", 0, nil), turnEvent("r-2", time.Second, nil)}}
	for name, store := range map[string]payload.Reader{"file": searchedPayloads{t}, "a front of one": &batchPayloads{err: fmt.Errorf("%w (file)", payload.ErrBatchUnsupported)}, "none": nil} {
		t.Run(name, func(t *testing.T) {
			got := readSessionTurns(t, turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: store}, scopeActors), "root", "")
			if diff := cmp.Diff(map[string]string{"r-1": "unsupported", "r-2": "unsupported"}, got.contents()); diff != "" || got.Requests != 2 {
				t.Errorf("%d requests, contents (-want +got):\n%s", got.Requests, diff)
			}
		})
	}
}

type searchedPayloads struct{ t *testing.T }

func (s searchedPayloads) Get(_ context.Context, id string) (payload.Record, error) {
	s.t.Errorf("the store was searched for %s", id)
	return payload.Record{}, payload.ErrNotFound
}

func TestSessionTurns_StoreFailure(t *testing.T) {
	reader := &fakeUsageReader{events: []usagelog.Event{turnEvent("r-1", 0, nil)}}
	h := turnsAPI(t, Deps{Authz: testRBAC(), UsageReader: reader, PayloadReader: &batchPayloads{err: errors.New("store down")}}, scopeActors)
	if w := scopeReq(t, h, "root", http.MethodGet, "/sessions/acct/s", ""); w.Code != http.StatusInternalServerError {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
}

func catalogRBAC(cat *appcatalog.Catalog) authz.RBAC {
	return authz.RBAC{Snap: func() authz.Snapshot { return cat.Current() }}
}

// projectReaders is a catalog with projects p-1 and p-2 and the actors that read them: "one" the usage and logs of p-1, "numbers" the usage of p-1, "mixed" the usage of both and the logs of p-1, "member" neither.
func projectReaders(t *testing.T) (*appcatalog.Catalog, map[string]*actor.Actor) {
	t.Helper()
	readable := func(name string, kinds ...string) *role.Role {
		return &role.Role{Meta: meta.Metadata{ID: name, Name: name, Owner: meta.Global}, Spec: role.Spec{Enabled: new(true), Rules: []role.Rule{{Kinds: kinds, Verbs: []string{"read", "list", "get"}}}}}
	}
	inProject := func(id string) *project.Project {
		p := &project.Project{Meta: meta.Metadata{ID: id, Name: id}, Spec: project.Spec{TeamID: "t-1", Enabled: new(true)}}
		p.StampOwner()
		return p
	}
	bind := func(who, roleID, projectID string) *rolebinding.RoleBinding {
		b := &rolebinding.RoleBinding{Meta: meta.Metadata{ID: who + roleID + projectID, Name: who + "-" + roleID + "-" + projectID}}
		b.Spec.RoleID, b.Spec.Scope, b.Spec.Enabled = roleID, meta.Owner{Kind: meta.OwnerProject, ID: projectID}, new(true)
		b.Spec.Subjects = []rolebinding.Subject{{Kind: rolebinding.SubjectUser, ID: who}}
		b.StampOwner()
		return b
	}
	cat := catalogtest.Catalog{
		Teams:    []*team.Team{{Meta: meta.Metadata{ID: "t-1", Name: "t-1", Owner: meta.Global}, Spec: team.Spec{Enabled: new(true)}}},
		Projects: []*project.Project{inProject("p-1"), inProject("p-2")},
		Roles:    []*role.Role{readable("both", "usage", "logs"), readable("numbers", "usage")},
		RoleBindings: []*rolebinding.RoleBinding{
			bind("u-one", "both", "p-1"),
			bind("u-numbers", "numbers", "p-1"),
			bind("u-mixed", "both", "p-1"), bind("u-mixed", "numbers", "p-2"),
		},
	}.Load(t)
	actors := map[string]*actor.Actor{"root": scopeActors["root"]}
	for _, who := range []string{"one", "numbers", "mixed", "member"} {
		actors[who] = &actor.Actor{UserID: "u-" + who, Subjects: appcatalog.UserSubjects("u-"+who, nil, nil)}
	}
	return cat, actors
}

// One session with requests in two projects: each reader gets the turns, the numbers and the messages of the records they may read, and nothing of another one.
func TestSessionTurns_ReaderOfSomeRecords(t *testing.T) {
	cat, actors := projectReaders(t)
	of := func(projectID, principalID string) func(*usagelog.Event) {
		return func(ev *usagelog.Event) {
			ev.ProjectID, ev.PrincipalID = projectID, principalID
			ev.RunningCalls = []usagelog.RunningCall{{CallID: "call-of-" + ev.RequestID, Status: v1.StatusInProgress}}
		}
	}
	newestReadable := map[string]string{"root": "second-of-2", "one": "second-of-1", "numbers": "second-of-1", "mixed": "second-of-2", "member": "first-of-1"}
	reader := &fakeUsageReader{events: []usagelog.Event{
		turnEvent("first-of-1", 0, of("p-1", "u-member")),
		turnEvent("first-of-2", time.Millisecond, func(ev *usagelog.Event) {
			of("p-2", "u-other")(ev)
			ev.SessionTitle, ev.SessionParentID, ev.SessionMetadata = new("Fix the login redirect"), "parent", map[string]string{"k": "v"}
		}),
		turnEvent("second-of-1", 2*time.Millisecond, of("p-1", "u-other")),
		turnEvent("second-of-2", 3*time.Millisecond, of("p-2", "u-other")),
	}}
	store := storedBatch()
	for _, ev := range reader.events {
		store.stored[ev.RequestID] = payload.BatchResult{Record: payload.Record{RequestID: ev.RequestID, ProjectID: ev.ProjectID, PrincipalID: ev.PrincipalID, RequestBody: []byte(`{"input":"asked by ` + ev.RequestID + `"}`)}}
	}
	h := turnsAPI(t, Deps{Authz: catalogRBAC(cat), Catalog: cat, UsageReader: reader, PayloadReader: store}, actors)

	for who, want := range map[string]map[string]string{
		"root":    {"first-of-1": "available", "first-of-2": "available", "second-of-1": "available", "second-of-2": "available"},
		"one":     {"first-of-1": "available", "second-of-1": "available"},
		"numbers": {"first-of-1": "no_access", "second-of-1": "no_access"},
		"mixed":   {"first-of-1": "available", "first-of-2": "no_access", "second-of-1": "available", "second-of-2": "no_access"},
		"member":  {"first-of-1": "available"},
	} {
		t.Run(who, func(t *testing.T) {
			store.asked = nil
			got := readSessionTurns(t, h, who, "")
			if diff := cmp.Diff(want, got.contents()); diff != "" {
				t.Errorf("turns (-want +got):\n%s", diff)
			}
			if got.Requests != int64(len(want)) {
				t.Errorf("requests = %d, want %d", got.Requests, len(want))
			}
			if got.Title != "Fix the login redirect" || got.ParentID != "parent" || got.Metadata["k"] != "v" {
				t.Errorf("title %q, parent %q, metadata %v, want them as the session has them", got.Title, got.ParentID, got.Metadata)
			}
			if len(got.RunningCalls) != 1 || got.RunningCalls[0].CallID != "call-of-"+newestReadable[who] {
				t.Errorf("running calls %v, want the one of %s", got.RunningCalls, newestReadable[who])
			}
			for _, ev := range reader.events {
				readable := want[ev.RequestID] == "available"
				if slices.Contains(store.asked, ev.RequestID) != readable {
					t.Errorf("the body of %s read: %v, want %v", ev.RequestID, !readable, readable)
				}
				if bytes.Contains([]byte(got.raw), []byte("asked by "+ev.RequestID)) != readable {
					t.Errorf("the messages of %s returned: %v, want %v", ev.RequestID, !readable, readable)
				}
				if _, visible := want[ev.RequestID]; !visible && bytes.Contains([]byte(got.raw), []byte(ev.RequestID)) {
					t.Errorf("the answer names %s: %s", ev.RequestID, got.raw)
				}
			}
			if page := readSessionTurns(t, h, who, "limit=1"); (page.NextCursor != "") != (len(want) > 1) {
				t.Errorf("next_cursor %q with %d readable turns", page.NextCursor, len(want))
			}
		})
	}
}
