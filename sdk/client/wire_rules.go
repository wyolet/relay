package client

import (
	"fmt"

	"github.com/wyolet/relay/sdk/adapters/anthropic"
	"github.com/wyolet/relay/sdk/adapters/gemini"
	"github.com/wyolet/relay/sdk/adapters/openai"
	"github.com/wyolet/relay/sdk/polyfill"
	v1 "github.com/wyolet/relay/sdk/v1"
	"github.com/wyolet/relay/sdk/wirerules"
)

// WithWireRules sets the wire rules requests are serialized under, replacing what polyfill.SystemMessage, polyfill.ReasoningField, polyfill.UserTurn, polyfill.CacheLifetime and polyfill.SystemPrompt say for each request's model, and no other polyfill (rules.AsyncToolsNative is ignored, a request's TranslationConfig decides it): a Chat Completions, Responses or Anthropic Messages client built by For looks them up by its catalog host and its base URL, one built by OpenAI, OpenAIResponses, Anthropic or New by its base URL. Use it for an address the lists cannot know, such as a self-hosted Ollama or a gateway in front of Anthropic; v1.WireRules{} sends the shape as defined. Non-zero rules on a translator that does not implement v1.WireRulesSerializer fail every call.
func WithWireRules(rules v1.WireRules) Option {
	return func(c *Client) { c.wireRules, c.wireRulesSet = rules, true }
}

// shapeOf returns the shape t speaks, "" for canonical and for a translator of the caller's own.
func shapeOf(t v1.Translator) polyfill.Shape {
	switch t.(type) {
	case openai.CCTranslator, *openai.CCTranslator:
		return polyfill.ChatCompletions
	case openai.ResponsesTranslator, *openai.ResponsesTranslator:
		return polyfill.Responses
	case anthropic.AnthropicTranslator, *anthropic.AnthropicTranslator:
		return polyfill.Messages
	case gemini.GeminiTranslator, *gemini.GeminiTranslator:
		return polyfill.Gemini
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

// speaksCanonical reports whether the client sends requests to relay in canonical, which translates them itself.
func (c *Client) speaksCanonical() bool {
	switch c.translator.(type) {
	case v1.IdentityTranslator, *v1.IdentityTranslator:
		return true
	}
	return false
}

// serializeRequest serializes req through the client's translator and returns the one that reads the response to it. For a vendor's shape it first does what relay does with a canonical request: it refuses what v1.Request.Validate refuses and writes the outputs of running calls and v1.AsyncToolsPlaceholder in the form of polyfill.AsyncToolsForm. The rules are those WithWireRules set, else those of sdk/wirerules for req's first model; zero rules take the plain SerializeRequest. The warnings say where the body is not what req asked for.
func (c *Client) serializeRequest(req *v1.Request) (body []byte, reader v1.Translator, warnings []string, err error) {
	if c.speaksCanonical() {
		body, err = c.serializeWithRules(req, c.wireRules)
		return body, c.translator, nil, err
	}
	if err := req.Validate(); err != nil {
		return nil, nil, nil, err
	}
	var model string
	if len(req.Model) > 0 {
		model = req.Model[0]
	}
	shape, target := shapeOf(c.translator), c.targetFor(model)
	form, noNative := polyfill.AsyncToolsForm(shape, target, req)
	if noNative != "" {
		warnings = []string{noNative.Warning()}
	}
	rules := c.wireRules
	if !c.wireRulesSet {
		rules = wirerules.For(shape, target)
	}
	rules.AsyncToolsNative = form == polyfill.AsyncToolsNative
	reader = v1.TranslatorFor(c.translator, req, rules)
	req = polyfill.WriteAsyncTools(req, shape, form)
	if !c.wireRulesSet {
		req, rules = v1.ApplyCanonicalRules(req, rules)
	}
	body, err = c.serializeWithRules(req, rules)
	return body, reader, warnings, err
}

func (c *Client) serializeWithRules(req *v1.Request, rules v1.WireRules) ([]byte, error) {
	if rules == (v1.WireRules{}) {
		return c.translator.SerializeRequest(req)
	}
	rs, ok := c.translator.(v1.WireRulesSerializer)
	if !ok {
		return nil, fmt.Errorf("translator %T does not apply wire rules", c.translator)
	}
	return rs.SerializeRequestWithRules(req, rules)
}
