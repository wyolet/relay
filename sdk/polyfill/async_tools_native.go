package polyfill

import (
	"slices"

	v1 "github.com/wyolet/relay/sdk/v1"
)

const (
	// AsyncToolsOffered says that the model takes its vendor's own form of async tool calls on the host.
	AsyncToolsOffered Version = "offered"
	// AsyncToolsNotOffered says that it does not.
	AsyncToolsNotOffered Version = "not_offered"
	// AsyncToolsUnknown is the answer where the list has no entry: nobody has seen the form work there, or fail.
	AsyncToolsUnknown Version = "unknown"
)

// AsyncToolsSupport lists where a vendor's own form of async tool calls works. It states a fact, so a request cannot choose, and holds whichever side writes the form: relay, or a client that speaks the vendor's shape itself.
var AsyncToolsSupport = mustDefine(definition{
	name:     "async_tools_support",
	shapes:   []Shape{Responses, Messages},
	versions: []Version{AsyncToolsUnknown, AsyncToolsOffered, AsyncToolsNotOffered},
	def:      AsyncToolsUnknown,
	list: []listed{
		// GPT-6 Astra and later: https://developers.openai.com/api/docs/guides/async-tool-calling
		{"openai@openai", AsyncToolsNotOffered},
		{"openai/gpt-*@openai", AsyncToolsOffered},
		{"openai/gpt-3*@openai", AsyncToolsNotOffered},
		{"openai/gpt-4*@openai", AsyncToolsNotOffered},
		{"openai/gpt-5*@openai", AsyncToolsNotOffered},
		{"openai/gpt-audio*@openai", AsyncToolsNotOffered},
		{"openai/gpt-realtime*@openai", AsyncToolsNotOffered},
		{"openai/gpt-oss*@openai", AsyncToolsNotOffered},

		// The models of each platform: https://platform.claude.com/docs/en/agents-and-tools/tool-use/async-tools#availability
		{"anthropic/claude-*@anthropic", AsyncToolsOffered},
		{"anthropic/claude-3*@anthropic", AsyncToolsNotOffered},
		{"anthropic/claude-opus-4*@anthropic", AsyncToolsNotOffered},
		{"anthropic/claude-opus-4-8*@anthropic", AsyncToolsOffered},
		{"anthropic/claude-sonnet-4*@anthropic", AsyncToolsNotOffered},
		{"anthropic/claude-haiku-4*@anthropic", AsyncToolsNotOffered},

		// Google Cloud has the same models as Anthropic's own API.
		{"anthropic/claude-*@google-vertex", AsyncToolsOffered},
		{"anthropic/claude-3*@google-vertex", AsyncToolsNotOffered},
		{"anthropic/claude-opus-4*@google-vertex", AsyncToolsNotOffered},
		{"anthropic/claude-opus-4-8*@google-vertex", AsyncToolsOffered},
		{"anthropic/claude-sonnet-4*@google-vertex", AsyncToolsNotOffered},
		{"anthropic/claude-haiku-4*@google-vertex", AsyncToolsNotOffered},

		// Bedrock gets a new model's async tools later than the model, so its models are named one by one. "-20*" is a dated version.
		{"anthropic/claude-*@amazon-bedrock", AsyncToolsNotOffered},
		{"anthropic/claude-fable-5@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-fable-5-20*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-fable-5-1*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-mythos-5@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-mythos-5-20*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-mythos-5-1*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-opus-4-8*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-opus-5@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-opus-5-20*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-opus-5-5*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-sonnet-5@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-sonnet-5-20*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-sonnet-5-5*@amazon-bedrock", AsyncToolsOffered},
		{"anthropic/claude-haiku-5-5*@amazon-bedrock", AsyncToolsOffered},
	},
})

// vendorHosts are the vendors' own hosts for the shapes with an async form of their own.
var vendorHosts = map[Shape]string{Responses: "openai", Messages: "anthropic"}

