package inference

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/wyolet/relay/pkg/adapters"
)

var chatToolCallID = regexp.MustCompile(`"id":"(get_weather[^"]*)"`)

// The upstream sends no call ids: the ones relay makes up differ between two turns that call the same tool, and come back upstream as no id at all, as do those of histories stored by earlier versions.
func TestMadeUpCallIDs(t *testing.T) {
	const calls = sdkRepliesDir + "/gemini/tool-calls"
	for _, mode := range []struct{ name, file, contentType, member string }{
		{"buffered", "response.json", "application/json", ""},
		{"streamed", "stream.sse", "text/event-stream", `,"stream":true`},
	} {
		t.Run(mode.name, func(t *testing.T) {
			reply, err := os.ReadFile(filepath.Join(calls, mode.file))
			if err != nil {
				t.Fatal(err)
			}
			var sent string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				sent = string(body)
				w.Header().Set("Content-Type", mode.contentType)
				_, _ = w.Write(reply)
			}))
			defer srv.Close()
			d, _ := buildModelHopsDeps(t, "google", "gemini-2.5-flash", nil, hopFixture{host: "google", url: srv.URL, adapter: adapters.Gemini})
			useSpecs(&d, productionSpecs())
			d.Pinger = stubPinger{}
			d.RouteMounters = []RouteMounter{MountRegistry(d.Specs)}
			router := chi.NewRouter()
			Mount(router, d)

			history := `{"role":"user","content":"Weather?"}` + chatToolRound("get_weather__relay_call_0")
			var ids []string
			for range 3 {
				r := httptest.NewRequest(http.MethodPost, "/openai/v1/chat/completions", strings.NewReader(`{"model":"gemini-2.5-flash"`+mode.member+`,"messages":[`+history+`]}`))
				r.Header.Set("Authorization", "Bearer rk-secret")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					t.Fatalf("status %d: %s", w.Code, w.Body)
				}
				for _, m := range chatToolCallID.FindAllStringSubmatch(w.Body.String(), -1) {
					ids = append(ids, m[1])
					history += chatToolRound(m[1])
				}
			}

			if len(ids) != 6 {
				t.Fatalf("call ids %q, want two from each of three responses", ids)
			}
			if distinct := slices.Compact(slices.Sorted(slices.Values(ids))); len(distinct) != len(ids) {
				t.Errorf("call ids repeat: %q", ids)
			}
			if n := strings.Count(sent, `"name":"get_weather"`); n != 10 {
				t.Errorf("%d calls and results name the tool in the last upstream body, want 10: %s", n, sent)
			}
			if strings.Contains(sent, `"id"`) || strings.Contains(sent, "__relay_call_") {
				t.Errorf("a made-up id reached the upstream: %s", sent)
			}
		})
	}
}

// chatToolRound is a call of get_weather and its result, as Chat Completions messages that follow another.
func chatToolRound(callID string) string {
	return `,{"role":"assistant","content":null,"tool_calls":[{"id":"` + callID + `","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},` +
		`{"role":"tool","tool_call_id":"` + callID + `","content":"{\"sky\":\"clear\"}"}`
}
