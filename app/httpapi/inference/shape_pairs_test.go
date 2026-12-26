package inference

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/binding"
	"github.com/wyolet/relay/pkg/catalogkind/host"
	"github.com/wyolet/relay/pkg/meta"
	v1 "github.com/wyolet/relay/sdk/v1"
)

const (
	shapePairsDir  = "testdata/shape_pairs"
	sdkRepliesDir  = "../../../sdk/adapters/testdata"
	recordPairsCmd = "go test ./app/httpapi/inference -run '^TestRecordedShapePairs$' -update"

	// The request every reply is recorded with; the other requests get the plain text reply only.
	everyReplyRequest = "tool_call"
	textReply         = "text"
)

// pairUpstream is a host the pairs send to. Real host and model names, so the wire rules and defaults the catalog names give them apply.
type pairUpstream struct {
	adapter               adapters.Name
	host, provider, model string
	backend               map[string]string
}

func (u pairUpstream) String() string { return string(u.adapter) + "@" + u.host }

var pairUpstreams = []pairUpstream{
	{adapter: adapters.OpenAI, host: "deepseek", provider: "deepseek", model: "deepseek-v4-pro"},
	// The one host that is sent a Responses body untouched although its binding speaks Chat Completions.
	{adapter: adapters.OpenAI, host: "openai", provider: "openai", model: "gpt-6-sol"},
	{adapter: adapters.OpenAIResponses, host: "openai", provider: "openai", model: "gpt-6-sol"},
	{adapter: adapters.Anthropic, host: "anthropic", provider: "anthropic", model: "claude-opus-5-5"},
	{adapter: adapters.VertexAnthropic, host: "google-vertex", provider: "anthropic", model: "claude-opus-5-5", backend: vertexBackend},
	{adapter: adapters.Gemini, host: "google", provider: "google", model: "gemini-3-1-pro-preview"},
	{adapter: adapters.VertexGemini, host: "google-vertex", provider: "google", model: "gemini-3-1-pro-preview", backend: vertexBackend},
}

// pairReply is one upstream answer: dir holds its response.json and stream.sse.
type pairReply struct{ name, dir string }

// pairReplies are the answers of each shape an upstream can be called in, the plain text one first.
var pairReplies = map[adapters.Name][]pairReply{
	adapters.OpenAI: {
		{textReply, sdkRepliesDir + "/openai/chat-text"},
		{"tool_calls", sdkRepliesDir + "/openai/chat-tool-calls"},
		{"cut_off", shapePairsDir + "/replies/openai/cut-off"},
		{"refusal", sdkRepliesDir + "/openai/chat-refusal"},
		{"reasoning", sdkRepliesDir + "/openai/chat-reasoning"},
	},
	adapters.OpenAIResponses: {
		{textReply, sdkRepliesDir + "/openai/responses-text"},
		{"tool_calls", sdkRepliesDir + "/openai/responses-tool-calls"},
		{"cut_off", sdkRepliesDir + "/openai/responses-incomplete"},
		{"refusal", sdkRepliesDir + "/openai/responses-refusal"},
		{"reasoning", sdkRepliesDir + "/openai/responses-reasoning"},
	},
	adapters.Anthropic: {
		{textReply, sdkRepliesDir + "/anthropic/text"},
		{"tool_calls", sdkRepliesDir + "/anthropic/tool-calls"},
		{"cut_off", shapePairsDir + "/replies/anthropic/cut-off"},
		{"refusal", sdkRepliesDir + "/anthropic/refusal"},
		{"reasoning", sdkRepliesDir + "/anthropic/thinking"},
	},
	adapters.Gemini:       geminiPairReplies,
	adapters.VertexGemini: geminiPairReplies,
}

var geminiPairReplies = []pairReply{
	{textReply, sdkRepliesDir + "/gemini/text"},
	{"tool_calls", sdkRepliesDir + "/gemini/tool-call-ids"},
	{"tool_calls_without_ids", sdkRepliesDir + "/gemini/tool-calls"},
	{"cut_off", shapePairsDir + "/replies/gemini/cut-off"},
	{"refusal", sdkRepliesDir + "/gemini/safety"},
	{"reasoning", sdkRepliesDir + "/gemini/thinking"},
}

