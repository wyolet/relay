package wirerules_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/wyolet/relay/sdk/catalog"
	"github.com/wyolet/relay/sdk/client"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

var (
	update        = flag.Bool("update", false, "record the wire rules and bodies under testdata/ from the current code")
	pinnedCatalog = flag.String("pinned-catalog", "", "with -update: catalog JSON (cmd/catalog-embed) of the pinned release, replacing the bindings of testdata/pinned.tsv")
)

const (
	pinnedFile    = "testdata/pinned.tsv"
	embeddedFile  = "testdata/embedded.tsv"
	historiesFile = "testdata/histories.json"
	bodiesDir     = "testdata/bodies"

	recordCommand = "make wire-bodies"

	// unsetBaseURL stands in for the address of a host whose catalog entry leaves it to the operator.
	unsetBaseURL = "http://self-hosted.example:11434"
	// modelPlaceholder stands for the upstream model name in a recorded body, so bindings that differ only in it share the body.
	modelPlaceholder = `"model":"{model}"`
	noRules          = "-"
)

// clientsByURL holds the constructor of a client that knows only an address, per wire shape.
var clientsByURL = map[string]func(baseURL, apiKey string, opts ...client.Option) *client.Client{
	"openai":           client.OpenAI,
	"openai_responses": client.OpenAIResponses,
	"anthropic":        client.Anthropic,
	"gemini":           client.Gemini,
}

// binding is one model on one host, under one of the names it is sent as.
type binding struct {
	host, baseURL, provider, model, upstream, shape string
}

func (b binding) String() string {
	return fmt.Sprintf("%s/%s@%s sent as %q in the %s shape", b.provider, b.model, b.host, b.upstream, b.shape)
}

// answer is what the code gives for a binding looked up one way. The rules are recorded for both shapes that have any; bodies names the file under bodiesDir with the bodies in the binding's own shape.
type answer struct {
	chatRules, messagesRules, bodies string
}

type record struct {
	binding
	byName, byURL answer
}

type recording struct {
	version string
	records []record
}

const columns = "host\tbase_url\tprovider\tmodel\tupstream\tshape\tname:chat_rules\tname:messages_rules\tname:bodies\turl:chat_rules\turl:messages_rules\turl:bodies"

// Every binding of the pinned catalog release and of the embedded catalog gets the wire rules and the request bodies recorded for it, looked up by its catalog names and by its address and upstream name alone.
func TestRecordedBindings(t *testing.T) {
	histories := loadHistories(t)
	embedded, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		pinned := readRecording(t, pinnedFile)
		if *pinnedCatalog != "" {
			cat, err := catalog.LoadFile(*pinnedCatalog)
			if err != nil {
				t.Fatal(err)
			}
			pinned = recording{version: cat.Catalog.Version, records: bindingsOf(cat.Catalog)}
		}
		writeRecordings(t, histories, map[string]recording{
			pinnedFile:   pinned,
			embeddedFile: {version: embedded.Catalog.Version, records: bindingsOf(embedded.Catalog)},
		})
	}

	bodies := readBodies(t)
	pinned, recorded := readRecording(t, pinnedFile), readRecording(t, embeddedFile)
	checkSameBindings(t, bindingsOf(embedded.Catalog), recorded.records)
	checkBodyFiles(t, histories, bodies, slices.Concat(pinned.records, recorded.records))

	for name, rec := range map[string]recording{"pinned": pinned, "embedded": recorded} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, r := range rec.records {
				compare(t, r.binding, "catalog name", r.byName, rulesOf(nameTarget(r.binding)), nameClient(t, r.binding), histories, bodies)
				compare(t, r.binding, "base URL", r.byURL, rulesOf(urlTarget(r.binding)), urlClient(t, r.binding), histories, bodies)
			}
			t.Logf("compared %d bindings of catalog %s, %d histories each", len(rec.records), rec.version, len(histories))
		})
	}
}

// A host's Chat Completions rules leave its other shapes alone: deepseek is sent every history in Messages as a host without rules is.
func TestRecordedBodies_MessagesToAChatCompletionsHost(t *testing.T) {
	b := binding{host: "deepseek", baseURL: "https://api.deepseek.com/anthropic", provider: "deepseek", model: "deepseek-flash", upstream: "deepseek-flash", shape: "anthropic"}
	want := answer{chatRules: "reasoning_content+empty_reasoning", messagesRules: noRules, bodies: "anthropic"}
	compare(t, b, "catalog name", want, rulesOf(nameTarget(b)), nameClient(t, b), loadHistories(t), readBodies(t))
}

