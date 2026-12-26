// Package slug is the rule that turns a free-text name into a DNS-1123 slug: the form catalog rows are named by and the form names in model references are compared in. Collision suffixes for new rows are the server's business and stay out.
package slug

import (
	"regexp"
	"strings"
	"unicode"
)

const MaxLen = 63

var validRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// Valid reports whether s is a legal slug (DNS-1123 label, ≤63 chars).
func Valid(s string) bool { return validRe.MatchString(s) }

// From slugifies a free-text display name. Lowercases, replaces runs of
// non-[a-z0-9] with a single dash, trims leading/trailing dashes, truncates
// to MaxLen. Returns "" when the input has no usable characters; callers
// should treat empty as an error.
func From(displayName string) string {
	var buf [MaxLen]byte
	return string(Append(buf[:0], displayName))
}

// Append appends From(s) to dst, for a caller that compares a name on a request
// path without allocating.
func Append(dst []byte, s string) []byte {
	start := len(dst)
	for _, r := range s {
		if len(dst)-start == MaxLen {
			break
		}
		r = unicode.ToLower(r)
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			dst = append(dst, byte(r))
		case len(dst) > start && dst[len(dst)-1] != '-':
			dst = append(dst, '-')
		}
	}
	for len(dst) > start && dst[len(dst)-1] == '-' {
		dst = dst[:len(dst)-1]
	}
	return dst
}

// FromPrefix normalizes the literal prefix of a wildcard pattern. Unlike
// From it keeps the boundary dash when the raw prefix ends mid-separator
// ("claude-fable-5[" → "claude-fable-5-"), so prefix matching against
// From-normalized keys stays boundary-accurate ("claude-fable-5[*]" must
// not match "claude-fable-50-foo"). No MaxLen truncation — patterns are
// validated, not minted.
func FromPrefix(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevDash := true // suppress leading dashes
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return b.String()
}

// FromSuffix normalizes the literal suffix of a wildcard pattern: the
// mirror of FromPrefix — keeps a leading boundary dash (":acme" → "-acme"),
// trims trailing separators ("]" → "").
func FromSuffix(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 1)
	prevDash := false // a leading separator run becomes one boundary dash
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.TrimRight(b.String(), "-")
}
