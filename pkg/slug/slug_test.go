package slug

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/wyolet/relay/sdk/modelref"
)

func TestUnique(t *testing.T) {
	taken := map[string]bool{"openai-prod": true, "openai-prod-2": true}
	exists := func(s string) bool { return taken[s] }
	if got := Unique("openai-prod", exists); got != "openai-prod-3" {
		t.Errorf("got %q, want openai-prod-3", got)
	}
	if got := Unique("anthropic-prod", exists); got != "anthropic-prod" {
		t.Errorf("got %q, want anthropic-prod", got)
	}
}

// A suffixed slug still fits MaxLen: the base gives way, never the suffix, and no dash is left doubled.
func TestWithSuffix(t *testing.T) {
	for _, tc := range []struct {
		base string
		n    int
		want string
	}{
		{"openai-prod", 2, "openai-prod-2"},
		{strings.Repeat("a", 61), 2, strings.Repeat("a", 61) + "-2"},
		{strings.Repeat("a", 63), 2, strings.Repeat("a", 61) + "-2"},
		{strings.Repeat("a", 63), 100, strings.Repeat("a", 59) + "-100"},
		{strings.Repeat("a", 60) + "-bc", 2, strings.Repeat("a", 60) + "-2"},
	} {
		got := WithSuffix(tc.base, tc.n)
		if got != tc.want || !Valid(got) {
			t.Errorf("WithSuffix(%q, %d) = %q (valid %v), want %q", tc.base, tc.n, got, Valid(got), tc.want)
		}
	}
}

// A name written in a reference names the row the catalog holds under that name: both become the same slug in every position, and a name the catalog can make no slug of is refused.
func TestReferenceNamesMatchCatalogSlugs(t *testing.T) {
	letters := []rune("abzABZ019-_. :[]()+~é已\u0130\u212a\t\xff")
	rng := rand.New(rand.NewPCG(1, 2))
	for range 20_000 {
		name := make([]rune, 1+rng.IntN(MaxLen+10))
		for i := range name {
			name[i] = letters[rng.IntN(len(letters))]
		}
		raw := string(name)
		want := From(raw)
		for ref, segment := range map[string]func(modelref.Ref) string{
			raw + "/m@h":      func(r modelref.Ref) string { return r.Provider },
			"p/" + raw + "@h": func(r modelref.Ref) string { return r.Model },
			"p/m@" + raw:      func(r modelref.Ref) string { return r.Host },
		} {
			got, err := modelref.Parse(ref)
			if want == "" {
				if err == nil {
					t.Fatalf("Parse(%q) = %+v, want a refusal: %q has no slug", ref, got, raw)
				}
				continue
			}
			if err != nil {
				t.Fatalf("Parse(%q): %v", ref, err)
			}
			if segment(got) != want {
				t.Fatalf("Parse(%q) = %+v, but the catalog's slug of %q is %q", ref, got, raw, want)
			}
		}
	}
}
