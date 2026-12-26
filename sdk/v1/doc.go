// Package v1 defines the relay's canonical protocol — the wire-neutral internal
// representation that all vendor adapters translate to and from.
//
// # What this package is
//
// This is the lowest layer in the relay's type hierarchy. It declares:
//   - Canonical request and response types (Request, Response).
//   - Discriminated union types for items (Item), parts (Part), tools (Tool),
//     and stream events (Event).
//   - The Translator interface that every vendor adapter must implement.
//   - Name and Registry for adapter registration.
//   - SSE framing helpers shared by all stream paths.
//
// # What this package is NOT
//
// This package knows nothing about specific vendors. It imports no
// adapters/* code and nothing from the relay server module. It is vendorable:
// external consumers can use the canonical types and Translator interface
// without pulling in any relay application code.
//
// # Design principles
//
// Symmetric input/output: items you receive in output[] can be spliced into the
// next request's input[] without transformation. No tool_call_id gymnastics.
//
// Typed discriminated unions: every polymorphic field uses a sealed interface.
// External packages cannot implement Item, Part, Tool, or Event, so type
// switches in adapters are exhaustive.
//
// No request-echo in responses: the Response carries only what was produced.
// Vendor adapters that require echo (e.g. OpenAI Responses) receive *Request
// explicitly through SerializeResponse.
//
// String-or-array input normalizes to array: wire allows "content": "hi" for
// terse single-text messages. Internal types always use []Part.
//
// Extensions envelope: anything vendor-specific that doesn't map cleanly across
// all vendors lives in extensions: map[string]json.RawMessage on Request and
// Response. No new top-level canonical field for vendor-specific features.
//
// Provider data: signed/encrypted vendor payloads (Anthropic thinking
// signatures, OpenAI encrypted_content) are carried on the relevant item as
// provider_data json.RawMessage. Round-tripped verbatim to the same vendor;
// dropped cross-vendor. Customers never construct it.
//
// # Tool calls that run in the background
//
// A FunctionCallOutput with StatusInProgress reports that a call still runs, so the model can go on without its result. Any call can be reported so; nothing on the tool says it. The caller, the harness that runs the tools, does this:
//
//   - The next request has an output for every FunctionCall of the last response: the final one, or one with StatusInProgress. More with StatusInProgress can follow as progress, then one with StatusCompleted, StatusFailed or StatusIncomplete (stopped) ends the call. Each is a new item, sent once; calls end in any order.
//   - Request.Input only grows, and a call and all its outputs stay in it while the call runs. Outputs and messages of the user come in any order between two responses, from the turn that holds the first Status on; earlier turns are sent as they stand, except that Claude's native form puts the outputs of every turn first.
//   - On FinishReasonWaiting it sends nothing until a call or the user has news.
//   - AsyncToolsPlaceholder in the system prompt is recommended: it becomes a paragraph that explains slow calls to the model.
//
// Request.Validate finds a history that breaks these rules, and RunningCalls the calls that run.
//
// Relay, or a client that calls a vendor directly, writes the reports in a form for the model the request reaches (AsyncTools), so one history works for every model and the model can change while calls run. The same history gives the same messages every time: a harness that only appends keeps the prompt cache, but news after a response without text or a call can change what was sent for the turn before it. Another model starts without one, and another form changes what was already sent, so that is paid for once more.
//
// Relay v0.33.0 is the first that knows the reports. An earlier one ignores the status without an error, and the model takes the output of a running call for its result.
package v1
