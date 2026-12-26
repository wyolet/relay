package client_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/wyolet/relay/sdk/client"
	v1 "github.com/wyolet/relay/sdk/v1"
)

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

// The harness with one tool, for a relay.
func ExampleRelay_asyncTools() {
	var run func(ctx context.Context, call *v1.FunctionCall) (string, error)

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
	h.news <- &v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "Check the code."}}}
	if err := h.converse(context.Background()); err != nil {
		log.Fatal(err)
	}
}

// A harness starts two slow calls, passes on a message of the user while they run, and reports their outputs in the order they end. The user then asks for something else.
func ExampleClient_Generate_asyncTools() {
	ended := map[string]chan string{"test": make(chan string, 1), "lint": make(chan string, 1)}
	news := make(chan v1.Item, 16)

	relay := httptest.NewServer(scriptedRelay([]relayTurn{
		{reply: `{"type":"function_call","call_id":"c1","name":"test","arguments":"{}"},{"type":"function_call","call_id":"c2","name":"lint","arguments":"{}"}`},
		{reply: `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Both are running."}]}`, then: func() { ended["lint"] <- "no issues" }},
		{then: func() {
			news <- &v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "How is it going?"}}}
		}},
		{reply: `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The linter is done, the tests still run."}]}`, then: func() { ended["test"] <- "228 passed" }},
		{reply: `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"All good."}]}`},
		{reply: `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The tests take four minutes."}]}`},
	}))
	defer relay.Close()

	h := &harness{
		client: client.Relay(relay.URL, "relay-key"),
		model:  "claude-sonnet-5-5",
		tools: &v1.ToolsConfig{Definitions: v1.Tools{
			&v1.FunctionTool{Name: "test", Description: "Runs the tests.", Parameters: json.RawMessage(`{"type":"object"}`)},
			&v1.FunctionTool{Name: "lint", Description: "Runs the linter.", Parameters: json.RawMessage(`{"type":"object"}`)},
		}},
		run: func(_ context.Context, call *v1.FunctionCall) (string, error) {
			return <-ended[call.Name], nil
		},
		quick:   10 * time.Millisecond,
		news:    news,
		history: []v1.Item{&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "Check the code."}}}},
	}
	if err := h.converse(context.Background()); err != nil {
		log.Fatal(err)
	}
	news <- &v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "How long do the tests take?"}}}
	if err := h.converse(context.Background()); err != nil {
		log.Fatal(err)
	}

	// Output:
	// request 1: user message -> tool_calls
	// request 2: c1 in_progress, c2 in_progress -> waiting
	// request 3: c2 completed -> waiting
	// request 4: user message -> waiting
	// request 5: c1 completed -> stop
	// request 6: user message -> stop
}

type relayTurn struct {
	reply string // the items of the reply; none when empty
	then  func() // runs when the reply is written
}

// scriptedRelay answers the n-th request with the n-th turn, checks each request as relay does and prints what is new in it.
func scriptedRelay(turns []relayTurn) http.Handler {
	n, seen := 0, 0
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req, err := v1.Parse(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		turn := turns[n]
		n++
		line := fmt.Sprintf("request %d: ", n)
		separator := ""
		for _, item := range req.Input[seen:] {
			switch v := item.(type) {
			case *v1.FunctionCallOutput:
				line += separator + v.CallID + " " + string(v.Status)
				separator = ", "
			case *v1.Message:
				if v.Role == v1.RoleUser {
					line += separator + "user message"
					separator = ", "
				}
			}
		}
		seen = len(req.Input)
		reason := v1.FinishReasonStop
		if n == 1 {
			reason = v1.FinishReasonToolCalls
		} else if len(v1.RunningCalls(req.Input)) > 0 {
			reason = v1.FinishReasonWaiting
		}
		fmt.Println(line, "->", reason)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"resp_%d","object":"response","model":"claude-sonnet-5-5","status":"completed","finish_reason":%q,"output":[%s]}`, n, reason, turn.reply)
		if turn.then != nil {
			turn.then()
		}
	})
}
