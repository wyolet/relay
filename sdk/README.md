# Wyolet Relay Go SDK

`github.com/wyolet/relay/sdk` is the Go client for [Wyolet Relay](https://github.com/wyolet/relay). You build one canonical request and send it through a relay or straight to a provider. The module also holds relay's canonical protocol, the vendor translators and the public model catalog, so you can use it without running a relay.

```bash
go get github.com/wyolet/relay/sdk@latest
```

Requires Go 1.27 or later.

## Modes

`client.ForMode` picks where a call goes:

| Mode | The call goes to | Relay records it |
|---|---|---|
| `proxy` | Relay, with your relay key | yes, as a routed request |
| `telemetry` | the provider, with your provider key | yes, reported over OTLP with your relay key |
| `direct` | the provider, with your provider key | no |

The mode comes from `client.WithMode`, then `WR_MODE`. Without either, the client uses `proxy` when `WR_BASE_URL` and `WR_API_KEY` are set and `direct` otherwise. Telemetry is never chosen by default. In `telemetry` and `direct` mode, the model reference is resolved against the catalog embedded in the SDK, and the provider key is read from `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` or `GEMINI_API_KEY`.

```go
c, err := client.ForMode("gpt-4o")
if err != nil {
	log.Fatal(err)
}
defer c.Close() // in telemetry mode, sends the calls still queued

resp, err := c.Generate(ctx, &v1.Request{
	Input: []v1.Item{&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "Hello"}}}},
})
if err != nil {
	log.Fatal(err)
}
if cost, ok := resp.Cost(); ok { // priced from the catalog; not set in proxy mode
	fmt.Printf("cost: $%.6f\n", cost)
}
```

In `telemetry` and `direct` mode, `Models` and `Catalog` read the latest release from `https://catalog.wyolet.com`. Set `WR_CATALOG_URL` to use another catalog server, or to `off` to use only the embedded catalog.

## Sessions

`SessionConfig` names the session a request belongs to, and relay reports cost, cache use and turns per session. Make the id once per session, store it, and send it with every request:

```go
sessionID := client.NewSessionID() // once per session; store it with the conversation

resp, err := c.Generate(ctx, &v1.Request{
	Input:         history,
	SessionConfig: &v1.SessionConfig{ID: sessionID, LastMessageID: previousResponseID},
})
```

- A repeated id continues the old session. The client never sets one by itself.
- The same id in another account is another session, and a relay key and an inference token of one user can run in different accounts.
- Without `LastMessageID`, relay looks for the turn a request continues from among the 20 turns before it.
- Relay stores `SessionConfig` with payload logging off too, so put nothing sensitive in it. An admin can [erase](https://docs.wyolet.com/concepts/payload-logging#erasing-captured-bodies) titles and metadata. None of it reaches a provider.

The [Go SDK guide](https://docs.wyolet.com/go-sdk#sessions) has the whole example.

## Async tool calls

A model that calls a slow tool does not have to wait for it. Your harness, the program that runs the tools, reports what happens to each call, and relay or a client that calls a provider directly turns the reports into a form the model understands. Any call can become one that runs in the background: nothing on the tool says so, and you decide while it runs.

Needs SDK v0.9.0 and, for calls through relay, relay v0.33.0. **An earlier relay ignores the new fields and does not refuse them**, so the model reads the report of a running call as its result.

### What to send

A call has one or more outputs (`v1.FunctionCallOutput`), each a new item at the end of the history:

| When | Append | `Status` |
|---|---|---|
| The call ended before you send the next request | its output | `v1.StatusCompleted`, or empty |
| It still runs | an output; what it has printed so far is optional | `v1.StatusInProgress` |
| You want the model to know how it goes | another output, with `RunningSeconds`, `SilentSeconds` and what it has printed so far, or the last lines of it | `v1.StatusInProgress` |
| It ended | its real output | `v1.StatusCompleted` or `v1.StatusFailed` |
| It was stopped, or was lost in a restart | what is known of it | `v1.StatusIncomplete` |

- **The next request has an output for every call of the last reply.** Wait a few seconds at most, so that quick calls can end, and report the rest as running. That holds for any finish reason; a call you do not run gets `v1.StatusFailed`.
- **Say each thing once.** A call without news needs nothing in a request.
- **One final output per call**, and nothing after it. The last three rows can come many requests later, and calls can end in any order.
- **Append only, and keep a call with all its outputs in the history while it runs.** An output whose call is gone is refused. To shorten a history, take out calls whose result the model has already had, each with all of its outputs.
- **Outputs and messages of the user can come in any order** between two replies. This holds from the turn with the first `Status` on; earlier turns are sent as they stand, except that Claude's native form puts the outputs of every turn first. When one arrives while a request is under way, append it after that reply.

Write `v1.AsyncToolsPlaceholder` in the system prompt where the model should read how slow calls work. It is replaced by a paragraph on its way to the model. Without it nothing is added; using it is recommended.

### What comes back

| `FinishReason` | Do |
|---|---|
| `v1.FinishReasonToolCalls` | Start the calls and send the next request with an output for each. |
| `v1.FinishReasonWaiting` | The turn is over and at least one call still runs. Show the text if there is any; `Output` can be empty. **Send nothing until there is news**: an output of a call, or a message of the user. |
| `v1.FinishReasonStop` | The turn is over and nothing runs. |

The other reasons mean what they always do, also while a call runs. Nothing is sent on its own: when to report progress is up to you, and each report you send is a request that the model answers.

### A harness

```go
type harness struct {
	client  *client.Client
	model   string
	tools   *v1.ToolsConfig
	run     func(ctx context.Context, call *v1.FunctionCall) (string, error)
	quick   time.Duration // how long calls may hold up the model, for example 3 seconds
	report  time.Duration // how often the model hears that a call still runs; 0 for never
	news    chan v1.Item  // buffered: later outputs of calls, and messages of the user
	history []v1.Item     // only ever appended to
}

// converse sends requests until the model has ended its turn and no call runs.
func (h *harness) converse(ctx context.Context) error {
	for {
		for len(h.news) > 0 {
			h.history = append(h.history, <-h.news)
		}
		resp, err := h.client.Generate(ctx, &v1.Request{
			Model:        v1.ModelRefs{h.model},
			Instructions: "You are a coding agent.\n\n" + v1.AsyncToolsPlaceholder,
			Tools:        h.tools,
			Input:        h.history,
		})
		if err != nil {
			return err
		}
		h.history = append(h.history, resp.Output...) // can be empty
		var calls []*v1.FunctionCall
		for _, item := range resp.Output {
			if call, ok := item.(*v1.FunctionCall); ok {
				calls = append(calls, call)
			}
		}
		h.history = append(h.history, h.firstOutputs(ctx, calls)...)

		if len(calls) == 0 && len(h.news) == 0 {
			if len(v1.RunningCalls(h.history)) == 0 {
				return nil
			}
			select { // FinishReasonWaiting: send nothing until a call or the user has news
			case item := <-h.news:
				h.history = append(h.history, item)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// firstOutputs starts calls and returns one output for each: the final one if the call ends within h.quick, else one that says it runs. Progress and the final output of such a call follow on h.news.
func (h *harness) firstOutputs(ctx context.Context, calls []*v1.FunctionCall) []v1.Item {
	began := time.Now()
	ended := make([]chan *v1.FunctionCallOutput, len(calls))
	for i, call := range calls {
		ended[i] = make(chan *v1.FunctionCallOutput, 1)
		go func() {
			text, err := h.run(ctx, call)
			out := &v1.FunctionCallOutput{CallID: call.CallID, Status: v1.StatusCompleted, Output: text}
			if err != nil {
				out.Status, out.Output = v1.StatusFailed, text+"\n"+err.Error()
			}
			out.RunningSeconds = new(int(time.Since(began).Seconds()))
			ended[i] <- out
		}()
	}
	quick, cancel := context.WithTimeout(ctx, h.quick)
	defer cancel()
	var outputs []v1.Item
	for i, call := range calls {
		select {
		case out := <-ended[i]:
			outputs = append(outputs, out)
		case <-quick.Done():
			outputs = append(outputs, &v1.FunctionCallOutput{CallID: call.CallID, Status: v1.StatusInProgress})
			go func() {
				reports := time.Tick(h.report)
				for {
					select {
					case out := <-ended[i]:
						h.news <- out
						return
					case <-reports:
						h.news <- &v1.FunctionCallOutput{CallID: call.CallID, Status: v1.StatusInProgress, RunningSeconds: new(int(time.Since(began).Seconds()))}
					}
				}
			}()
		}
	}
	return outputs
}
```

```go
h := &harness{
	client: client.Relay("https://relay.example.com", "relay-key"),
	model:  "claude-sonnet-5-5",
	tools: &v1.ToolsConfig{Definitions: v1.Tools{&v1.FunctionTool{
		Name:        "shell",
		Description: "Runs a shell command.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}`),
	}}},
	run:    run, // your code; call.Arguments is JSON that fits Parameters
	quick:  3 * time.Second,
	report: 5 * time.Minute,
	news:   make(chan v1.Item, 64),
}
```

A message of the user goes on `news` too. Send progress only from the goroutine that passes on the final output, as above, and not from `run`: there it could follow the final output of a call that ended within `quick`, and be refused. `converse` returns when the turn is over and nothing runs; call it again once the next message of the user is on `news`.

With `client.Relay`, `model` can change between any two requests, also while calls run. A client of `client.ForMode` or `client.For` keeps the model it was built with and ignores `Request.Model`.

A request that failed can be sent again as it is, because relay keeps nothing between requests.

After a restart, compare the calls the history has as running with the processes that are alive:

```go
for _, call := range v1.RunningCalls(history) {
	if alive[call.CallID] {
		continue
	}
	history = append(history, &v1.FunctionCallOutput{
		CallID: call.CallID,
		Status: v1.StatusIncomplete,
		Output: "The process was gone after a restart.",
	})
}
```

A crash can also leave a call with no output at all, which is not in `v1.RunningCalls`. `v1.CheckHistory` finds it as `v1.CallWithoutOutput`, and it needs an output too.

`v1.Request.Validate` returns what relay would refuse, before you send it: a wrong value, or, once an output has a `Status` or `AsyncTools` is set, a call without an output, an output after the final one, or an output without its call. The last three are a `v1.HistoryFinding`. A client that calls a provider directly runs it on every request; through relay the same mistake is an `*client.APIError` with status 400.

### What the model gets

Leave the form to the default, `v1.AsyncToolsAuto`. Today it is the fallback for every model, the form that was measured.

| Form | Models | Running | Progress and final output |
|---|---|---|---|
| `v1.AsyncToolsFallback` | all | an ordinary tool result that says the call runs | messages with the role `user` that name the call and say that they come from the program that runs the tools |
| `v1.AsyncToolsNative` | Claude models that take it, on the Messages API | a tool result with Anthropic's status `running` | more tool results for the same call |
| `v1.AsyncToolsNative` | GPT-6 and later, on OpenAI's Responses API | an output of a call marked `async: true` | more outputs for the same call |

`client.WithAsyncTools(form)` sets the form for every request of a client, and `Request.RequestConfig` for one request. Before you choose `v1.AsyncToolsNative`:

- Its wording and quality have not been measured. On OpenAI, a second output for a call was accepted in a small probe, and a smaller model may start a running command again. On Claude, the paragraph for the system prompt, what it says about waiting, and the line that asks Claude to answer the user first are all unmeasured.
- Where there is no native form, the request gets the fallback, and `Warnings()` of the response or stream has one named `async_tools` with the reason.
- With Claude, a request that requires a tool call can come back with `v1.FinishReasonWaiting` and no call, because Claude can choose to wait. A tool must also stay in the request once a call of it has been reported as running.
- It is not for organizations that Anthropic has configured for HIPAA: async tools are not available to them.

### What the prompt cache depends on

The same history always gives the same messages, so while you only append, each request begins like the one before it. These change what was already sent, and the next request pays once more for everything from that place on:

- another model: it starts without a cache, but no call or output is lost;
- another form, on the request or in the client, or with `v1.AsyncToolsNative` a failover to a host that has none;
- with `v1.AsyncToolsNative` on Claude, more news of a call after a reply that had neither text nor a call: the outputs around it are sent as one;
- the first `Status` after a reply that had neither text nor a call: the turn before that reply was sent without one, and is now put in order and, in the fallback, quoted;
- an edit to the system prompt, the tools or an earlier item, taking out a call included.

Choose a form once per session. If calls run longer than the cache lives, ask for a longer lifetime with `CacheConfig.TTL`.

The [API reference](https://docs.wyolet.com/reference/inference-api#async-tool-calls) shows the same on the wire.

## Packages

| Package | Contents |
|---|---|
| `client` | `ForMode`, `Relay`, `RelayWS`, `For`, and explicit `OpenAI` / `Anthropic` / `Gemini` constructors; `Generate`, `GenerateStream`, `Cost`; `NewSessionID` |
| `v1` | the canonical request, response and stream event types, and the `Translator` interface |
| `adapters/openai`, `adapters/anthropic`, `adapters/gemini` | translators between each vendor's wire shapes and `v1` |
| `catalog`, `catalogsource` | the embedded catalog, model reference resolution, per-binding cost; loading newer catalog releases |
| `telemetry` | the OTLP emitter used by `telemetry` mode (OpenTelemetry GenAI conventions) |
| `provider`, `host`, `model` | read-only catalog discovery views |

## Stability

The SDK is v0: its API may change between minor versions. Releases are tagged `sdk/vX.Y.Z` in the relay repository.

The module imports nothing from the relay server module, so it can be vendored on its own.

## Documentation

- [Go SDK guide](https://docs.wyolet.com/go-sdk)
- [API reference on pkg.go.dev](https://pkg.go.dev/github.com/wyolet/relay/sdk)
- License: [Apache License 2.0](https://github.com/wyolet/relay/blob/main/LICENSE)
