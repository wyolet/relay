package openai

import (
	"encoding/json"
	"fmt"

	"github.com/wyolet/relay/sdk/internal/jsonunion"
)

// --- Input parts ---

// ResponsesTextPart is an input_text content part.
type ResponsesTextPart struct {
	Text string `json:"text"`
}

func (*ResponsesTextPart) isResponsesPart()                     {}
func (*ResponsesTextPart) ResponsesPartType() ResponsesPartType { return ResponsesPartTypeInputText }

func (p *ResponsesTextPart) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type ResponsesPartType `json:"type"`
		Text string            `json:"text"`
	}
	return json.Marshal(wire{Type: ResponsesPartTypeInputText, Text: p.Text})
}

// ResponsesImagePart is an input_image content part.
type ResponsesImagePart struct {
	ImageURL string `json:"image_url,omitempty"`
	Detail   string `json:"detail,omitempty"` // "low" | "high" | "auto"
}

func (*ResponsesImagePart) isResponsesPart()                     {}
func (*ResponsesImagePart) ResponsesPartType() ResponsesPartType { return ResponsesPartTypeInputImage }

func (p *ResponsesImagePart) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type     ResponsesPartType `json:"type"`
		ImageURL string            `json:"image_url,omitempty"`
		Detail   string            `json:"detail,omitempty"`
	}
	return json.Marshal(wire{Type: ResponsesPartTypeInputImage, ImageURL: p.ImageURL, Detail: p.Detail})
}

// ResponsesFilePart is an input_file content part.
type ResponsesFilePart struct {
	FileURL  string `json:"file_url,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	FileData string `json:"file_data,omitempty"` // base64-encoded
	Filename string `json:"filename,omitempty"`
}

func (*ResponsesFilePart) isResponsesPart()                     {}
func (*ResponsesFilePart) ResponsesPartType() ResponsesPartType { return ResponsesPartTypeInputFile }

func (p *ResponsesFilePart) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type     ResponsesPartType `json:"type"`
		FileURL  string            `json:"file_url,omitempty"`
		FileID   string            `json:"file_id,omitempty"`
		FileData string            `json:"file_data,omitempty"`
		Filename string            `json:"filename,omitempty"`
	}
	return json.Marshal(wire{
		Type:     ResponsesPartTypeInputFile,
		FileURL:  p.FileURL,
		FileID:   p.FileID,
		FileData: p.FileData,
		Filename: p.Filename,
	})
}

// --- Output parts ---

// ResponsesTokenLogprob is one token's log-probability in an output.
type ResponsesTokenLogprob struct {
	Token       string                `json:"token"`
	Logprob     float64               `json:"logprob"`
	Bytes       []int                 `json:"bytes,omitempty"`
	TopLogprobs []ResponsesTopLogprob `json:"top_logprobs,omitempty"`
}

// ResponsesTopLogprob is one candidate token's log-probability.
type ResponsesTopLogprob struct {
	Token   string  `json:"token"`
	Logprob float64 `json:"logprob"`
	Bytes   []int   `json:"bytes,omitempty"`
}

// ResponsesOutputTextPart is an output_text content part with optional annotations and logprobs.
type ResponsesOutputTextPart struct {
	Text        string                  `json:"text"`
	Annotations []ResponsesAnnotation   `json:"-"` // polymorphic; see MarshalJSON
	Logprobs    []ResponsesTokenLogprob `json:"-"` // spec requires []; see MarshalJSON
}

func (*ResponsesOutputTextPart) isResponsesPart() {}
func (*ResponsesOutputTextPart) ResponsesPartType() ResponsesPartType {
	return ResponsesPartTypeOutputText
}

func (p *ResponsesOutputTextPart) MarshalJSON() ([]byte, error) {
	annRaws := make([]json.RawMessage, len(p.Annotations))
	for i, a := range p.Annotations {
		b, err := json.Marshal(a)
		if err != nil {
			return nil, err
		}
		annRaws[i] = b
	}
	// OpenAI spec requires both annotations and logprobs on every output_text
	// part; emit empty arrays (not null, not omitted) when we have none.
	logprobs := p.Logprobs
	if logprobs == nil {
		logprobs = []ResponsesTokenLogprob{}
	}
	type wire struct {
		Type        ResponsesPartType       `json:"type"`
		Text        string                  `json:"text"`
		Annotations []json.RawMessage       `json:"annotations"`
		Logprobs    []ResponsesTokenLogprob `json:"logprobs"`
	}
	return json.Marshal(wire{
		Type:        ResponsesPartTypeOutputText,
		Text:        p.Text,
		Annotations: annRaws,
		Logprobs:    logprobs,
	})
}

func (p *ResponsesOutputTextPart) UnmarshalJSON(data []byte) error {
	var raw struct {
		Text        string                  `json:"text"`
		Annotations []json.RawMessage       `json:"annotations"`
		Logprobs    []ResponsesTokenLogprob `json:"logprobs"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.Text = raw.Text
	p.Logprobs = raw.Logprobs
	if len(raw.Annotations) > 0 {
		anns, err := jsonunion.Elements(raw.Annotations, responsesUnmarshalAnnotation)
		if err != nil {
			return err
		}
		p.Annotations = anns
	}
	return nil
}

