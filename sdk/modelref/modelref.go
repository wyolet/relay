// Package modelref parses the catalog reference DSL used by Policy
// grants and the /catalog/resolve admin endpoint.
//
// Grammar — five shapes. Absence of a segment is the wildcard; the one
// pattern spelling is a model of "*", the same as leaving the model out:
//
//	ref ::= provider ["/*"]                  "anthropic", "anthropic/*"           all anthropic models, all hosts
//	      | provider ["/*"] "@" host         "anthropic@bedrock"                  all anthropic models, only on bedrock
//	      | provider "/" model               "anthropic/claude-opus-4-7"          this model on any host
//	      | provider "/" model "@" host      "anthropic/claude-opus-4-7@bedrock"  this exact binding only
//	      | "@" host                         "@bedrock"                           every model on this host
//
// A caller that passes AllowModelPrefix also accepts one "*" at the end of a
// model: "anthropic/claude-opus-5*" is every anthropic model whose slug starts
// with "claude-opus-5". A separator written before the "*" has to be there:
// "claude-opus-5-*" matches "claude-opus-5-6", not "claude-opus-50".
//
// Slugs follow DNS-1123 (matches meta.Metadata.Name validation): lower
// alphanumerics + hyphen, max 63 chars, must start and end with an
// alphanumeric.
package modelref

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/wyolet/relay/sdk/slug"
)

// Ref is the parsed form of a ref string. The string itself is preserved
// in Raw so admin UIs can echo it verbatim alongside the expansion.
type Ref struct {
	Raw string
	// Provider is the provider slug. "" when ProviderWildcard is true
	// (host-only refs of the form "@host").
	Provider string
	// Model is the model slug, "" when ModelWildcard is true. A model prefix
	// keeps its "*" here, so it never equals a slug; see ModelPrefix.
	Model string
	// Host is the host slug, "" when HostWildcard is true.
	Host string
	// ProviderWildcard is true for host-only refs ("@bedrock"). False
	// for every other shape.
	ProviderWildcard bool
	// ModelWildcard is true when the model position is "*" or absent.
	ModelWildcard bool
	// HostWildcard is true when the host position is "*" or absent.
	HostWildcard bool
}

// ModelPrefix returns the text before the "*" and true when the ref names its
// models by prefix. An exact model and a model wildcard return "" and false.
func (r Ref) ModelPrefix() (string, bool) {
	prefix, ok := strings.CutSuffix(r.Model, "*")
	if !ok {
		return "", false
	}
	return prefix, true
}

// Option relaxes the strict grammar of Parse and Validate.
type Option uint8

// AllowModelPrefix accepts one "*" at the end of the model.
const AllowModelPrefix Option = 1

// Kind classifies a Ref for the resolve API response.
type Kind string

const (
	KindProvider       Kind = "provider"         // provider                       — all models, all hosts
	KindProviderOnHost Kind = "provider-on-host" // provider@host                  — all models, single host
	KindModel          Kind = "model"            // provider/model                 — single model, all hosts
	KindBinding        Kind = "binding"          // provider/model@host            — single binding
	KindHost           Kind = "host"             // @host                          — all providers, all models, single host

	KindModelPrefix       Kind = "model-prefix"         // provider/prefix*      — models by prefix, all hosts
	KindModelPrefixOnHost Kind = "model-prefix-on-host" // provider/prefix*@host — models by prefix, single host
)

// Kind returns the classification of this Ref, from the three wildcard bits
// and whether the model is a prefix.
func (r Ref) Kind() Kind {
	if r.ProviderWildcard {
		return KindHost
	}
	if r.ModelWildcard {
		if r.HostWildcard {
			return KindProvider
		}
		return KindProviderOnHost
	}
	if _, ok := r.ModelPrefix(); ok {
		if r.HostWildcard {
			return KindModelPrefix
		}
		return KindModelPrefixOnHost
	}
	if r.HostWildcard {
		return KindModel
	}
	return KindBinding
}

// ErrEmpty is returned for an empty input string.
var ErrEmpty = errors.New("modelref: empty ref")

// SyntaxError describes a malformed ref. Carries the raw input + a
// human-friendly explanation suitable for surfacing in 400 responses.
type SyntaxError struct {
	Raw    string
	Reason string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("modelref %q: %s", e.Raw, e.Reason)
}

