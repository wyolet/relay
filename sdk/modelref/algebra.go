package modelref

import (
	"errors"

	"github.com/wyolet/relay/sdk/slug"
)

// ConcreteBinding is a fully-qualified (provider, model, host) triple.
// Used by Overlap*/Resolve/Assign helpers as the catalog index.
type ConcreteBinding struct {
	Provider string
	Model    string
	Host     string
}

func (b ConcreteBinding) String() string {
	return b.Provider + "/" + b.Model + "@" + b.Host
}

// Validate runs Parse with the same options and returns any error.
func Validate(s string, opts ...Option) error {
	_, err := Parse(s, opts...)
	return err
}

// Format builds the canonical shortest ref form for the given segments.
// Empty string means "wildcard / absent" on that axis. A parsed Ref is written
// out by passing its Provider, Model and Host.
func Format(provider, model, host string) (string, error) {
	if provider == "" && host == "" {
		return "", errors.New("modelref.Format: at least provider or host required")
	}
	if provider == "" && model != "" {
		return "", errors.New("modelref.Format: model requires provider")
	}
	if provider == "" {
		return "@" + host, nil
	}
	out := provider
	if model != "" {
		out += "/" + model
	}
	if host != "" {
		out += "@" + host
	}
	return out, nil
}

// Covers reports whether r grants binding b. Each defined segment must
// match; wildcard segments pass.
func (r Ref) Covers(b ConcreteBinding) bool {
	return r.Matches(b.Provider, b.Model, b.Host)
}

// Includes reports whether every concrete binding that satisfies inner
// also satisfies outer.
func Includes(outer, inner Ref) bool {
	if !outer.ProviderWildcard {
		if inner.ProviderWildcard || inner.Provider != outer.Provider {
			return false
		}
	}
	if !modelIncludes(outer, inner) {
		return false
	}
	if !outer.HostWildcard {
		if inner.HostWildcard || inner.Host != outer.Host {
			return false
		}
	}
	return true
}

func modelIncludes(outer, inner Ref) bool {
	if outer.ModelWildcard {
		return true
	}
	if inner.ModelWildcard {
		return false
	}
	innerPrefix, ok := inner.ModelPrefix()
	if !ok {
		return outer.matchesModel(inner.Model)
	}
	_, outerIsPrefix := outer.ModelPrefix()
	return outerIsPrefix && outer.matchesModel(innerPrefix)
}

// Overlap reports whether some concrete binding could satisfy both refs.
// Per-axis: if both refs name a value, they must agree; wildcards always pass.
// Two models agree when one includes the other: prefixes nest or are disjoint.
func Overlap(a, b Ref) bool {
	if !a.ProviderWildcard && !b.ProviderWildcard && a.Provider != b.Provider {
		return false
	}
	if !modelIncludes(a, b) && !modelIncludes(b, a) {
		return false
	}
	if !a.HostWildcard && !b.HostWildcard && a.Host != b.Host {
		return false
	}
	return true
}

// Specificity scores a ref. Higher = more specific = wins ties when two
// refs both cover the same binding. From the most specific: model on a host,
// model prefix on a host, provider on a host, model, model prefix, host,
// provider; a longer prefix outranks a shorter one. Two refs that score equal
// and cover the same binding are the same ref. Only the order of scores is
// meaningful, not their values.
func Specificity(r Ref) int {
	// Wider than any prefix is long, so length only orders refs of one kind.
	const kindStep = slug.MaxLen + 1
	prefix, _ := r.ModelPrefix()
	return kindStep*kindRank(r.Kind()) + len(prefix)
}

func kindRank(k Kind) int {
	switch k {
	case KindBinding:
		return 6
	case KindModelPrefixOnHost:
		return 5
	case KindProviderOnHost:
		return 4
	case KindModel:
		return 3
	case KindModelPrefix:
		return 2
	case KindHost:
		return 1
	default:
		return 0
	}
}

// OverlappingBindings returns every binding in catalog covered by BOTH
// refs. Returns nil (not empty) when refs are conceptually disjoint.
func OverlappingBindings(a, b Ref, catalog []ConcreteBinding) []ConcreteBinding {
	if !Overlap(a, b) {
		return nil
	}
	out := make([]ConcreteBinding, 0)
	for _, c := range catalog {
		if a.Covers(c) && b.Covers(c) {
			out = append(out, c)
		}
	}
	return out
}

// Resolve expands each ref against catalog. Map key is ref.Raw; value
// is the bindings that ref covers (in catalog order).
func Resolve(refs []Ref, catalog []ConcreteBinding) map[string][]ConcreteBinding {
	out := make(map[string][]ConcreteBinding, len(refs))
	for _, r := range refs {
		matches := make([]ConcreteBinding, 0)
		for _, c := range catalog {
			if r.Covers(c) {
				matches = append(matches, c)
			}
		}
		out[r.Raw] = matches
	}
	return out
}

func refField(v string, wildcard bool) string {
	if wildcard {
		return ""
	}
	return v
}
