// Package polyfill says which adaptation a request needs for the model and host it is sent to. A polyfill is one adaptation: its named versions, a default, the wire shapes it is written for, and a list of model references that get another version than the default. Relay's server and the SDK client look versions up here, so a call made through relay and one made straight to the upstream send the same bytes.
//
// A polyfill can be offered as a choice: a request may then ask for one of its versions by name, see Choose.
//
// A lookup only names a version and needs neither a serializer nor a parsed request. A version that is the same for every vendor is applied here, canonical in and canonical out (AsyncToolsFallback); any other form belongs to the vendor's adapter.
package polyfill

import (
	"fmt"
	"slices"

	"github.com/wyolet/relay/sdk/modelref"
	"github.com/wyolet/relay/sdk/slug"
)

// Shape is a wire shape a polyfill can be written for.
type Shape string

const (
	ChatCompletions Shape = "chat_completions"
	Responses       Shape = "responses"
	Messages        Shape = "messages"
	Gemini          Shape = "gemini"
)

// Version names one form of a polyfill.
type Version string

// Auto is what a request asks for to follow the list, the same as asking for nothing. No polyfill has a version of this name.
const Auto Version = "auto"

// Target is what is known of where a request goes. Every field is optional.
type Target struct {
	// Providers and Model are the catalog's names for the model: its provider slugs and the name of its snapshot.
	Providers []string
	Model     string
	// UpstreamModel is the model name sent to the host.
	UpstreamModel string
	// Host is the catalog name of the host, BaseURL its address.
	Host    string
	BaseURL string
}

// Polyfill is one adaptation and the list that chooses its version.
type Polyfill struct {
	name     string
	shapes   []Shape
	versions []Version
	def      Version
	offered  bool
	entries  []entry
}

type definition struct {
	name     string
	shapes   []Shape
	versions []Version
	def      Version
	// offered lets a request ask for a version, see Choose.
	offered bool
	list    []listed
}

// listed gives the targets ref names a version. The model of ref may end in "*".
type listed struct {
	ref     string
	version Version
}

type entry struct {
	ref     modelref.Ref
	prefix  string // the model before its "*", empty when ref names no prefix
	rank    int
	version Version
}

// define parses and checks a polyfill's list. It fails on an entry that does not parse, on a version the polyfill does not have, on a version no request could ask for by name, and on two entries that rank equal and can match the same model.
func define(d definition) (*Polyfill, error) {
	if !slices.Contains(d.versions, d.def) {
		return nil, fmt.Errorf("polyfill %s: default %q is not one of its versions %q", d.name, d.def, d.versions)
	}
	if slices.Contains(d.versions, "") || slices.Contains(d.versions, Auto) {
		return nil, fmt.Errorf("polyfill %s: versions %q: an empty name and %q mean the list's answer", d.name, d.versions, Auto)
	}
	p := &Polyfill{name: d.name, shapes: d.shapes, versions: d.versions, def: d.def, offered: d.offered}
	for _, l := range d.list {
		if !slices.Contains(d.versions, l.version) {
			return nil, fmt.Errorf("polyfill %s: entry %q: version %q is not one of %q", d.name, l.ref, l.version, d.versions)
		}
		ref, err := modelref.Parse(l.ref, modelref.AllowModelPrefix)
		if err != nil {
			return nil, fmt.Errorf("polyfill %s: %w", d.name, err)
		}
		for _, e := range p.entries {
			if ambiguous(e.ref, ref) {
				return nil, fmt.Errorf("polyfill %s: entries %q and %q rank equal and can match the same model", d.name, e.ref.Raw, l.ref)
			}
		}
		prefix, _ := ref.ModelPrefix()
		p.entries = append(p.entries, entry{ref: ref, prefix: prefix, rank: modelref.Specificity(ref), version: l.version})
	}
	return p, nil
}

func mustDefine(d definition) *Polyfill {
	p, err := define(d)
	if err != nil {
		panic(err)
	}
	return p
}

