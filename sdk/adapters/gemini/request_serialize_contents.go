package gemini

import (
	"encoding/json"
	"strings"

	v1 "github.com/wyolet/relay/sdk/v1"
)

const skipThoughtSignature = "skip_thought_signature_validator"

// canonicalItemsToGemini converts canonical []v1.Item to Gemini contents.
// System/developer text from LEADING items is returned separately for
// systemInstruction; positional system items stay in contents as
// marker-wrapped user turns.
func (t GeminiTranslator) canonicalItemsToGemini(items []v1.Item) ([]geminiContent, string, error) {
	var contents []geminiContent
	var sysExtra []string

	// Gemini requires strict user/model alternation. We flush pending
	// function calls and results into the appropriate role content.
	var pendingFCs []v1.FunctionCall
	var pendingFCOs []v1.FunctionCallOutput

	// Gemini matches a functionResponse to its call by name; a call id minted by another vendor carries no name, so it comes from the call itself.
	callNames := map[string]string{}
	for _, item := range items {
		if fc, ok := item.(*v1.FunctionCall); ok && fc.CallID != "" {
			callNames[fc.CallID] = fc.Name
		}
	}

	// Positional system turns deferred past an open tool round; drained
	// right after the functionResponse user turn.
	var pendingSystem []geminiContent
	// seenConversation flips once any non-system item lands in contents;
	// system/developer items before that merge into systemInstruction.
	seenConversation := false

	flushFCs := func() {
		if len(pendingFCs) == 0 {
			return
		}
		var parts []geminiPart
		for _, fc := range pendingFCs {
			// canonical: FunctionCall.ID/Status dropped — a Gemini functionCall part carries no item id or status.
			var argsObj json.RawMessage
			if fc.Arguments != "" {
				argsObj = json.RawMessage(fc.Arguments)
			} else {
				argsObj = json.RawMessage(`{}`)
			}
			p := geminiPart{FunctionCall: &geminiFC{ID: geminiWireCallID(fc.CallID, fc.Name), Name: fc.Name, Args: argsObj}}
			if sig := thoughtSignatureFrom(fc.ProviderData); sig != "" {
				p.ThoughtSignature = sig
			}
			parts = append(parts, p)
		}
		// Gemini 3 rejects a step whose first functionCall has no thoughtSignature; the documented skip value covers calls with no Gemini signature.
		if parts[0].ThoughtSignature == "" {
			parts[0].ThoughtSignature = skipThoughtSignature
		}
		contents = append(contents, geminiContent{Role: "model", Parts: parts})
		pendingFCs = pendingFCs[:0]
	}

	flushFCOs := func() {
		if len(pendingFCOs) == 0 {
			return
		}
		var parts []geminiPart
		for _, fco := range pendingFCOs {
			// canonical: non-text tool-result parts dropped — functionResponse.parts exists on Gemini 3+ only, and canonical carries no model generation to gate it.
			resp := fco.Output
			if resp == "" && len(fco.Content) > 0 {
				var sb strings.Builder
				for _, p := range fco.Content {
					if tp, ok := p.(*v1.TextPart); ok {
						sb.WriteString(tp.Text)
					}
				}
				resp = sb.String()
			}
			// Gemini functionResponse.response must be a JSON object.
			trimmedResp := []byte(strings.TrimSpace(resp))
			var respRaw json.RawMessage
			if len(trimmedResp) > 0 && trimmedResp[0] == '{' && json.Unmarshal(trimmedResp, &respRaw) == nil {
				// Already a JSON object.
			} else {
				var raw json.RawMessage
				if json.Unmarshal(trimmedResp, &raw) == nil {
					b, _ := json.Marshal(map[string]json.RawMessage{"output": raw})
					respRaw = b
				} else {
					b, _ := json.Marshal(map[string]string{"output": resp})
					respRaw = b
				}
			}
			name, ok := callNames[fco.CallID]
			if !ok {
				name = geminiFuncNameFromCallID(fco.CallID)
			}
			parts = append(parts, geminiPart{FunctionResponse: &geminiFR{
				ID:       geminiWireCallID(fco.CallID, name),
				Name:     name,
				Response: respRaw,
			}})
		}
		contents = append(contents, geminiContent{Role: "user", Parts: parts})
		pendingFCOs = pendingFCOs[:0]
		contents = append(contents, pendingSystem...)
		pendingSystem = pendingSystem[:0]
	}

	for _, item := range items {
		switch v := item.(type) {
		case *v1.Message:
			// canonical: Message.ID/Status dropped — Gemini contents carry no item id or status; ProviderData returns only as a model turn's thoughtSignature.
			// canonical: ItemCacheConfig.Anchor dropped — Gemini caches implicitly; it has no breakpoint.
			if v.Role == v1.RoleSystem || v.Role == v1.RoleDeveloper {
				var sb strings.Builder
				for _, p := range v.Content {
					switch tp := p.(type) {
					case *v1.TextPart:
						sb.WriteString(tp.Text)
					case *v1.OutputTextPart:
						sb.WriteString(tp.Text)
					}
				}
				s := sb.String()
				if s == "" {
					continue
				}
				// Leading system/developer items merge into systemInstruction;
				// positional ones stay in place as marker-wrapped user turns
				// (the wire has no mid-conversation system concept) so the
				// instruction keeps its position and the prefix stays stable
				// for context caching. Round-trips via v1.UnwrapSystemMarker.
				if !seenConversation {
					sysExtra = append(sysExtra, s)
					continue
				}
				sysTurn := geminiContent{Role: "user", Parts: []geminiPart{{Text: v1.WrapSystemMarker(s)}}}
				// Never split a functionCall from its functionResponse: an open
				// tool round defers the turn to just after the responses.
				if len(pendingFCs) > 0 || len(pendingFCOs) > 0 {
					pendingSystem = append(pendingSystem, sysTurn)
					continue
				}
				contents = append(contents, sysTurn)
				continue
			}

			seenConversation = true
			flushFCs()
			flushFCOs()

			switch v.Role {
			case v1.RoleUser:
				parts, err := t.canonicalPartsToGemini(v.Content)
				if err != nil {
					return nil, "", err
				}
				contents = append(contents, geminiContent{Role: "user", Parts: parts})

			case v1.RoleAssistant:
				parts, err := t.canonicalPartsToGemini(v.Content)
				if err != nil {
					return nil, "", err
				}
				contents = append(contents, geminiContent{Role: "model", Parts: signItemParts(parts, 0, v.ProviderData)})
			}

		case *v1.FunctionCall:
			// canonical: ItemCacheConfig.Anchor dropped — Gemini caches implicitly; it has no breakpoint.
			seenConversation = true
			flushFCOs()
			pendingFCs = append(pendingFCs, *v)

		case *v1.FunctionCallOutput:
			// canonical: FunctionCallOutput.Status/RunningSeconds/SilentSeconds dropped — a functionResponse has no field for them; v1.FailureAsText writes StatusFailed out as text, polyfill.AsyncToolsFallback the others.
			// canonical: ItemCacheConfig.Anchor dropped — Gemini caches implicitly; it has no breakpoint.
			seenConversation = true
			flushFCs()
			pendingFCOs = append(pendingFCOs, *v1.FailureAsText(v))

		case *v1.Reasoning:
			// Emit as a thought part so that thoughtSignature is round-tripped.
			// If there's no ProviderData (no signature), Gemini ignores unknown
			// thought parts in history, so this is safe to always emit.
			flushFCOs()
			// canonical: Reasoning.ID/Status dropped — a thought part carries no id or status.
			// canonical: Reasoning.Summary dropped when Content is set — a thought part carries one text.
			if parts := reasoningParts(v); len(parts) > 0 {
				seenConversation = true
				contents = append(contents, geminiContent{Role: "model", Parts: parts})
			}
		}
	}

	flushFCs()
	flushFCOs()
	contents = append(contents, pendingSystem...)

	return contents, strings.Join(sysExtra, "\n"), nil
}