// ResponsesRefusalPart is a refusal content part in an assistant message.
type ResponsesRefusalPart struct {
	Refusal string `json:"refusal"`
}

func (*ResponsesRefusalPart) isResponsesPart()                     {}
func (*ResponsesRefusalPart) ResponsesPartType() ResponsesPartType { return ResponsesPartTypeRefusal }

func (p *ResponsesRefusalPart) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type    ResponsesPartType `json:"type"`
		Refusal string            `json:"refusal"`
	}
	return json.Marshal(wire{Type: ResponsesPartTypeRefusal, Refusal: p.Refusal})
}

// ResponsesRawPart carries a content part whose `type` the adapter does not model (output_audio, any future type), captured on parse and re-emitted byte-for-byte on marshal, so one such part does not fail the parse of the whole response and lose its usage and finish reason. It has no canonical representation: the response path drops it at responsesPartToCanonical (annotated) and the request path refuses it.
type ResponsesRawPart struct {
	Type ResponsesPartType
	Raw  json.RawMessage
}

func (*ResponsesRawPart) isResponsesPart()                       {}
func (r *ResponsesRawPart) ResponsesPartType() ResponsesPartType { return r.Type }
func (r *ResponsesRawPart) MarshalJSON() ([]byte, error)         { return r.Raw, nil }

// responsesUnmarshalContent normalizes a content field (string or []ResponsesPart) into []ResponsesPart.
// Wire string "hello" → []ResponsesPart{&ResponsesTextPart{Text:"hello"}}.
func responsesUnmarshalContent(raw json.RawMessage) ([]ResponsesPart, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	// String form: normalize to a single TextPart.
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("content string: %w", err)
		}
		return []ResponsesPart{&ResponsesTextPart{Text: s}}, nil
	}
	// Array form.
	return jsonunion.Array(raw, "content", responsesUnmarshalPart)
}

// responsesUnmarshalPart dispatches to the correct ResponsesPart concrete type.
func responsesUnmarshalPart(data []byte) (ResponsesPart, error) {
	typ, err := jsonunion.Type[ResponsesPartType](data, "part")
	if err != nil {
		return nil, err
	}
	switch typ {
	case ResponsesPartTypeInputText:
		return jsonunion.Decode[ResponsesPart](data, &ResponsesTextPart{}, "input_text part")
	case ResponsesPartTypeInputImage:
		return jsonunion.Decode[ResponsesPart](data, &ResponsesImagePart{}, "input_image part")
	case ResponsesPartTypeInputFile:
		return jsonunion.Decode[ResponsesPart](data, &ResponsesFilePart{}, "input_file part")
	case ResponsesPartTypeOutputText:
		return jsonunion.Decode[ResponsesPart](data, &ResponsesOutputTextPart{}, "output_text part")
	case ResponsesPartTypeRefusal:
		return jsonunion.Decode[ResponsesPart](data, &ResponsesRefusalPart{}, "refusal part")
	default:
		// Copy the bytes: the source slice may alias a larger buffer that the caller reuses.
		return &ResponsesRawPart{Type: typ, Raw: append(json.RawMessage(nil), data...)}, nil
	}
}