// ambiguous reports whether only the order of a and b could decide between them. The provider of a ref that names a model does not tell it apart: a match by upstream name ignores it.
func ambiguous(a, b modelref.Ref) bool {
	if modelref.Specificity(a) != modelref.Specificity(b) {
		return false
	}
	if !a.ModelWildcard {
		a.Provider = b.Provider
	}
	return modelref.Overlap(a, b)
}

// Version returns the version for a request in shape to t: the one of the most specific entry (modelref.Specificity) that matches, else the default, which is also the answer for a shape the polyfill is not written for.
//
// An entry matches by the catalog's names (provider, model, host) or by the upstream model name in slug form, which has no provider: then the provider of an entry naming a model is ignored and an entry naming only a provider does not match. At equal rank the catalog's names win over the upstream name, the host's own name over the one its address stands for (ListedHost), and an earlier provider over a later one.
func (p *Polyfill) Version(shape Shape, t Target) Version {
	if len(p.entries) == 0 || !slices.Contains(p.shapes, shape) {
		return p.def
	}
	var modelBuf, upstreamBuf [slug.MaxLen]byte
	model := slug.Append(modelBuf[:0], t.Model)
	upstream := slug.Append(upstreamBuf[:0], t.UpstreamModel)
	hosts := [2]string{t.Host, ListedHost(t.Host, t.BaseURL)}
	known := hosts[:]
	if hosts[1] == "" || hosts[1] == hosts[0] {
		known = hosts[:1]
	}

	var best *entry
	for _, host := range known {
		for _, provider := range t.Providers {
			best = p.moreSpecific(best, names{provider: provider, model: model, host: host})
		}
	}
	for _, host := range known {
		best = p.moreSpecific(best, names{anyProvider: true, model: upstream, host: host})
	}
	if best == nil {
		return p.def
	}
	return best.version
}

// Choose returns the version for a request in shape to t that asks for asked. A version the polyfill has wins over the list; Auto or "" follows it, as Version does.
//
// It fails when asked names a version and the polyfill is not offered, does not have it, or is not written for shape. The version returned with the error is the one Version gives.
func (p *Polyfill) Choose(shape Shape, t Target, asked Version) (Version, error) {
	switch {
	case asked == "" || asked == Auto:
		return p.Version(shape, t), nil
	case !p.offered:
		return p.Version(shape, t), fmt.Errorf("polyfill %s: a request cannot choose its version, asked for %q", p.name, asked)
	case !slices.Contains(p.versions, asked):
		return p.Version(shape, t), fmt.Errorf("polyfill %s: version %q is not one of %q", p.name, asked, p.versions)
	case !slices.Contains(p.shapes, shape):
		return p.Version(shape, t), fmt.Errorf("polyfill %s: version %q does not apply to the %q shape", p.name, asked, shape)
	}
	return asked, nil
}

// names is one reading of a target. anyProvider marks the reading by upstream name.
type names struct {
	provider    string
	anyProvider bool
	model       []byte
	host        string
}

// moreSpecific returns the entry matching n that outranks best, else best, which is nil when nothing matched yet.
func (p *Polyfill) moreSpecific(best *entry, n names) *entry {
	for i := range p.entries {
		if e := &p.entries[i]; (best == nil || e.rank > best.rank) && e.matches(n) {
			best = e
		}
	}
	return best
}

func (e *entry) matches(n names) bool {
	if !e.ref.HostWildcard && e.ref.Host != n.host {
		return false
	}
	if e.ref.ModelWildcard {
		return e.ref.ProviderWildcard || !n.anyProvider && e.ref.Provider == n.provider
	}
	if !n.anyProvider && e.ref.Provider != n.provider {
		return false
	}
	if e.prefix != "" {
		return len(n.model) >= len(e.prefix) && string(n.model[:len(e.prefix)]) == e.prefix
	}
	return string(n.model) == e.ref.Model
}
