package client

import (
	"fmt"

	"github.com/wyolet/relay/sdk/adapters/anthropic"
	"github.com/wyolet/relay/sdk/adapters/openai"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
	"github.com/wyolet/relay/sdk/wirerules"
)

// WithWireRules sets the wire rules requests are serialized under, replacing what polyfill.SystemMessage, polyfill.ReasoningField, polyfill.UserTurn, polyfill.CacheLifetime and polyfill.SystemPrompt say for each request's model, and no other polyfill: a Chat Completions, Responses or Anthropic Messages client built by For looks them up by its catalog host and its base URL, one built by OpenAI, OpenAIResponses, Anthropic or New by its base URL. Use it for an address the lists cannot know, such as a self-hosted Ollama or a gateway in front of Anthropic; v1.WireRules{} sends the shape as defined. Non-zero rules on a translator that does not implement v1.WireRulesSerializer fail every call.
func WithWireRules(rules v1.WireRules) Option {
	return func(c *Client) { c.wireRules, c.wireRulesSet = rules, true }
}

// shapeOf returns the shape t speaks, "" for one the client has no wire rules for.
func shapeOf(t v1.Translator) polyfill.Shape {
	switch t.(type) {
	case openai.CCTranslator, *openai.CCTranslator:
		return polyfill.ChatCompletions
	case openai.ResponsesTranslator, *openai.ResponsesTranslator:
		return polyfill.Responses
	case anthropic.AnthropicTranslator, *anthropic.AnthropicTranslator:
		return polyfill.Messages
	}
	return ""
}

// targetFor is what the client knows of where a request for model goes. The catalog's names for the model count only while its upstream name is the one sent.
func (c *Client) targetFor(model string) polyfill.Target {
	t := polyfill.Target{UpstreamModel: model, Host: c.target.host, BaseURL: c.baseURL}
	if b := &c.target.binding; b.Name == model {
		t.Providers, t.Model = b.Providers, b.MetadataName
	}
	return t
}

// serializeRequest serializes req through the client's translator under the rules WithWireRules set, else those of sdk/wirerules for req's first model; zero rules take the plain SerializeRequest.
func (c *Client) serializeRequest(req *v1.Request) ([]byte, error) {
	rules := c.wireRules
	if !c.wireRulesSet {
		var model string
		if len(req.Model) > 0 {
			model = req.Model[0]
		}
		req, rules = v1.ApplyCanonicalRules(req, wirerules.For(shapeOf(c.translator), c.targetFor(model)))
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
