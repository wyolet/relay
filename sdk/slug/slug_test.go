package slug

import (
	"strings"
	"testing"
)

func TestFrom(t *testing.T) {
	cases := map[string]string{
		"OpenAI Prod":           "openai-prod",
		"  hello   world  ":     "hello-world",
		"Foo!!!Bar":             "foo-bar",
		"---weird---":           "weird",
		"":                      "",
		"已经-Mixed":              "mixed",
		strings.Repeat("a", 80): strings.Repeat("a", 63),
	}
	for in, want := range cases {
		if got := From(in); got != want {
			t.Errorf("From(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAppend(t *testing.T) {
	name := "Qwen3-Coder_Next:480B " + strings.Repeat("x", 80)
	if got, want := string(Append([]byte("-"), name)), "-"+From(name); got != want {
		t.Errorf("Append = %q, want %q", got, want)
	}
	var buf [MaxLen]byte
	if n := testing.AllocsPerRun(100, func() { Append(buf[:0], name) }); n != 0 {
		t.Errorf("%v allocations, want 0", n)
	}
}

func TestFromPrefix(t *testing.T) {
	cases := map[string]string{
		"claude-fable-5[": "claude-fable-5-", // boundary dash kept
		"claude-fable-5":  "claude-fable-5",
		"ft:":             "ft-",
		"---x":            "x",
		"":                "",
		"[[":              "",
	}
	for in, want := range cases {
		if got := FromPrefix(in); got != want {
			t.Errorf("FromPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFromSuffix(t *testing.T) {
	cases := map[string]string{
		"]":      "",
		":acme":  "-acme", // boundary dash kept
		"acme":   "acme",
		"-mini]": "-mini",
		"":       "",
	}
	for in, want := range cases {
		if got := FromSuffix(in); got != want {
			t.Errorf("FromSuffix(%q) = %q, want %q", in, got, want)
		}
	}
}

// Pins the equivalence model-alias resolution depends on: the CC-style
// bracket variant normalizes to the same key an operator would guess.
func TestFromBracketVariant(t *testing.T) {
	if got := From("claude-fable-5[1m]"); got != "claude-fable-5-1m" {
		t.Fatalf(`From("claude-fable-5[1m]") = %q, want "claude-fable-5-1m"`, got)
	}
}

func TestValid(t *testing.T) {
	for s, want := range map[string]bool{
		"openai-prod":           true,
		"a":                     true,
		"0":                     true,
		"a-0":                   true,
		"a--b":                  true,
		strings.Repeat("a", 63): true,
		strings.Repeat("a", 64): false,
		"":                      false,
		"OpenAI":                false,
		"-leading":              false,
		"trailing-":             false,
		"-":                     false,
		"under_score":           false,
		"dot.ted":               false,
		"sp ace":                false,
		"ünï":                   false,
		"a\n":                   false,
	} {
		if got := Valid(s); got != want {
			t.Errorf("Valid(%q) = %v, want %v", s, got, want)
		}
	}
	// Whatever From makes of free text is a valid slug or empty.
	for _, in := range []string{"OpenAI Prod", strings.Repeat("ab-", 40), strings.Repeat("a", 62) + "--b", "---", "已经"} {
		if got := From(in); got != "" && !Valid(got) {
			t.Errorf("From(%q) = %q, which is not a valid slug", in, got)
		}
	}
}

func TestWholePrefixAndSuffix(t *testing.T) {
	long := strings.Repeat("a", 62)
	tests := []struct {
		in, whole, prefix, suffix string
	}{
		{"gpt-4o", "gpt-4o", "gpt-4o", "gpt-4o"},
		{"GPT-5.5", "gpt-5-5", "gpt-5-5", "gpt-5-5"},
		{"openai/gpt-4o@azure", "openai-gpt-4o-azure", "openai-gpt-4o-azure", "openai-gpt-4o-azure"},
		{"deepseek-v3.1:671b-cloud", "deepseek-v3-1-671b-cloud", "deepseek-v3-1-671b-cloud", "deepseek-v3-1-671b-cloud"},
		// A wildcard alias is cut at "*": the part before keeps its closing separator, the part after its opening one.
		{"claude-5x[", "claude-5x", "claude-5x-", "claude-5x"},
		{"]-latest", "latest", "latest", "-latest"},
		{"--a__b--", "a-b", "a-b-", "-a-b"},
		{"münchen", "m-nchen", "m-nchen", "m-nchen"},
		{"", "", "", ""},
		{"@/@", "", "", ""},
		{long + "-b", long, long + "-b", long + "-b"},
		{long + "bcd", long + "b", long + "bcd", long + "bcd"},
	}
	for _, tc := range tests {
		if got := From(tc.in); got != tc.whole {
			t.Errorf("From(%q) = %q, want %q", tc.in, got, tc.whole)
		}
		if got := FromPrefix(tc.in); got != tc.prefix {
			t.Errorf("FromPrefix(%q) = %q, want %q", tc.in, got, tc.prefix)
		}
		if got := FromSuffix(tc.in); got != tc.suffix {
			t.Errorf("FromSuffix(%q) = %q, want %q", tc.in, got, tc.suffix)
		}
	}
}
