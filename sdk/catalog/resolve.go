package catalog

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/wyolet/relay/sdk/slug"
)

// ErrNotFound marks a ref that matches no model, as opposed to an invalid or ambiguous one.
var ErrNotFound = errors.New("not found")

// IndexedCatalog is a loaded catalog with O(1) resolution maps.
type IndexedCatalog struct {
	Catalog *Catalog

	bare      map[string][]loc
	qualified map[string][]loc
	pinned    map[string]loc

	// Declared-alias maps, probed only after the real-name maps miss —
	// mirroring the relay's last-priority alias semantics. Patterns are
	// bare-only and sorted longest-prefix-first.
	aliasBare      map[string][]loc
	aliasQualified map[string][]loc
	aliasPinned    map[string]loc
	aliasPatterns  []aliasPattern
}

type loc struct {
	host, binding int
}

type aliasPattern struct {
	prefix, suffix string
	l              loc
}

// Index builds resolution indexes over a catalog assembled in memory. The
// IndexedCatalog keeps c by pointer; c must not change afterwards.
func Index(c *Catalog) (*IndexedCatalog, error) {
	return indexCatalog(c)
}

func indexCatalog(c *Catalog) (*IndexedCatalog, error) {
	if c == nil {
		return nil, fmt.Errorf("catalog: nil catalog")
	}
	ic := &IndexedCatalog{
		Catalog:        c,
		bare:           map[string][]loc{},
		qualified:      map[string][]loc{},
		pinned:         map[string]loc{},
		aliasBare:      map[string][]loc{},
		aliasQualified: map[string][]loc{},
		aliasPinned:    map[string]loc{},
	}
	for hi, h := range c.Hosts {
		for bi, b := range h.Models {
			l := loc{hi, bi}
			ic.addForms(l, b.MetadataName, b.Providers, h.Name)
			if uk := slug.From(b.Name); uk != "" && uk != slug.From(b.MetadataName) {
				ic.addForms(l, b.Name, b.Providers, h.Name)
			}
			for _, a := range b.Aliases {
				if pre, post, found := strings.Cut(a, "*"); found {
					if p := slug.FromPrefix(pre); p != "" {
						ic.aliasPatterns = append(ic.aliasPatterns, aliasPattern{prefix: p, suffix: slug.FromSuffix(post), l: l})
					}
					continue
				}
				ic.addAliasForms(l, a, b.Providers, h.Name)
			}
		}
	}
	// Longest normalized prefix wins on overlap; index-order tiebreak is
	// already deterministic (catalog file order).
	sort.SliceStable(ic.aliasPatterns, func(i, j int) bool {
		return len(ic.aliasPatterns[i].prefix) > len(ic.aliasPatterns[j].prefix)
	})
	return ic, nil
}

// addAliasForms mirrors addForms into the declared-alias maps.
func (ic *IndexedCatalog) addAliasForms(l loc, name string, providers []string, host string) {
	if k := slug.From(name); k != "" {
		ic.aliasBare[k] = append(ic.aliasBare[k], l)
	}
	for _, p := range providers {
		if q := slug.From(p + "/" + name); q != "" {
			ic.aliasQualified[q] = append(ic.aliasQualified[q], l)
		}
	}
	pinKey := slug.From(name + "@" + host)
	if pinKey == "" {
		return
	}
	ic.aliasPinned[pinKey] = l
	for _, p := range providers {
		if q := slug.From(p + "/" + name + "@" + host); q != "" {
			ic.aliasPinned[q] = l
		}
	}
}

// addForms indexes every addressable form of one name for a binding: bare,
// provider/name, name@host, provider/name@host. Called once with the catalog
// key (MetadataName) and again with the served wire name (Name) when the two
// normalize differently — a response's ran-model is the provider's spelling,
// and it must resolve without the caller keeping a private slug dictionary.
func (ic *IndexedCatalog) addForms(l loc, name string, providers []string, host string) {
	if k := slug.From(name); k != "" {
		ic.bare[k] = append(ic.bare[k], l)
	}
	for _, p := range providers {
		if q := slug.From(p + "/" + name); q != "" {
			ic.qualified[q] = append(ic.qualified[q], l)
		}
	}
	pinKey := slug.From(name + "@" + host)
	if pinKey == "" {
		return
	}
	ic.pinned[pinKey] = l
	for _, p := range providers {
		if q := slug.From(p + "/" + name + "@" + host); q != "" {
			ic.pinned[q] = l
		}
	}
}

