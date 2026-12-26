package client_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"

	"github.com/wyolet/relay/sdk/client"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// ForMode takes the mode from the environment.
func ExampleForMode() {
	ctx := context.Background()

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
}

// Every request of a session names it.
func ExampleClient_Generate_session() {
	ctx := context.Background()
	c := client.Relay("", "") // from WR_BASE_URL and WR_API_KEY
	var history []v1.Item
	var previousResponseID string

	sessionID := client.NewSessionID() // once per session; store it with the conversation

	resp, err := c.Generate(ctx, &v1.Request{
		Input:         history,
		SessionConfig: &v1.SessionConfig{ID: sessionID, LastMessageID: previousResponseID},
	})
	if err != nil {
		log.Fatal(err)
	}
	previousResponseID = resp.ID
	fmt.Println(previousResponseID)
}

// The id is made once and sent with every request of the session; the second request also names the response it continues from.
func ExampleNewSessionID() {
	relay := httptest.NewServer(printSessions())
	defer relay.Close()
	c := client.Relay(relay.URL, "relay-key")
	ctx := context.Background()

	sessionID := client.NewSessionID() // once per session; store it with the conversation

	req := &v1.Request{
		Model: v1.ModelRefs{"claude-sonnet-4-6"},
		Input: []v1.Item{&v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "Hello"}}}},
		SessionConfig: &v1.SessionConfig{
			ID:    sessionID,
			Title: new("Greetings"), // nil leaves the stored title as it is
		},
	}
	resp, err := c.Generate(ctx, req)
	if err != nil {
		log.Fatal(err)
	}

	req.Input = append(req.Input, resp.Output...)
	req.Input = append(req.Input, &v1.Message{Role: v1.RoleUser, Content: []v1.Part{&v1.TextPart{Text: "And in French?"}}})
	req.SessionConfig = &v1.SessionConfig{ID: sessionID, LastMessageID: resp.ID}
	if _, err := c.Generate(ctx, req); err != nil {
		log.Fatal(err)
	}

	// Output:
	// first request: title "Greetings", continues from ""
	// same session: true, continues from "resp_1"
}

// printSessions answers as a relay does and prints the session each request names.
func printSessions() http.Handler {
	var first string
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			SessionConfig v1.SessionConfig `json:"session_config"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if s := req.SessionConfig; first == "" {
			first = s.ID
			fmt.Printf("first request: title %q, continues from %q\n", *s.Title, s.LastMessageID)
		} else {
			fmt.Printf("same session: %t, continues from %q\n", s.ID == first, s.LastMessageID)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","model":"claude-sonnet-4-6","status":"completed","finish_reason":"stop","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello!"}]}],"usage":{"input":1,"output":1}}`)
	})
}
