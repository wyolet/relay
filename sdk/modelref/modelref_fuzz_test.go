package modelref

import (
	"errors"
	"strings"
	"testing"
)

func addSeeds(f *testing.F) {
	for _, s := range []string{
		"", " ", "*", "/", "@", "@*", "a/", "a@", "a@b@c", "/a",
		"anthropic", "anthropic/*", "anthropic@bedrock", "anthropic/*@bedrock", "@bedrock",
		"anthropic/claude-opus-5", "anthropic/claude-opus-5@anthropic",
		"anthropic/claude-opus-5*", "anthropic/claude-opus-5-*", "anthropic/claude-opus-5*@anthropic",
		"OpenAI/GPT-5.5*", "openai/ft:gpt-3.5-turbo", "meta/llama/3.1/*",
		"anthropic*", "anthropic/*-5", "anthropic/claude*opus", "anthropic/claude**", "anthropic/claude@aws*", "a/-*",
		"a/" + strings.Repeat("a", 62) + "-b", "a/" + strings.Repeat("a", 62) + "*", "a/" + strings.Repeat("a", 63) + "*",
		"\xff/\u0130\u212a*@\x00a",
	} {
		f.Add(s)
	}
}

// optionSets is the grammar without the option and with it.
var optionSets = map[string][]Option{"strict": nil, "prefix": {AllowModelPrefix}}

func FuzzParse(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, s string) {
		for name, opts := range optionSets {
			_, err := Parse(s, opts...)
			if s == "" {
				if !errors.Is(err, ErrEmpty) {
					t.Fatalf("%s: err = %v, want ErrEmpty", name, err)
				}
				continue
			}
			var se *SyntaxError
			if err != nil && !errors.As(err, &se) {
				t.Fatalf("%s: Parse(%q): err = %v (%T), want *SyntaxError", name, s, err, err)
			}
		}
	})
}

func FuzzFormatRoundTrip(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, s string) {
		for name, opts := range optionSets {
			want, err := Parse(s, opts...)
			if err != nil {
				continue
			}
			written, err := Format(want.Provider, want.Model, want.Host)
			if err != nil {
				t.Fatalf("%s: Format of parsed %q: %v", name, s, err)
			}
			got, err := Parse(written, opts...)
			if err != nil {
				t.Fatalf("%s: %q was written out as %q: %v", name, s, written, err)
			}
			want.Raw, got.Raw = "", ""
			if got != want {
				t.Fatalf("%s: %q was written out as %q, which parses as %+v, want %+v", name, s, written, got, want)
			}
		}
	})
}

func FuzzStrictRefusesStar(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, s string) {
		if !strings.Contains(s, "*") {
			return
		}
		if _, err := Parse(s); err != nil {
			return
		}
		_, rest, _ := strings.Cut(s, "/")
		model, _, _ := strings.Cut(rest, "@")
		if model != "*" || strings.Count(s, "*") != 1 {
			t.Fatalf("Parse(%q) accepted a * that is not the whole model", s)
		}
	})
}

func FuzzPrefixOptionKeepsStrictMeaning(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, s string) {
		strict, err := Parse(s)
		if err != nil {
			return
		}
		got, err := Parse(s, AllowModelPrefix)
		if err != nil || got != strict {
			t.Fatalf("Parse(%q) with the option = %+v, %v; without it %+v", s, got, err, strict)
		}
	})
}
