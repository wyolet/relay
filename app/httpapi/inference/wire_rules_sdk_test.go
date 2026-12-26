package inference

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/sdk/catalog"
	"github.com/wyolet/relay/sdk/client"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
)

const recordedDir = "../../../sdk/wirerules/testdata/"

type recordedHistory struct {
	Name    string
	Request json.RawMessage
}

// For every binding of the pinned catalog, a canonical request dispatched through relay reaches the upstream with the body an SDK client built from the catalog sends it; a history the shape refuses, both refuse.
func TestDispatch_SendsTheBodyOfTheSDKClient(t *testing.T) {
	raw, err := os.ReadFile(recordedDir + "histories.json")
	if err != nil {
		t.Fatal(err)
	}
	var histories []recordedHistory
	if err := json.Unmarshal(raw, &histories); err != nil {
		t.Fatal(err)
	}
	rows, err := os.ReadFile(recordedDir + "pinned.tsv")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rows)), "\n")
	if len(lines) < 2 {
		t.Fatal("pinned.tsv has no header")
	}
	columns, bindings := strings.Split(lines[1], "\t"), lines[2:]
	if len(bindings) == 0 || len(histories) == 0 {
		t.Fatalf("%d bindings and %d histories recorded", len(bindings), len(histories))
	}

	var relaySent string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		relaySent = string(body)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(upstream.Close)

	for _, row := range bindings {
		values := strings.Split(row, "\t")
		column := func(name string) string {
			i := slices.Index(columns, name)
			if i < 0 || len(values) != len(columns) {
				t.Fatalf("no column %s in %q", name, row)
			}
			return values[i]
		}
		hostName, baseURL, provider := column("host"), column("base_url"), column("provider")
		model, upstreamModel, shape := column("model"), column("upstream"), adapters.Name(column("shape"))
		t.Run(model+"@"+hostName+" as "+upstreamModel, func(t *testing.T) {
			d, pr := buildModelHopsDeps(t, provider, model, nil, hopFixture{host: hostName, url: upstream.URL, adapter: shape, upstreamName: upstreamModel})
			useSpecs(&d, specsAtAddress(shape, baseURL))
			sdk := newSDKBodies(t, hostName, baseURL, catalog.Binding{Name: upstreamModel, MetadataName: model, Adapter: string(shape), Providers: strings.Split(provider, ",")})

			for _, h := range histories {
				relaySent = ""
				w := dispatch(d, pr, DispatchInput{Inbound: adapters.Canonical, Body: h.Request, ModelName: model})
				want := sdk.body(t, h.Request)
				if relaySent != want {
					t.Errorf("history %s: relay answered %d %s\n relay sent %s\n SDK sent   %s", h.Name, w.Code, w.Body, relaySent, want)
				}
			}
		})
	}
}

// specsAtAddress is the production registry for a host reached at a test server: shape's wire rules are looked up as if it were at baseURL.
func specsAtAddress(shape adapters.Name, baseURL string) *adapter.Registry {
	spec := *productionSpec(shape)
	if rules := spec.WireRules; rules != nil {
		spec.WireRules = func(t polyfill.Target) v1.WireRules {
			t.BaseURL = baseURL
			return rules(t)
		}
	}
	return adapter.NewRegistry(&spec, productionSpec(adapters.Canonical))
}

var errBodyKept = errors.New("body kept, not sent")

// sdkBodies is the http.RoundTripper of its client: it keeps each body and sends nothing.
type sdkBodies struct {
	client *client.Client
	sent   string
}

func newSDKBodies(t *testing.T, hostName, baseURL string, b catalog.Binding) *sdkBodies {
	t.Helper()
	cat, err := catalog.Index(&catalog.Catalog{Hosts: []catalog.Host{{
		Name: hostName, BaseURL: cmp.Or(baseURL, "http://self-hosted.example:11434"), Models: []catalog.Binding{b},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	s := &sdkBodies{}
	s.client, err = client.ForFrom(cat, b.MetadataName+"@"+hostName, "sk", client.WithClient(client.WithHTTPClient(&http.Client{Transport: s})))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *sdkBodies) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	s.sent = string(body)
	return nil, errBodyKept
}

// body returns what the client sends for the canonical request raw, "" when it refuses it, and checks that sending left the request as it was.
func (s *sdkBodies) body(t *testing.T, raw []byte) string {
	t.Helper()
	req, err := v1.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	s.sent = ""
	if _, err := s.client.Generate(context.Background(), req); !errors.Is(err, errBodyKept) && !errors.Is(err, v1.ErrUnsupportedRequest) {
		t.Fatalf("Generate: %v", err)
	}
	after, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, after) {
		t.Errorf("Generate changed the request\n from %s\n to   %s", before, after)
	}
	return s.sent
}