// Resolve maps a model ref to its binding and host. Ref forms: bare snapshot
// name, provider/model, or model@host (and provider/model@host). The model
// segment accepts either the catalog key (Binding.MetadataName) or the served
// wire name (Binding.Name) — the string a provider echoes back as the ran
// model resolves as-is. Ambiguous bare or provider-qualified refs across
// multiple hosts return an error listing candidate host@model pins.
func (ic *IndexedCatalog) Resolve(ref string) (Binding, Host, error) {
	key := slug.From(ref)
	if key == "" {
		return Binding{}, Host{}, fmt.Errorf("catalog: invalid model ref %q", ref)
	}
	if l, ok := ic.pinned[key]; ok {
		return ic.at(l)
	}
	if locs, ok := ic.qualified[key]; ok {
		return ic.pick(key, locs)
	}
	if locs, ok := ic.bare[key]; ok {
		return ic.pick(key, locs)
	}
	// Declared aliases: last priority, so real catalog names always win.
	if l, ok := ic.aliasPinned[key]; ok {
		return ic.at(l)
	}
	if locs, ok := ic.aliasQualified[key]; ok {
		return ic.pick(key, locs)
	}
	if locs, ok := ic.aliasBare[key]; ok {
		return ic.pick(key, locs)
	}
	// Wildcards are bare-only: a pinned ref ("@host") would glue the pin
	// into the key and corrupt the match, so it skips the pattern scan.
	if !strings.ContainsRune(ref, '@') {
		for _, p := range ic.aliasPatterns {
			if len(key) >= len(p.prefix)+len(p.suffix) &&
				strings.HasPrefix(key, p.prefix) && strings.HasSuffix(key, p.suffix) {
				return ic.at(p.l)
			}
		}
	}
	return Binding{}, Host{}, fmt.Errorf("catalog: model %q %w", ref, ErrNotFound)
}

// ResolveModelSlug maps a ref to the unique model slug (Binding.MetadataName),
// aggregating across hosts. Unlike Resolve, several hosts serving the same model
// is NOT ambiguous here — they share one slug, and the discovery graph wants the
// model, not a single (model, host) pin. It errors only when the ref is unknown
// or genuinely maps to more than one distinct model. Same ref forms + priority
// as Resolve (real names beat declared aliases; wildcards last).
func (ic *IndexedCatalog) ResolveModelSlug(ref string) (string, error) {
	key := slug.From(ref)
	if key == "" {
		return "", fmt.Errorf("catalog: invalid model ref %q", ref)
	}
	if l, ok := ic.pinned[key]; ok {
		return ic.slugAt(l), nil
	}
	for _, m := range []map[string][]loc{ic.qualified, ic.bare} {
		if locs, ok := m[key]; ok {
			return ic.uniqueSlug(key, locs)
		}
	}
	if l, ok := ic.aliasPinned[key]; ok {
		return ic.slugAt(l), nil
	}
	for _, m := range []map[string][]loc{ic.aliasQualified, ic.aliasBare} {
		if locs, ok := m[key]; ok {
			return ic.uniqueSlug(key, locs)
		}
	}
	if !strings.ContainsRune(ref, '@') {
		for _, p := range ic.aliasPatterns {
			if len(key) >= len(p.prefix)+len(p.suffix) &&
				strings.HasPrefix(key, p.prefix) && strings.HasSuffix(key, p.suffix) {
				return ic.slugAt(p.l), nil
			}
		}
	}
	return "", fmt.Errorf("catalog: model %q %w", ref, ErrNotFound)
}

func (ic *IndexedCatalog) slugAt(l loc) string {
	return ic.Catalog.Hosts[l.host].Models[l.binding].MetadataName
}

func (ic *IndexedCatalog) uniqueSlug(key string, locs []loc) (string, error) {
	var name string
	for _, l := range locs {
		s := ic.slugAt(l)
		if name != "" && s != name {
			return "", fmt.Errorf("catalog: ref %q maps to multiple models (%q, %q)", key, name, s)
		}
		name = s
	}
	if name == "" {
		return "", fmt.Errorf("catalog: model %q %w", key, ErrNotFound)
	}
	return name, nil
}

func (ic *IndexedCatalog) pick(key string, locs []loc) (Binding, Host, error) {
	switch len(locs) {
	case 0:
		return Binding{}, Host{}, fmt.Errorf("catalog: model %q %w", key, ErrNotFound)
	case 1:
		return ic.at(locs[0])
	default:
		return Binding{}, Host{}, fmt.Errorf("catalog: model %q is ambiguous across hosts (%s); pin with @host", key, ic.candidates(locs))
	}
}

func (ic *IndexedCatalog) at(l loc) (Binding, Host, error) {
	if l.host < 0 || l.host >= len(ic.Catalog.Hosts) {
		return Binding{}, Host{}, fmt.Errorf("catalog: internal host index %d", l.host)
	}
	h := ic.Catalog.Hosts[l.host]
	if l.binding < 0 || l.binding >= len(h.Models) {
		return Binding{}, Host{}, fmt.Errorf("catalog: internal binding index %d", l.binding)
	}
	return h.Models[l.binding], h, nil
}

func (ic *IndexedCatalog) candidates(locs []loc) string {
	seen := make(map[string]struct{}, len(locs))
	var out []string
	for _, l := range locs {
		h := ic.Catalog.Hosts[l.host]
		b := h.Models[l.binding]
		s := b.MetadataName + "@" + h.Name
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