// The recorded bindings are those of the release versions.env pins.
func TestRecordedPinnedVersion(t *testing.T) {
	env, err := os.ReadFile("../../versions.env")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("versions.env is not part of the sdk module")
	}
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^CATALOG_VERSION=(\S+)$`).FindSubmatch(env)
	if m == nil {
		t.Fatal("versions.env has no CATALOG_VERSION")
	}
	if got, want := readRecording(t, pinnedFile).version, string(m[1]); got != want {
		t.Errorf("%s holds the bindings of catalog %s, versions.env pins %s; run %s", pinnedFile, got, want, recordCommand)
	}
}

func compare(t *testing.T, b binding, lookup string, want answer, got answer, c *sender, histories []history, bodies map[string]map[string]string) {
	t.Helper()
	if got.chatRules != want.chatRules {
		t.Errorf("%s, by %s: Chat Completions rules %s, recorded %s", b, lookup, got.chatRules, want.chatRules)
	}
	if got.messagesRules != want.messagesRules {
		t.Errorf("%s, by %s: Messages rules %s, recorded %s", b, lookup, got.messagesRules, want.messagesRules)
	}
	sent := c.send(histories, b.upstream)
	for _, h := range histories {
		if w := bodies[want.bodies][h.name]; sent[h.name] != w {
			t.Errorf("%s, by %s, history %s:\n got  %s\n want %s", b, lookup, h.name, sent[h.name], w)
		}
	}
}

// bindingsOf lists every binding of cat, plus one per declared alias, which goes upstream as the caller wrote it.
func bindingsOf(cat *catalog.Catalog) []record {
	var out []record
	for _, h := range cat.Hosts {
		for _, m := range h.Models {
			names := []string{m.Name}
			for _, a := range m.Aliases {
				names = append(names, strings.Replace(a, "*", "any", 1))
			}
			for _, upstream := range names {
				out = append(out, record{binding: binding{
					host: h.Name, baseURL: h.BaseURL, provider: strings.Join(m.Providers, ","), model: m.MetadataName, upstream: upstream, shape: m.Adapter,
				}})
			}
		}
	}
	return out
}

func checkSameBindings(t *testing.T, want, got []record) {
	t.Helper()
	recorded := map[binding]int{}
	for _, r := range got {
		recorded[r.binding]++
	}
	for _, r := range want {
		if recorded[r.binding] == 0 {
			t.Errorf("%s is in the embedded catalog but not recorded; run %s", r.binding, recordCommand)
		}
		recorded[r.binding]--
	}
	for b, n := range recorded {
		if n > 0 {
			t.Errorf("%s is recorded but not in the embedded catalog; run %s", b, recordCommand)
		}
	}
}

// checkBodyFiles fails on a body file no binding uses and on one that does not hold exactly the histories.
func checkBodyFiles(t *testing.T, histories []history, bodies map[string]map[string]string, records []record) {
	t.Helper()
	used := map[string]bool{}
	for _, r := range records {
		used[r.byName.bodies], used[r.byURL.bodies] = true, true
	}
	for name, byHistory := range bodies {
		if !used[name] {
			t.Errorf("%s/%s.tsv is used by no binding", bodiesDir, name)
		}
		if len(byHistory) != len(histories) {
			t.Errorf("%s/%s.tsv holds %d histories, want %d", bodiesDir, name, len(byHistory), len(histories))
		}
	}
	for name := range used {
		if _, ok := bodies[name]; !ok {
			t.Errorf("no recorded bodies %s/%s.tsv", bodiesDir, name)
		}
	}
}

func nameTarget(b binding) polyfill.Target {
	return polyfill.Target{Providers: strings.Split(b.provider, ","), Model: b.model, UpstreamModel: b.upstream, Host: b.host, BaseURL: b.baseURL}
}

func urlTarget(b binding) polyfill.Target {
	return polyfill.Target{UpstreamModel: b.upstream, BaseURL: b.baseURL}
}

func rulesOf(t polyfill.Target) answer {
	return answer{chatRules: chatRules(t), messagesRules: messagesRules(t)}
}

// chatRules writes what the lists say for t in Chat Completions, in the order the recording has; a version that is how the shape is defined is left out.
func chatRules(t polyfill.Target) string {
	var out []string
	switch v := polyfill.ReasoningField.Version(polyfill.ChatCompletions, t); v {
	case polyfill.ReasoningNone:
	case polyfill.ReasoningContentAlways:
		out = append(out, "reasoning_content+empty_reasoning")
	default:
		out = append(out, string(v))
	}
	if polyfill.SystemMessage.Version(polyfill.ChatCompletions, t) == polyfill.SystemAsUser {
		out = append(out, "system_as_user")
	}
	if polyfill.UserTurn.Version(polyfill.ChatCompletions, t) == polyfill.UserTurnAdded {
		out = append(out, "user_turn")
	}
	if rule := cacheRule(polyfill.ChatCompletions, t); rule != noRules {
		out = append(out, rule)
	}
	return cmp.Or(strings.Join(out, "+"), noRules)
}

// responsesRules is chatRules for Responses.
func responsesRules(t polyfill.Target) string {
	var out []string
	if rule := cacheRule(polyfill.Responses, t); rule != noRules {
		out = append(out, rule)
	}
	if polyfill.SystemPrompt.Version(polyfill.Responses, t) == polyfill.SystemPromptFirstMessage {
		out = append(out, "instructions_as_message")
	}
	return cmp.Or(strings.Join(out, "+"), noRules)
}

// cacheRule names the setting a cache lifetime goes to t in.
func cacheRule(shape polyfill.Shape, t polyfill.Target) string {
	switch polyfill.CacheLifetime.Version(shape, t) {
	case polyfill.CacheRetention24h:
		return "cache_24h"
	case polyfill.CacheOptions:
		return "cache_options"
	}
	return noRules
}

// messagesRules is chatRules for Messages, where only a system message in place differs from how the shape is defined.
func messagesRules(t polyfill.Target) string {
	if polyfill.SystemMessage.Version(polyfill.Messages, t) == polyfill.SystemInPlace {
		return "system_in_place"
	}
	return noRules
}

// nameClient builds the client a caller gets for b from a catalog.
func nameClient(t *testing.T, b binding) *sender {
	t.Helper()
	cat, err := catalog.Index(&catalog.Catalog{Hosts: []catalog.Host{{
		Name: b.host, BaseURL: cmp.Or(b.baseURL, unsetBaseURL),
		Models: []catalog.Binding{{Name: b.upstream, MetadataName: b.model, Adapter: b.shape, Providers: strings.Split(b.provider, ",")}},
	}}})
	if err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	s := &sender{}
	s.client, err = client.ForFrom(cat, b.model+"@"+b.host, "sk", client.WithClient(client.WithHTTPClient(&http.Client{Transport: s})))
	if err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return s
}

// urlClient builds the client a caller gets for b's address without a catalog.
func urlClient(t *testing.T, b binding) *sender {
	t.Helper()
	build, ok := clientsByURL[b.shape]
	if !ok {
		t.Fatalf("%s: the comparison has no client for this shape", b)
	}
	s := &sender{}
	s.client = build(cmp.Or(b.baseURL, unsetBaseURL), "sk", client.WithHTTPClient(&http.Client{Transport: s}))
	return s
}

var errNotSent = errors.New("kept, not sent")

// sender is the http.RoundTripper of its client: it keeps the body of a request and sends nothing.
type sender struct {
	client *client.Client
	body   []byte
}

func (s *sender) RoundTrip(r *http.Request) (*http.Response, error) {
	var err error
	if s.body, err = io.ReadAll(r.Body); err != nil {
		return nil, err
	}
	return nil, errNotSent
}

// send returns the body of each history for model, with modelPlaceholder in place of its name, or the error for a history the shape refuses.
func (s *sender) send(histories []history, model string) map[string]string {
	quoted, _ := json.Marshal(model)
	named := `"model":` + string(quoted)
	out := make(map[string]string, len(histories))
	for _, h := range histories {
		req := *h.request
		req.Model = v1.ModelRefs{model}
		s.body = nil
		if _, err := s.client.Generate(context.Background(), &req); !errors.Is(err, errNotSent) {
			out[h.name] = fmt.Sprintf("error: %v", err)
			continue
		}
		out[h.name] = strings.Replace(string(s.body), named, modelPlaceholder, 1)
	}
	return out
}

type history struct {
	name    string
	request *v1.Request
}

func loadHistories(t *testing.T) []history {
	t.Helper()
	raw, err := os.ReadFile(historiesFile)
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		Name    string          `json:"name"`
		Request json.RawMessage `json:"request"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("%s: %v", historiesFile, err)
	}
	var out []history
	for _, e := range entries {
		req, err := v1.Parse(e.Request)
		if err != nil {
			t.Fatalf("%s: %s: %v", historiesFile, e.Name, err)
		}
		out = append(out, history{name: e.Name, request: req})
	}
	return out
}

