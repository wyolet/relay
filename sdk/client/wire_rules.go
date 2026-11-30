package client

import (
	"fmt"

	"github.com/wyolet/relay/sdk/adapters/openai"
	v1 "github.com/wyolet/relay/sdk/v1"
	"github.com/wyolet/relay/sdk/wirerules"
)

// WithWireRules sets the wire rules requests are serialized under, replacing the ones the client picks from sdk/wirerules for each request's model: a Chat Completions client built by For takes the row of its catalog host, else of its base URL's host; one built by OpenAI or New takes the row of its base URL's host. Use it for an address the table cannot know, such as a self-hosted Ollama; v1.WireRules{} sends the shape as defined. Non-zero rules on a translator that does not implement v1.WireRulesSerializer fail every call.
func WithWireRules(rules v1.WireRules) Option {
	return func(c *Client) { c.wireRules, c.wireRulesSet = rules, true }
}

// chatCompletionsWireRules returns the sdk/wirerules row for model at hostName, else at baseURL's host, when t speaks Chat Completions; zero for any other shape, since the table holds Chat Completions rules only.
func chatCompletionsWireRules(t v1.Translator, hostName, baseURL, model string) v1.WireRules {
	switch t.(type) {
	case openai.CCTranslator, *openai.CCTranslator:
	default:
		return v1.WireRules{}
	}
	return wirerules.ChatCompletions(hostName, baseURL, model)
}

// serializeRequest serializes req through the client's translator under the rules WithWireRules set, else the table's rules for req's first model; zero rules take the plain SerializeRequest.
func (c *Client) serializeRequest(req *v1.Request) ([]byte, error) {
	rules := c.wireRules
	if !c.wireRulesSet {
		var model string
		if len(req.Model) > 0 {
			model = req.Model[0]
		}
		rules = chatCompletionsWireRules(c.translator, c.target.host, c.baseURL, model)
	}
	if rules == (v1.WireRules{}) {
		return c.translator.SerializeRequest(req)
	}
	rs, ok := c.translator.(v1.WireRulesSerializer)
	if !ok {
		return nil, fmt.Errorf("translator %T does not apply wire rules", c.translator)
	}
	return rs.SerializeRequestWithRules(req, rules)
}
