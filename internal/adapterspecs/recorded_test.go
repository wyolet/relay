package adapterspecs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/polyfill"
	relayv1 "github.com/wyolet/relay/sdk/v1"
)

const recordedDir = "../../sdk/wirerules/testdata"

// The specs give every binding recorded in sdk/wirerules the bodies the SDK client sends, for the host named as in the catalog and for one the operator named differently.
func TestRecordedBodies(t *testing.T) {
	reg := adapter.NewRegistry(Specs()...)
	histories := recordedHistories(t)
	bodies := map[string]map[string]string{}
	for _, file := range []string{"pinned.tsv", "embedded.tsv"} {
		rows := recordedLines(t, file)[2:]
		if len(rows) == 0 {
			t.Fatalf("%s has no bindings", file)
		}
		for _, row := range rows {
			f := strings.Split(row, "\t")
			hostName, baseURL, provider, model, upstream, shape := f[0], f[1], f[2], f[3], f[4], f[5]
			for name, bodyFile := range map[string]string{hostName: f[8], "operator-host": f[11]} {
				if bodies[bodyFile] == nil {
					bodies[bodyFile] = recordedBodyFile(t, bodyFile)
				}
				target := polyfill.Target{Providers: strings.Split(provider, ","), Model: model, UpstreamModel: upstream, Host: name, BaseURL: baseURL}
				for history, req := range histories {
					want, ok := bodies[bodyFile][history]
					if !ok {
						t.Fatalf("%s.tsv has no history %s", bodyFile, history)
					}
					if got := specBody(t, reg.Spec(adapters.Name(shape)), target, *req); got != want {
						t.Errorf("%s@%s sent as %q in the %s shape, host named %q, history %s:\n got  %s\n want %s", model, hostName, upstream, shape, name, history, got, want)
					}
				}
			}
		}
	}
}

// A host's Chat Completions rules leave its other shapes as they were: every history goes out in Messages to deepseek and in Gemini's shape to google as recorded for a host without rules.
func TestRecordedBodies_OtherShapesOfAListedHost(t *testing.T) {
	reg := adapter.NewRegistry(Specs()...)
	histories := recordedHistories(t)
	for _, tc := range []struct {
		shape  adapters.Name
		target polyfill.Target
	}{
		{adapters.Anthropic, polyfill.Target{Host: "deepseek", BaseURL: "https://api.deepseek.com/anthropic", UpstreamModel: "deepseek-flash"}},
		{adapters.Gemini, polyfill.Target{Host: "google", BaseURL: "https://generativelanguage.googleapis.com", UpstreamModel: "gemini-3.6-flash"}},
	} {
		want := recordedBodyFile(t, string(tc.shape))
		for history, req := range histories {
			if got := specBody(t, reg.Spec(tc.shape), tc.target, *req); got != want[history] {
				t.Errorf("%s in the %s shape, history %s:\n got  %s\n want %s", tc.target.Host, tc.shape, history, got, want[history])
			}
		}
	}
}

// specBody serializes req for target, written the way the recording writes it.
func specBody(t *testing.T, s *adapter.Spec, target polyfill.Target, req relayv1.Request) string {
	t.Helper()
	upstream := target.UpstreamModel
	req.Model = relayv1.ModelRefs{upstream}
	var rules relayv1.WireRules
	if s.WireRules != nil {
		rules = s.WireRules(target)
	}
	var body []byte
	var err error
	if rs, ok := s.Translator.(relayv1.WireRulesSerializer); ok {
		body, err = rs.SerializeRequestWithRules(&req, rules)
	} else {
		body, err = s.Translator.SerializeRequest(&req)
	}
	if err != nil {
		return "error: relay client: serialize request: " + err.Error()
	}
	quoted, err := json.Marshal(upstream)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(body), `"model":`+string(quoted), `"model":"{model}"`, 1)
}

func recordedHistories(t *testing.T) map[string]*relayv1.Request {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(recordedDir, "histories.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		Name    string          `json:"name"`
		Request json.RawMessage `json:"request"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]*relayv1.Request, len(entries))
	for _, e := range entries {
		req, err := relayv1.Parse(e.Request)
		if err != nil {
			t.Fatalf("%s: %v", e.Name, err)
		}
		out[e.Name] = req
	}
	return out
}

func recordedBodyFile(t *testing.T, name string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range recordedLines(t, filepath.Join("bodies", name+".tsv")) {
		history, body, _ := strings.Cut(line, "\t")
		out[history] = body
	}
	return out
}

func recordedLines(t *testing.T, file string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(recordedDir, file))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}