func readRecording(t *testing.T, path string) recording {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v; run %s", err, recordCommand)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	var out recording
	var count int
	if _, err := fmt.Sscanf(lines[0], "# catalog %s bindings %d", &out.version, &count); err != nil || len(lines) < 2 || lines[1] != columns {
		t.Fatalf("%s: unexpected header; run %s", path, recordCommand)
	}
	for i, line := range lines[2:] {
		f := strings.Split(line, "\t")
		if len(f) != strings.Count(columns, "\t")+1 {
			t.Fatalf("%s:%d: %d columns", path, i+3, len(f))
		}
		out.records = append(out.records, record{
			binding: binding{host: f[0], baseURL: f[1], provider: f[2], model: f[3], upstream: f[4], shape: f[5]},
			byName:  answer{chatRules: f[6], messagesRules: f[7], bodies: f[8]},
			byURL:   answer{chatRules: f[9], messagesRules: f[10], bodies: f[11]},
		})
	}
	if len(out.records) != count {
		t.Fatalf("%s: %d bindings, its header says %d; run %s", path, len(out.records), count, recordCommand)
	}
	return out
}

func writeRecording(t *testing.T, path string, rec recording) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "# catalog %s bindings %d\n%s\n", rec.version, len(rec.records), columns)
	for _, r := range rec.records {
		fmt.Fprintln(&b, strings.Join([]string{
			r.host, r.baseURL, r.provider, r.model, r.upstream, r.shape,
			r.byName.chatRules, r.byName.messagesRules, r.byName.bodies,
			r.byURL.chatRules, r.byURL.messagesRules, r.byURL.bodies,
		}, "\t"))
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeRecordings records the answers of the current code for the bindings of each file, and the bodies they name.
func writeRecordings(t *testing.T, histories []history, recordings map[string]recording) {
	t.Helper()
	type use struct {
		into *answer
		text string
	}
	uses := map[string][]use{}
	add := func(shape string, into *answer, target polyfill.Target, s *sender, upstream string) {
		got, rules := rulesOf(target), noRules
		switch shape {
		case "openai":
			rules = got.chatRules
		case "openai_responses":
			rules = responsesRules(target)
		case "anthropic":
			rules = got.messagesRules
		}
		name := shape
		if rules != noRules {
			name += "." + rules
		}
		sent := s.send(histories, upstream)
		var text strings.Builder
		for _, h := range histories {
			fmt.Fprintf(&text, "%s\t%s\n", h.name, sent[h.name])
		}
		*into = got
		uses[name] = append(uses[name], use{into: into, text: text.String()})
	}
	for _, rec := range recordings {
		for i := range rec.records {
			r := &rec.records[i]
			add(r.shape, &r.byName, nameTarget(r.binding), nameClient(t, r.binding), r.upstream)
			add(r.shape, &r.byURL, urlTarget(r.binding), urlClient(t, r.binding), r.upstream)
		}
	}

	if err := os.RemoveAll(bodiesDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bodiesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Bodies are named after the shape and its rules. Where bindings with the same rules send different bodies, the most common ones keep that name, so a change to a few models leaves the lines of the others alone.
	for name, group := range uses {
		count := map[string]int{}
		for _, u := range group {
			count[u.text]++
		}
		texts := slices.SortedFunc(maps.Keys(count), func(a, b string) int {
			return cmp.Or(cmp.Compare(count[b], count[a]), strings.Compare(a, b))
		})
		file := map[string]string{}
		for i, text := range texts {
			file[text] = name
			if i > 0 {
				file[text] = fmt.Sprintf("%s.%x", name, sha256.Sum256([]byte(text)))[:len(name)+9]
			}
			if err := os.WriteFile(filepath.Join(bodiesDir, file[text]+".tsv"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, u := range group {
			u.into.bodies = file[u.text]
		}
	}
	for path, rec := range recordings {
		writeRecording(t, path, rec)
	}
}

// readBodies reads the recorded bodies by file name and history.
func readBodies(t *testing.T) map[string]map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(bodiesDir, "*.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]string{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		byHistory := map[string]string{}
		for line := range strings.Lines(string(raw)) {
			name, body, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
			byHistory[name] = body
		}
		out[strings.TrimSuffix(filepath.Base(path), ".tsv")] = byHistory
	}
	return out
}
