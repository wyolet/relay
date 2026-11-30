package client

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/wyolet/relay/sdk/catalog"
)

// Target is a fully-resolved, self-consistent upstream call config.
//
// binding (and therefore the pricing behind Cost) reflects the catalog entry
// the ref resolved to. Overrides (WithBaseURL/WithAdapterName) change where and
// how the call is made but keep that pricing — fine for a same-price proxy,
// potentially stale if pointed at a genuinely different upstream.
type Target struct {
	baseURL    string
	hostPath   *string // catalog host path; nil = adapter default, set = verbatim ("" appends nothing)
	adapter    Adapter
	upstream   string
	binding    catalog.Binding
	host       string // catalog host slug; reported to telemetry so relay prices at that host
	clientOpts []Option
}

func targetFromBinding(b catalog.Binding, h catalog.Host) (Target, error) {
	a, ok := AdapterByName(b.Adapter)
	if !ok {
		return Target{}, fmt.Errorf("relay client: unknown adapter %q", b.Adapter)
	}
	hostPath := h.PathFor(b.Adapter)
	return Target{
		baseURL:  strings.TrimRight(h.BaseURL, "/"),
		hostPath: hostPath,
		adapter:  a,
		upstream: b.Name,
		binding:  b,
		host:     h.Name,
	}, nil
}

// withBaseURL drops the host path: it describes the catalog host's layout, which another server need not share.
func (t Target) withBaseURL(url string) Target {
	t.baseURL = strings.TrimRight(url, "/")
	t.hostPath = nil
	return t
}

func (t Target) withAdapterName(name string) (Target, error) {
	a, ok := AdapterByName(name)
	if !ok {
		return Target{}, fmt.Errorf("relay client: unknown adapter %q", name)
	}
	t.adapter = a
	return t, nil
}

func (t Target) withUpstreamModel(name string) Target {
	t.upstream = name
	return t
}

func (t Target) client(apiKey string, opts ...Option) *Client {
	c := &Client{
		baseURL:   t.baseURL,
		apiKey:    apiKey,
		http:      http.DefaultClient,
		transport: httpTransport{},
		target:    t,
	}
	t.adapter.apply(c)
	if t.hostPath != nil {
		c.path = *t.hostPath
		c.pathFn = nil
	}
	c.wireRules = chatCompletionsWireRules(c.translator, t.host, t.baseURL)
	for _, o := range t.clientOpts {
		o(c)
	}
	for _, o := range opts {
		o(c)
	}
	return c
}
