package polyfill

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// testPolyfill has a list whose versions are the refs themselves, so an answer names the entry that won.
func testPolyfill(t *testing.T, refs ...string) *Polyfill {
	t.Helper()
	d := definition{name: "test", shapes: []Shape{ChatCompletions}, versions: []Version{"default"}, def: "default"}
	for _, ref := range refs {
		d.versions = append(d.versions, Version(ref))
		d.list = append(d.list, listed{ref, Version(ref)})
	}
	p, err := define(d)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefine_RefusesListsWithAMistake(t *testing.T) {
	for _, tc := range []struct {
		name string
		list []listed
		err  string // "" = the list is valid
	}{
		{"no mistake", []listed{{"@deepseek", "on"}, {"openai/gpt-5.5", "on"}, {"openai/gpt-5*", "off"}, {"openai/gpt-5.5@azure", "off"}}, ""},
		{"entry that does not parse", []listed{{"openai/*mini", "on"}}, "may contain only one *"},
		{"empty entry", []listed{{"", "on"}}, "empty ref"},
		{"unknown version", []listed{{"@deepseek", "maybe"}}, `version "maybe"`},
		{"one reference twice", []listed{{"@deepseek", "on"}, {"@deepseek", "off"}}, "rank equal"},
		{"one reference spelled two ways", []listed{{"openai/gpt-5.5", "on"}, {"openai/gpt-5-5", "off"}}, "rank equal"},
		{"one prefix spelled two ways", []listed{{"openai/gpt-5.*", "on"}, {"openai/gpt-5-*", "on"}}, "rank equal"},
		{"one upstream name under two providers", []listed{{"openai/gpt-5*@azure", "on"}, {"acme/gpt-5*@azure", "off"}}, "rank equal"},
		{"two providers", []listed{{"openai", "on"}, {"acme", "off"}}, ""},
		{"one model on two hosts", []listed{{"openai/gpt-5@azure", "on"}, {"openai/gpt-5@openai", "off"}}, ""},
		{"prefixes that share no model", []listed{{"openai/gpt-5*", "on"}, {"openai/gpt-4*", "off"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := define(definition{name: "test", versions: []Version{"off", "on"}, def: "off", list: tc.list})
			switch {
			case tc.err == "" && err != nil:
				t.Errorf("err = %v, want none", err)
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Errorf("err = %v, want one with %q", err, tc.err)
			}
		})
	}
	if _, err := define(definition{name: "test", versions: []Version{"on"}, def: "off"}); err == nil {
		t.Error("a default that is no version is accepted")
	}
	for _, name := range []Version{"", "auto"} {
		if _, err := define(definition{name: "test", versions: []Version{"off", name}, def: "off"}); err == nil {
			t.Errorf("a version named %q is accepted", name)
		}
	}
}

func TestVersion_MostSpecificEntryWins(t *testing.T) {
	target := Target{Providers: []string{"anthropic"}, Model: "claude-opus-5", UpstreamModel: "anthropic.claude-opus-5-v1:0", Host: "bedrock"}
	order := []string{
		"anthropic/claude-opus-5@bedrock",
		"anthropic/claude-opus*@bedrock",
		"anthropic/claude*@bedrock",
		"anthropic@bedrock",
		"anthropic/claude-opus-5",
		"anthropic/claude-opus*",
		"anthropic/claude*",
		"@bedrock",
		"anthropic",
	}
	random := rand.New(rand.NewPCG(1, 2))
	for i := range len(order) + 1 {
		want := Version("default")
		if i < len(order) {
			want = Version(order[i])
		}
		for range 20 {
			left := slices.Clone(order[i:])
			random.Shuffle(len(left), func(a, b int) { left[a], left[b] = left[b], left[a] })
			if got := testPolyfill(t, left...).Version(ChatCompletions, target); got != want {
				t.Fatalf("list %q: version %q, want %q", left, got, want)
			}
		}
	}
}

func TestVersion_CatalogAndUpstreamNames(t *testing.T) {
	bedrock := func(model, upstream string) Target {
		return Target{Providers: []string{"anthropic"}, Model: model, UpstreamModel: upstream, Host: "bedrock"}
	}
	for _, tc := range []struct {
		name   string
		list   []string
		target Target
		want   Version
	}{
		{"catalog name on a host that renames the model", []string{"anthropic/claude-opus-5*@bedrock"},
			bedrock("claude-opus-5", "anthropic.claude-opus-5-v1:0"), "anthropic/claude-opus-5*@bedrock"},
		{"another model there", []string{"anthropic/claude-opus-5*@bedrock"},
			bedrock("claude-opus-4-7", "anthropic.claude-opus-4-7-v1:0"), "default"},
		{"another provider's model of that name", []string{"anthropic/claude-opus-5*@bedrock"},
			Target{Providers: []string{"acme"}, Model: "claude-opus-5", UpstreamModel: "x", Host: "bedrock"}, "default"},
		{"upstream name in slug form without a provider", []string{"alibaba/qwen3.6-27b"},
			Target{UpstreamModel: "Qwen3.6:27B"}, "alibaba/qwen3.6-27b"},
		{"upstream name under another provider", []string{"alibaba/qwen*"},
			Target{Providers: []string{"acme"}, Model: "house-model", UpstreamModel: "qwen3.6:27b"}, "alibaba/qwen*"},
		{"provider entry without a known provider", []string{"mistral", "mistral@ollama-cloud"},
			Target{UpstreamModel: "mistral", BaseURL: "https://ollama.com"}, "default"},
		{"the more specific name wins, catalog", []string{"acme/house*", "alibaba/qwen*"},
			Target{Providers: []string{"acme"}, Model: "house-model", UpstreamModel: "qwen3"}, "acme/house*"},
		{"the more specific name wins, upstream", []string{"acme/house*", "alibaba/qwen3-coder*"},
			Target{Providers: []string{"acme"}, Model: "house-model", UpstreamModel: "qwen3-coder"}, "alibaba/qwen3-coder*"},
		{"catalog name at equal rank", []string{"alibaba/qwen3", "acme/house"},
			Target{Providers: []string{"acme"}, Model: "house", UpstreamModel: "qwen3"}, "acme/house"},
		{"any of several providers", []string{"acme"},
			Target{Providers: []string{"other", "acme"}, Model: "m", UpstreamModel: "m"}, "acme"},
		{"earlier provider at equal rank", []string{"acme", "other"},
			Target{Providers: []string{"other", "acme"}, Model: "m", UpstreamModel: "m"}, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reversed := slices.Clone(tc.list)
			slices.Reverse(reversed)
			for _, list := range [][]string{tc.list, reversed} {
				if got := testPolyfill(t, list...).Version(ChatCompletions, tc.target); got != tc.want {
					t.Errorf("list %q: version %q, want %q", list, got, tc.want)
				}
			}
		})
	}
}

func TestVersion_HostNameAndAddress(t *testing.T) {
	for _, tc := range []struct {
		name          string
		list          []string
		host, baseURL string
		want          Version
	}{
		{"unlisted name at a listed address", []string{"@deepseek"}, "my-deepseek", "https://api.deepseek.com/v1", "@deepseek"},
		{"unlisted name's own entry", []string{"@deepseek", "@my-deepseek"}, "my-deepseek", "https://api.deepseek.com/v1", "@my-deepseek"},
		{"more specific entry for the address", []string{"acme/m@deepseek", "@my-deepseek"}, "my-deepseek", "https://api.deepseek.com/v1", "acme/m@deepseek"},
		{"listed name at another listed address", []string{"@deepseek"}, "anthropic", "https://api.deepseek.com", "default"},
		{"address alone", []string{"@deepseek"}, "", "https://api.deepseek.com", "@deepseek"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := Target{UpstreamModel: "m", Host: tc.host, BaseURL: tc.baseURL}
			if got := testPolyfill(t, tc.list...).Version(ChatCompletions, target); got != tc.want {
				t.Errorf("version %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVersion_OtherShapeGetsTheDefault(t *testing.T) {
	if got := testPolyfill(t, "@deepseek").Version(Messages, Target{Host: "deepseek"}); got != "default" {
		t.Errorf("version %q, want the default", got)
	}
}

func TestVersion_EveryShape(t *testing.T) {
	p, err := define(definition{
		name:     "test",
		shapes:   []Shape{ChatCompletions, Responses, Messages, Gemini},
		versions: []Version{"off", "one", "two", "three", "four"},
		def:      "off",
		list: []listed{
			{"@deepseek", "one"},
			{"openai/gpt-5*@openai", "two"},
			{"anthropic/claude-opus-5", "three"},
			{"google", "four"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		shape  Shape
		target Target
		want   Version
	}{
		{ChatCompletions, Target{Providers: []string{"deepseek"}, Model: "deepseek-flash", UpstreamModel: "deepseek-flash", Host: "deepseek"}, "one"},
		{Responses, Target{Providers: []string{"openai"}, Model: "gpt-5-5", UpstreamModel: "gpt-5.5", Host: "openai"}, "two"},
		{Messages, Target{Providers: []string{"anthropic"}, Model: "claude-opus-5", UpstreamModel: "claude-opus-5", Host: "anthropic"}, "three"},
		{Gemini, Target{Providers: []string{"google"}, Model: "gemini-3-6-flash", UpstreamModel: "gemini-3.6-flash", Host: "google"}, "four"},
		{Responses, Target{Providers: []string{"acme"}, Model: "m", UpstreamModel: "m", Host: "openai"}, "off"},
	} {
		if got := p.Version(tc.shape, tc.target); got != tc.want {
			t.Errorf("%s to %s: version %q, want %q", tc.shape, tc.target.Host, got, tc.want)
		}
	}
}

// The server looks a version up on every request it serializes from canonical.
func TestVersion_NoAllocs(t *testing.T) {
	p := testPolyfill(t, "@deepseek", "alibaba/qwen3-coder*", "alibaba/qwen3-coder-next-480b-instruct-preview*@ollama-cloud", "acme", "acme/house-model")
	providers := []string{"acme", "other"}
	for name, tc := range map[string]struct {
		target Target
		want   Version
	}{
		"listed host":                       {Target{Host: "deepseek", BaseURL: "https://api.deepseek.com", Providers: providers, Model: "deepseek-flash", UpstreamModel: "deepseek-flash"}, "@deepseek"},
		"unlisted host at a listed address": {Target{Host: "my-deepseek", BaseURL: "https://user:pw@API.DeepSeek.com:443/v1", UpstreamModel: "deepseek-flash"}, "@deepseek"},
		"model prefix in an upstream name with capitals and punctuation": {
			Target{Host: "my-ollama", BaseURL: "https://ollama.com", Providers: providers, Model: "coder", UpstreamModel: "Qwen3_Coder.Next:480B-Instruct-Preview-2026.10.01-Q4_K_M"},
			"alibaba/qwen3-coder-next-480b-instruct-preview*@ollama-cloud"},
		"nothing listed": {Target{Host: "openai", BaseURL: "https://api.openai.com", UpstreamModel: "gpt-5"}, "default"},
	} {
		var got Version
		if n := testing.AllocsPerRun(100, func() { got = p.Version(ChatCompletions, tc.target) }); n != 0 {
			t.Errorf("%s: %v allocations per lookup, want 0", name, n)
		}
		if got != tc.want {
			t.Errorf("%s: version %q, want %q", name, got, tc.want)
		}
	}
}

func TestChoose(t *testing.T) {
	offered, err := define(definition{
		name:     "test",
		shapes:   []Shape{ChatCompletions, Responses},
		versions: []Version{"off", "on", "strict"},
		def:      "off",
		offered:  true,
		list:     []listed{{"@deepseek", "on"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		p     *Polyfill
		shape Shape
		host  string
		asked Version
		want  Version
		err   string // "" = no error
	}{
		{"no value, listed", offered, ChatCompletions, "deepseek", "", "on", ""},
		{"no value, not listed", offered, ChatCompletions, "openai", "", "off", ""},
		{"auto, listed", offered, ChatCompletions, "deepseek", "auto", "on", ""},
		{"auto, not listed", offered, Responses, "openai", "auto", "off", ""},
		{"the default over the list", offered, ChatCompletions, "deepseek", "off", "off", ""},
		{"the listed version elsewhere", offered, Responses, "openai", "on", "on", ""},
		{"a version no entry has", offered, ChatCompletions, "deepseek", "strict", "strict", ""},
		{"a version it does not have", offered, ChatCompletions, "deepseek", "maybe", "on", `version "maybe" is not one of`},
		{"another letter case", offered, ChatCompletions, "deepseek", "Strict", "on", `version "Strict" is not one of`},
		{"a shape it is not written for", offered, Gemini, "deepseek", "on", "off", `does not apply to the "gemini" shape`},
		{"auto in a shape it is not written for", offered, Gemini, "deepseek", "auto", "off", ""},
		{"not offered, a version it has", ReasoningField, ChatCompletions, "deepseek", ReasoningNone, ReasoningContentAlways, "cannot choose"},
		{"not offered, a version it does not have", ReasoningField, ChatCompletions, "deepseek", "maybe", ReasoningContentAlways, "cannot choose"},
		{"not offered, no value", ReasoningField, ChatCompletions, "deepseek", "", ReasoningContentAlways, ""},
		{"not offered, auto", ReasoningField, ChatCompletions, "deepseek", "auto", ReasoningContentAlways, ""},
		{"system_message is not offered", SystemMessage, ChatCompletions, "mistral", SystemInPlace, SystemAsUser, "cannot choose"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.p.Choose(tc.shape, Target{Host: tc.host, UpstreamModel: "m"}, tc.asked)
			if got != tc.want {
				t.Errorf("version %q, want %q", got, tc.want)
			}
			switch {
			case tc.err == "" && err != nil:
				t.Errorf("err = %v, want none", err)
			case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Errorf("err = %v, want one with %q", err, tc.err)
			}
		})
	}
}
