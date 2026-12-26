// Package policytest holds the model references no policy accepts, for the tests of every place a policy is written or read. It holds data only: each test drives its own surface.
package policytest

// RefusedRef is a model reference and the text it is refused with.
type RefusedRef struct {
	Ref, Err string
}

// Malformed returns the references the grammar itself refuses.
func Malformed() []RefusedRef {
	return []RefusedRef{
		{"", `modelref: empty ref`},
		{" ", `modelref " ": provider has no slug-compatible characters`},
		{"/", `modelref "/": leading / — provider is required`},
		{"/foo", `modelref "/foo": leading / — provider is required`},
		{"anthropic/", `modelref "anthropic/": trailing / requires a model`},
		{"anthropic/@bedrock", `modelref "anthropic/@bedrock": trailing / requires a model`},
		{"anthropic/...", `modelref "anthropic/...": model has no slug-compatible characters`},
		{"@", `modelref "@": trailing @ requires a host`},
		{"anthropic@", `modelref "anthropic@": trailing @ requires a host`},
		{"anthropic/claude@", `modelref "anthropic/claude@": trailing @ requires a host`},
		{"@bedrock@vertex", `modelref "@bedrock@vertex": more than one @ — a ref names at most one host`},
		{"anthropic/claude@bedrock@vertex", `modelref "anthropic/claude@bedrock@vertex": more than one @ — a ref names at most one host`},
		{"*", `modelref "*": provider has no slug-compatible characters`},
		{"*/gpt-4o", `modelref "*/gpt-4o": provider has no slug-compatible characters`},
		{"@*", `modelref "@*": host has no slug-compatible characters`},
		{"anthropic/claude@*", `modelref "anthropic/claude@*": host has no slug-compatible characters`},
		{"anthropic/**", `modelref "anthropic/**": model has no slug-compatible characters`},
		{"anthropic/claude-*", `modelref "anthropic/claude-*": model "claude-*" contains *: refs take no patterns; leave the model out to match every one`},
		{"anthropic/claude-*@bedrock", `modelref "anthropic/claude-*@bedrock": model "claude-*" contains *: refs take no patterns; leave the model out to match every one`},
		{"anthropic/cl*ude", `modelref "anthropic/cl*ude": model "cl*ude" contains *: refs take no patterns; leave the model out to match every one`},
		{"anthropic/claude@aws-*", `modelref "anthropic/claude@aws-*": host "aws-*" contains *: refs take no patterns; leave the host out to match every one`},
		{"@bed*rock", `modelref "@bed*rock": host "bed*rock" contains *: refs take no patterns; leave the host out to match every one`},
		{"open*", `modelref "open*": provider "open*" contains *: refs take no patterns; leave the provider out to match every one`},
	}
}

// NamingAHost returns well-formed references a policy refuses because they name a host. Err is what the policy's own validation says; the names are ones a test's catalog can serve.
func NamingAHost() []RefusedRef {
	const namesHost = ` names a host; a policy names a provider or a provider's model, and its pools decide the hosts`
	return []RefusedRef{
		{"@cloud", `models entry "@cloud"` + namesHost},
		{"openai@cloud", `models entry "openai@cloud"` + namesHost},
		{"openai/gpt-4o@cloud", `models entry "openai/gpt-4o@cloud"` + namesHost},
	}
}
