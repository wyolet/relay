// Package slug derives DNS-1123-compatible identifiers from free-text
// display names, with deterministic collision suffixes. The rule itself is
// sdk/slug, which model references are read by too.
package slug

import (
	"fmt"
	"strings"

	"github.com/wyolet/relay/sdk/slug"
)

const MaxLen = slug.MaxLen

// Valid reports whether s is a legal slug (DNS-1123 label, ≤63 chars).
func Valid(s string) bool { return slug.Valid(s) }

// From slugifies a free-text display name; see sdk/slug. Callers should
// treat an empty result as an error.
func From(displayName string) string { return slug.From(displayName) }

// FromPrefix normalizes the literal prefix of a wildcard pattern, keeping
// its boundary dash.
func FromPrefix(s string) string { return slug.FromPrefix(s) }

// FromSuffix normalizes the literal suffix of a wildcard pattern, keeping
// its boundary dash.
func FromSuffix(s string) string { return slug.FromSuffix(s) }

// WithSuffix appends "-N" to base, ensuring the result fits in MaxLen by
// trimming base. N ≥ 2 (callers iterate from 2).
func WithSuffix(base string, n int) string {
	suffix := fmt.Sprintf("-%d", n)
	maxBase := MaxLen - len(suffix)
	if len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "-")
	}
	return base + suffix
}

// Unique returns base if exists(base) is false; otherwise base-2, base-3, …
// until exists returns false. Callers own the uniqueness scope (per-kind index).
func Unique(base string, exists func(candidate string) bool) string {
	if !exists(base) {
		return base
	}
	for n := 2; ; n++ {
		c := WithSuffix(base, n)
		if !exists(c) {
			return c
		}
	}
}
