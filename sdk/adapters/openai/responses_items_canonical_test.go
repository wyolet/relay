package openai

import (
	"encoding/json"
	"testing"

	v1 "github.com/wyolet/relay/sdk/v1"
)

const (
	phasedCommentary = `{"type":"message","id":"msg_1","status":"completed","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Looking.","annotations":[],"logprobs":[]}]}`
	phasedAnswer     = `{"type":"message","id":"msg_2","status":"completed","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Twenty.","annotations":[],"logprobs":[]}]}`
	unphasedAnswer   = `{"type":"message","id":"msg_3","status":"completed","role":"assistant","phase":null,"content":[{"type":"output_text","text":"Done.","annotations":[],"logprobs":[]}]}`

	phasedNextInput = `[
		{"type":"message","id":"msg_1","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Looking.","annotations":[],"logprobs":[]}]},
		{"type":"message","id":"msg_2","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Twenty.","annotations":[],"logprobs":[]}]},
		{"type":"message","id":"msg_3","role":"assistant","content":[{"type":"output_text","text":"Done.","annotations":[],"logprobs":[]}]}]`
)

// phasedStream is the answer of three messages, with the last one left open when cut.
func phasedStream(cut bool) []byte {
	var body []byte
	add := func(event, data string) { body = append(body, respSSE(event, data)...) }
	add(ResponsesEventCreated, respCreated)
	add(ResponsesEventOutputItemAdded, `{"output_index":0,"item":{"type":"message","id":"msg_1","status":"in_progress","role":"assistant","phase":"commentary","content":[]}}`)
	add(ResponsesEventOutputTextDelta, `{"item_id":"msg_1","output_index":0,"content_index":0,"delta":"Looking."}`)
	add(ResponsesEventOutputItemDone, `{"output_index":0,"item":`+phasedCommentary+`}`)
	add(ResponsesEventOutputItemAdded, `{"output_index":1,"item":{"type":"message","id":"msg_2","status":"in_progress","role":"assistant","phase":"final_answer","content":[]}}`)
	add(ResponsesEventOutputTextDelta, `{"item_id":"msg_2","output_index":1,"content_index":0,"delta":"Twenty."}`)
	if cut {
		return body
	}
	add(ResponsesEventOutputItemDone, `{"output_index":1,"item":`+phasedAnswer+`}`)
	add(ResponsesEventOutputItemAdded, `{"output_index":2,"item":{"type":"message","id":"msg_3","status":"in_progress","role":"assistant","phase":null,"content":[]}}`)
	add(ResponsesEventOutputTextDelta, `{"item_id":"msg_3","output_index":2,"content_index":0,"delta":"Done."}`)
	add(ResponsesEventOutputItemDone, `{"output_index":2,"item":`+unphasedAnswer+`}`)
	add(ResponsesEventCompleted, `{"response":{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-5","output":[`+phasedCommentary+`,`+phasedAnswer+`,`+unphasedAnswer+`]}}`)
	return body
}

// OpenAI asks for the phase of every assistant message back on the next request: https://developers.openai.com/api/docs/guides/reasoning
func TestResponsesMessagePhase_ReplaysAsInput(t *testing.T) {
	buffered := []byte(`{"id":"resp_1","object":"response","status":"completed","model":"gpt-5","output":[` + phasedCommentary + `,` + phasedAnswer + `,` + unphasedAnswer + `]}`)
	for _, tc := range []struct {
		name     string
		body     []byte
		complete bool
		want     string
	}{
		{name: "buffered", body: buffered, complete: true, want: phasedNextInput},
		{name: "streamed", body: phasedStream(false), complete: true, want: phasedNextInput},
		{
			name: "stream cut inside a message", body: phasedStream(true),
			want: `[
				{"type":"message","id":"msg_1","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Looking.","annotations":[],"logprobs":[]}]},
				{"type":"message","id":"msg_2","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Twenty.","annotations":[],"logprobs":[]}]}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, complete := v1.ExtractOutput(ResponsesTranslator{}, tc.body)
			if complete != tc.complete {
				t.Fatalf("complete = %v, want %v", complete, tc.complete)
			}
			// A canonical caller holds the items as JSON between the two turns.
			held, err := json.Marshal(output)
			if err != nil {
				t.Fatal(err)
			}
			history, err := v1.UnmarshalItems(held)
			if err != nil {
				t.Fatal(err)
			}
			next := respSerializeRequest(t, &v1.Request{Model: v1.ModelRefs{"m"}, Input: history})
			respJSONEq(t, respMember(t, next, "input"), tc.want)
		})
	}
}

func TestResponsesMessagePhase_RequestRoundTrip(t *testing.T) {
	req := respParseRequest(t, `{"model":"m","input":`+phasedNextInput+`}`)
	respJSONEq(t, respMember(t, respSerializeRequest(t, req), "input"), phasedNextInput)
}

func TestResponsesMessagePhase_ReachesTheCaller(t *testing.T) {
	toCanonical, fromCanonical := ResponsesTranslator{}.NewToCanonicalStream(), ResponsesTranslator{}.NewFromCanonicalStream()
	var out []byte
	for rest := phasedStream(false); len(rest) > 0; {
		n, frame, _ := v1.SplitSSEFrames(rest, true)
		rest = rest[n:]
		canonical, err := toCanonical(append(frame[:len(frame):len(frame)], "\n\n"...))
		if err != nil {
			t.Fatal(err)
		}
		if len(canonical) == 0 {
			continue
		}
		wire, err := fromCanonical(canonical)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, wire...)
	}
	var addedPhases, donePhases []string
	var final json.RawMessage
	for len(out) > 0 {
		n, frame, _ := v1.SplitSSEFrames(out, true)
		out = out[n:]
		event, data, _ := v1.ParseSSEChunk(frame)
		var ev struct {
			Item struct {
				Phase string `json:"phase"`
			} `json:"item"`
			Response struct {
				Output json.RawMessage `json:"output"`
			} `json:"response"`
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatal(err)
		}
		switch event {
		case ResponsesEventOutputItemAdded:
			addedPhases = append(addedPhases, ev.Item.Phase)
		case ResponsesEventOutputItemDone:
			donePhases = append(donePhases, ev.Item.Phase)
		case ResponsesEventCompleted:
			final = ev.Response.Output
		}
	}
	respJSONEq(t, addedPhases, `["commentary","final_answer",""]`)
	respJSONEq(t, donePhases, `["commentary","final_answer",""]`)

	unphased := `{"type":"message","id":"msg_3","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Done.","annotations":[],"logprobs":[]}]}`
	want := `[` + phasedCommentary + `,` + phasedAnswer + `,` + unphased + `]`
	respJSONEq(t, final, want)

	resp := respParseResponse(t, `{"id":"r","object":"response","created_at":7,"status":"completed","model":"m","output":[`+phasedCommentary+`,`+phasedAnswer+`,`+unphasedAnswer+`]}`)
	buffered, err := ResponsesTranslator{}.SerializeResponse(resp, nil)
	if err != nil {
		t.Fatal(err)
	}
	respJSONEq(t, respMember(t, buffered, "output"), want)
}