// Every inbound shape against every upstream shape, buffered and streamed: the body relay sends upstream and the answer the client gets are the recorded ones, byte for byte.
func TestRecordedShapePairs(t *testing.T) {
	inbounds := pairInbounds(t)
	recordedDir := filepath.Join(shapePairsDir, "recorded")
	if *updateRecorded {
		if err := os.MkdirAll(recordedDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	unused := map[string]bool{}
	files, err := filepath.Glob(filepath.Join(recordedDir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		unused[f] = true
	}
	for _, inbound := range inbounds {
		requests := readPairRequests(t, inbound.Name)
		for _, up := range pairUpstreams {
			path := filepath.Join(recordedDir, fmt.Sprintf("%s.%s.txt", inbound.Name, up))
			delete(unused, path)
			t.Run(fmt.Sprintf("%s to %s", inbound.Name, up), func(t *testing.T) {
				got := runPair(t, inbound, up, requests)
				if *updateRecorded {
					writePairRecording(t, path, got)
				}
				comparePair(t, got, readPairRecording(t, path))
			})
		}
	}
	for f := range unused {
		if *updateRecorded {
			if err := os.Remove(f); err != nil {
				t.Error(err)
			}
			continue
		}
		t.Errorf("%s belongs to no pair; run %s", f, recordPairsCmd)
	}
}

// pairInbounds returns the specs a client can speak, failing when one, or a shape a binding can name, takes no part in the comparison.
func pairInbounds(t *testing.T) []*adapter.Spec {
	t.Helper()
	for _, name := range adapters.UpstreamBindingNames() {
		if !slices.ContainsFunc(pairUpstreams, func(u pairUpstream) bool { return u.adapter == name }) {
			t.Errorf("upstream shape %s is compared with no inbound shape; add it to pairUpstreams", name)
		}
	}
	var out []*adapter.Spec
	for _, s := range productionSpecs().Specs() {
		if len(s.InboundPaths) > 0 && !s.BytePass {
			out = append(out, s)
		}
	}
	return out
}

type pairRequest struct {
	Name    string
	Request json.RawMessage
}

func readPairRequests(t *testing.T, inbound adapters.Name) []pairRequest {
	t.Helper()
	path := filepath.Join(shapePairsDir, "requests", string(inbound)+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no requests for inbound shape %s: %v", inbound, err)
	}
	var out []pairRequest
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if !slices.ContainsFunc(out, func(r pairRequest) bool { return r.Name == everyReplyRequest }) {
		t.Fatalf("%s has no request %q", path, everyReplyRequest)
	}
	return out
}

// pairSection is one side of one exchange. meta is what surrounds the body: the path it was sent to, or the status and headers it came with.
type pairSection struct{ name, meta, body string }

// runPair sends requests from inbound to up through the mounted routes and returns both sides of every exchange.
func runPair(t *testing.T, inbound *adapter.Spec, up pairUpstream, requests []pairRequest) []pairSection {
	t.Helper()
	var reply pairReply
	var stream bool
	var sent []pairSection
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = append(sent, pairSection{meta: r.Method + " " + r.URL.RequestURI(), body: string(body)})
		file, contentType := "response.json", "application/json"
		if stream {
			file, contentType = "stream.sse", "text/event-stream"
		}
		b, err := os.ReadFile(filepath.Join(reply.dir, file))
		if err != nil {
			t.Error(err)
		}
		w.Header()["Date"] = nil
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(b)
	}))
	defer srv.Close()

	d, _ := buildModelHopsDeps(t, up.provider, up.model, nil, hopFixture{host: up.host, url: srv.URL, adapter: up.adapter, backend: up.backend})
	useSpecs(&d, productionSpecs())
	d.RequestStreamUsage = true
	d.Pinger = stubPinger{}
	d.RouteMounters = []RouteMounter{MountRegistry(d.Specs)}
	router := chi.NewRouter()
	Mount(router, d)

	recordedReplies := pairReplies[calledShape(inbound, up)]
	if len(recordedReplies) == 0 {
		t.Fatalf("no replies for shape %s; add them to pairReplies", calledShape(inbound, up))
	}
	var out []pairSection
	for _, req := range requests {
		replies := recordedReplies
		if req.Name != everyReplyRequest {
			replies = replies[:1]
		}
		for _, reply = range replies {
			for _, stream = range []bool{false, true} {
				sent = nil
				start := time.Now()
				r := httptest.NewRequest(http.MethodPost, inbound.InboundPaths[0].Path, bytes.NewReader(pairBody(inbound.RequestKeys(), req.Request, up.model, stream)))
				r.Header.Set("Authorization", "Bearer rk-secret")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)

				mode := "buffered"
				if stream {
					mode = "streamed"
				}
				exchange := fmt.Sprintf("request %s, reply %s, %s", req.Name, reply.name, mode)
				if len(sent) > 1 {
					t.Fatalf("%s: relay called the upstream %d times", exchange, len(sent))
				}
				upstream := pairSection{meta: "not called"}
				if len(sent) == 1 {
					upstream = sent[0]
					if w.Code != http.StatusOK {
						t.Errorf("%s: the upstream answered 200, the client got %d: %s", exchange, w.Code, w.Body)
					}
				}
				upstream.name = exchange + ": upstream body"
				out = append(out, upstream, pairSection{
					name: exchange + ": client response",
					meta: responseMeta(w),
					body: maskMadeUpCallIDs(maskRunTime(w.Body.String(), start)),
				})
			}
		}
	}
	return out
}