// Parse turns a ref string into a Ref. Returns ErrEmpty on "" and
// *SyntaxError on a malformed input. The parser never touches the
// catalog — it only enforces grammar.
//
// Each segment (provider, model, host) is slug-normalized via sdk/slug
// before matching, so authors can paste real-world names (e.g.
// "openai/gpt-5.5") and the ref resolves against the catalog's slug
// form ("openai/gpt-5-5"). The `/` and `@` separators are structural
// and never normalized away.
//
// Without options the grammar is strict: a "*" is only ever the whole model.
func Parse(s string, opts ...Option) (Ref, error) {
	if s == "" {
		return Ref{}, ErrEmpty
	}
	ref := Ref{Raw: s}

	normalize := func(raw, segment string) (string, error) {
		n := slug.From(raw)
		if !slug.Valid(n) {
			return "", &SyntaxError{Raw: ref.Raw, Reason: segment + " has no slug-compatible characters"}
		}
		// Normalizing would drop the * and leave a literal prefix that names
		// nothing, so the ref would be accepted and grant nothing.
		if strings.ContainsRune(raw, '*') {
			return "", &SyntaxError{Raw: ref.Raw, Reason: segment + " " + strconv.Quote(raw) + " contains *: refs take no patterns; leave the " + segment + " out to match every one"}
		}
		return n, nil
	}

	if strings.Count(s, "@") > 1 {
		return ref, &SyntaxError{Raw: ref.Raw, Reason: "more than one @ — a ref names at most one host"}
	}

	// Host-only refs ("@bedrock") — every model from every provider on
	// this host. Distinct from every other shape, which is provider-
	// anchored.
	if strings.HasPrefix(s, "@") {
		host := s[1:]
		if host == "" {
			return ref, &SyntaxError{Raw: ref.Raw, Reason: "trailing @ requires a host"}
		}
		n, err := normalize(host, "host")
		if err != nil {
			return ref, err
		}
		ref.ProviderWildcard = true
		ref.ModelWildcard = true
		ref.Host = n
		return ref, nil
	}

	// Optional @host suffix.
	hostPart := ""
	if i := strings.LastIndex(s, "@"); i >= 0 {
		hostPart = s[i+1:]
		s = s[:i]
		if hostPart == "" {
			return ref, &SyntaxError{Raw: ref.Raw, Reason: "trailing @ requires a host"}
		}
	}

	// provider[/model]
	slash := strings.IndexByte(s, '/')
	var rawProvider, rawModel string
	switch {
	case slash < 0:
		rawProvider = s
		ref.ModelWildcard = true
	case slash == 0:
		return ref, &SyntaxError{Raw: ref.Raw, Reason: "leading / — provider is required"}
	default:
		rawProvider = s[:slash]
		rawModel = s[slash+1:]
		if rawModel == "" {
			return ref, &SyntaxError{Raw: ref.Raw, Reason: "trailing / requires a model"}
		}
		if rawModel == "*" {
			ref.ModelWildcard = true
		}
	}

	p, err := normalize(rawProvider, "provider")
	if err != nil {
		return ref, err
	}
	ref.Provider = p
	if !ref.ModelWildcard {
		var m string
		if slices.Contains(opts, AllowModelPrefix) && strings.Contains(rawModel, "*") {
			m, err = normalizeModelPrefix(ref.Raw, rawModel)
		} else {
			m, err = normalize(rawModel, "model")
		}
		if err != nil {
			return ref, err
		}
		ref.Model = m
	}

	if hostPart != "" {
		h, err := normalize(hostPart, "host")
		if err != nil {
			return ref, err
		}
		ref.Host = h
	} else {
		ref.HostWildcard = true
	}

	return ref, nil
}

// normalizeModelPrefix slug-normalizes the text before a trailing "*" and puts the "*" back.
func normalizeModelPrefix(ref, model string) (string, error) {
	if strings.Index(model, "*") != len(model)-1 {
		return "", &SyntaxError{Raw: ref, Reason: "model " + strconv.Quote(model) + " may contain only one *, at its end"}
	}
	prefix := slug.FromPrefix(model[:len(model)-1])
	if prefix == "" {
		return "", &SyntaxError{Raw: ref, Reason: "model has no slug-compatible characters before the *"}
	}
	// A prefix no slug can continue would match one model at most, or none.
	if len(prefix) >= slug.MaxLen {
		return "", &SyntaxError{Raw: ref, Reason: fmt.Sprintf("model prefix is %d characters long, at most %d leave room for the *", len(prefix), slug.MaxLen-1)}
	}
	return prefix + "*", nil
}

// MustParse is the panic-on-error variant used by tests and seeds where
// the ref is hard-coded and a parse failure is a build error.
func MustParse(s string, opts ...Option) Ref {
	r, err := Parse(s, opts...)
	if err != nil {
		panic(err)
	}
	return r
}

// Matches reports whether this Ref allows the (provider, model, host)
// binding triple. All three inputs are catalog slugs (Meta.Name). Each
// wildcard bit independently relaxes the corresponding equality check.
//
// Used by the routing resolver to decide whether a candidate
// HostBinding is allowed by the caller's Policy.
// MatchAny reports whether any ref string in refs matches the given
// (provider, model, host) triple. Refs that fail to parse are skipped
// silently — Validate rejects malformed refs at write time, so a bad
// ref reaching here means hand-edited data; ignoring is safer than
// erroring at request time.
func MatchAny(refs []string, providerSlug, modelSlug, hostSlug string) bool {
	for _, raw := range refs {
		ref, err := Parse(raw)
		if err != nil {
			continue
		}
		if ref.Matches(providerSlug, modelSlug, hostSlug) {
			return true
		}
	}
	return false
}

func (r Ref) Matches(providerSlug, modelSlug, hostSlug string) bool {
	if !r.ProviderWildcard && r.Provider != providerSlug {
		return false
	}
	if !r.matchesModel(modelSlug) {
		return false
	}
	if !r.HostWildcard && r.Host != hostSlug {
		return false
	}
	return true
}

func (r Ref) matchesModel(modelSlug string) bool {
	if r.ModelWildcard {
		return true
	}
	if prefix, ok := r.ModelPrefix(); ok {
		return strings.HasPrefix(modelSlug, prefix)
	}
	return r.Model == modelSlug
}