// AsyncToolsAccepted reports whether a request that a client wrote in shape with the vendor's own form of async tool calls can go to t as it is: the model takes the form on the vendor's own host, and AsyncToolsSupport does not say that t's host lacks it. A host without an entry is given the benefit of the doubt here, unlike in AsyncToolsForm: relay does not write a form nobody has seen work there, and does not refuse a client that sends it.
func AsyncToolsAccepted(shape Shape, t Target) bool {
	if AsyncToolsSupport.Version(shape, t) == AsyncToolsNotOffered {
		return false
	}
	t.Host, t.BaseURL = vendorHosts[shape], ""
	return AsyncToolsSupport.Version(shape, t) == AsyncToolsOffered
}

// nativeAsyncTools are the shapes whose adapter writes the vendor's own form.
var nativeAsyncTools = []Shape{Responses, Messages}

// WaitTool is the name of the tool that the native form of Messages declares beside the caller's own. Anthropic fixes the name and refuses two tools that share one.
const WaitTool = "wait"

// DeclaresWaitTool reports whether req, sent in the native form of shape, declares WaitTool: whenever it has tools, also before any call runs, because adding the tool later breaks the prompt cache.
func DeclaresWaitTool(shape Shape, req *v1.Request) bool {
	return shape == Messages && req.Tools != nil && len(req.Tools.Definitions) > 0
}

// NoNativeReason says why a request that asked for the native form of async tool calls gets the fallback.
type NoNativeReason string

const (
	// NoNativeInShape: no native form is written in the wire shape the model is called in.
	NoNativeInShape NoNativeReason = "unsupported_by_shape"
	// NoNativeForModel: the model does not take the form on this host.
	NoNativeForModel NoNativeReason = "unsupported_by_model"
	// NoNativeKnown: AsyncToolsSupport has no entry for the model on this host.
	NoNativeKnown NoNativeReason = "not_known_on_host"
	// NoNativeToolName: the request defines a tool named WaitTool itself.
	NoNativeToolName NoNativeReason = "tool_name_taken"
)

// Warning is the text that tells the caller of the fallback and of r. Relay and the SDK's client both report it, so it reads the same on every path.
func (r NoNativeReason) Warning() string {
	return "async_tools=" + string(AsyncToolsText) + "; reason=" + string(r)
}

// AsyncToolsForm returns the form that the outputs of running calls get when req is sent in shape to t: AsyncToolsText or AsyncToolsNative. The request's own choice wins over the list AsyncTools; where the native form is not written or not known to work the answer is AsyncToolsText, with the reason when the request asked for native.
func AsyncToolsForm(shape Shape, t Target, req *v1.Request) (Version, NoNativeReason) {
	var asked v1.AsyncTools
	if c := req.RequestConfig; c != nil && c.Translation != nil {
		asked = c.Translation.AsyncTools
	}
	forced := asked == v1.AsyncToolsNative
	if form, _ := AsyncTools.Choose(shape, t, Version(asked)); form != AsyncToolsNative && !forced {
		return AsyncToolsText, ""
	}
	reason := noNative(shape, t, req)
	switch {
	case reason == "":
		return AsyncToolsNative, ""
	case !forced:
		return AsyncToolsText, ""
	}
	return AsyncToolsText, reason
}

// noNative returns why req, sent in shape to t, cannot get the native form, "" when it can.
func noNative(shape Shape, t Target, req *v1.Request) NoNativeReason {
	if !slices.Contains(nativeAsyncTools, shape) {
		return NoNativeInShape
	}
	switch AsyncToolsSupport.Version(shape, t) {
	case AsyncToolsOffered:
		if shape == Messages && definesTool(req, WaitTool) {
			return NoNativeToolName
		}
		return ""
	case AsyncToolsNotOffered:
		return NoNativeForModel
	}
	return NoNativeKnown
}

func definesTool(req *v1.Request, name string) bool {
	return req.Tools != nil && slices.ContainsFunc(req.Tools.Definitions, func(tool v1.Tool) bool {
		f, ok := tool.(*v1.FunctionTool)
		return ok && f.Name == name
	})
}
