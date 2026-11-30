package client

import (
	"fmt"

	"github.com/wyolet/relay/sdk/adapters/openai"
	v1 "github.com/wyolet/relay/sdk/v1"
	"github.com/wyolet/relay/sdk/wirerules"
)

// WithWireRules sets the wire rules requests are serialized under, replacing the ones the client picked from sdk/wirerules: a Chat Completions client built by For takes the row of its catalog host, else of its base URL's host; one built by OpenAI or New takes the row of its base URL's host. Use it for an address the table cannot know, such as a self-hosted Ollama; v1.WireRules{} sends the shape as defined. Non-zero rules on a translator that does not implement v1.WireRulesSerializer fail every call.
func WithWireRules(rules v1.WireRules) Option { return func(c *Client) { c.wireRules = rules } }

// chatCompletionsWireRules returns the sdk/wirerules row for hostName, else for baseURL's host, when t speaks Chat Completions; zero for any other shape, since the table holds Chat Completions rules only.
func chatCompletionsWireRules(t v1.Translator, hostName, baseURL string) v1.WireRules {
	switch t.(type) {
	case openai.CCTranslator, *openai.CCTranslator:
	default:
		return v1.WireRules{}
	}
	if rules := wirerules.ChatCompletionsByHostName(hostName); rules != (v1.WireRules{}) {
		return rules
	}
	return wirerules.ChatCompletionsByBaseURL(baseURL)
}

// serializeRequest serializes req through the client's translator under its wire rules; zero rules take the plain SerializeRequest.
func (c *Client) serializeRequest(req *v1.Request) ([]byte, error) {
	if c.wireRules == (v1.WireRules{}) {
		return c.translator.SerializeRequest(req)
	}
	rs, ok := c.translator.(v1.WireRulesSerializer)
	if !ok {
		return nil, fmt.Errorf("translator %T does not apply wire rules", c.translator)
	}
	return rs.SerializeRequestWithRules(req, c.wireRules)
}