// calledShape is the shape up is called in, which its replies are written in.
func calledShape(inbound *adapter.Spec, up pairUpstream) adapters.Name {
	b, h := &binding.Binding{Spec: binding.Spec{Adapter: up.adapter}}, &host.Host{Meta: meta.Metadata{Name: up.host}}
	if inbound.IsNativePath != nil && inbound.IsNativePath(b, h) {
		return inbound.Name
	}
	return productionSpec(up.adapter).FamilyName()
}

// pairBody is request with the model and what keys asks a stream with as its first members, and every other byte as written.
func pairBody(keys v1.RequestKeys, request json.RawMessage, model string, stream bool) []byte {
	head := `{"model":` + strconv.Quote(model) + `,`
	if stream {
		on := "true"
		if keys.StreamOn != "" {
			on = strconv.Quote(keys.StreamOn)
		}
		head += strconv.Quote(keys.Stream) + ":" + on + ","
	}
	return append([]byte(head), request[1:]...)
}

func responseMeta(w *httptest.ResponseRecorder) string {
	out := strconv.Itoa(w.Code)
	for _, k := range slices.Sorted(maps.Keys(w.Header())) {
		out += "; " + k + ": " + strings.Join(w.Header()[k], ", ")
	}
	return out
}

// runTimeFields are the parts of a response relay fills from its clock when the upstream sent none.
var runTimeFields = regexp.MustCompile(`("created(?:_at)?":|"gemini-)(\d+)`)

// maskRunTime replaces the times relay read from its clock since start; a time the upstream sent stays.
func maskRunTime(body string, start time.Time) string {
	now := time.Now()
	return runTimeFields.ReplaceAllStringFunc(body, func(field string) string {
		m := runTimeFields.FindStringSubmatch(field)
		n, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			return field
		}
		inSeconds := n >= start.Unix() && n <= now.Unix()
		inNanos := n >= start.UnixNano() && n <= now.UnixNano()
		if inSeconds || inNanos {
			return m[1] + "{now}"
		}
		return field
	})
}

// madeUpCallID is a call id relay made up because the upstream sent none; its suffix is random.
var madeUpCallID = regexp.MustCompile(`(__relay_call_)([A-Z2-7]{8})\b`)

// maskMadeUpCallIDs replaces each random suffix with its number in order of first appearance, so equal ids stay equal.
func maskMadeUpCallIDs(body string) string {
	numbers := map[string]int{}
	return madeUpCallID.ReplaceAllStringFunc(body, func(id string) string {
		m := madeUpCallID.FindStringSubmatch(id)
		if numbers[m[2]] == 0 {
			numbers[m[2]] = len(numbers) + 1
		}
		return fmt.Sprintf("%s{random %d}", m[1], numbers[m[2]])
	})
}

func comparePair(t *testing.T, got, want []pairSection) {
	t.Helper()
	recorded := map[string]pairSection{}
	for _, s := range want {
		recorded[s.name] = s
	}
	for _, g := range got {
		w, ok := recorded[g.name]
		delete(recorded, g.name)
		if !ok {
			t.Errorf("%s: not recorded; run %s", g.name, recordPairsCmd)
			continue
		}
		if g.meta != w.meta {
			t.Errorf("%s: got %q, recorded %q", g.name, g.meta, w.meta)
		}
		if g.body != w.body {
			t.Errorf("%s (-recorded +got):\n%s", g.name, cmp.Diff(w.body, g.body))
		}
	}
	for name := range recorded {
		t.Errorf("%s: recorded but not compared; run %s", name, recordPairsCmd)
	}
}

// A recording is text, so a change shows in it line by line: each section is a line with sectionMark and its name, a line with its meta, and the body followed by one newline.
const sectionMark = "=== "

func writePairRecording(t *testing.T, path string, sections []pairSection) {
	t.Helper()
	var b strings.Builder
	for _, s := range sections {
		if strings.Contains("\n"+s.body, "\n"+sectionMark) {
			t.Fatalf("%s: the body has a line starting with %q", s.name, sectionMark)
		}
		fmt.Fprintf(&b, "%s%s\n%s\n%s\n", sectionMark, s.name, s.meta, s.body)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readPairRecording(t *testing.T, path string) []pairSection {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v; run %s", err, recordPairsCmd)
	}
	var out []pairSection
	for section := range strings.SplitSeq(strings.TrimSuffix("\n"+string(raw), "\n"), "\n"+sectionMark) {
		if section == "" {
			continue
		}
		name, rest, _ := strings.Cut(section, "\n")
		about, body, _ := strings.Cut(rest, "\n")
		out = append(out, pairSection{name: name, meta: about, body: body})
	}
	return out
}
