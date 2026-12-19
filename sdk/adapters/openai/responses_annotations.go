package openai

import (
	"encoding/json"

	"github.com/wyolet/relay/sdk/internal/jsonunion"
)

// ResponsesURLCitationAnnotation is a url_citation annotation on output text.
type ResponsesURLCitationAnnotation struct {
	StartIndex int    `json:"start_index"`
	EndIndex   int    `json:"end_index"`
	URL        string `json:"url"`
	Title      string `json:"title"`
}

func (*ResponsesURLCitationAnnotation) isResponsesAnnotation()          {}
func (*ResponsesURLCitationAnnotation) ResponsesAnnotationType() string { return "url_citation" }

func (a *ResponsesURLCitationAnnotation) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type       string `json:"type"`
		StartIndex int    `json:"start_index"`
		EndIndex   int    `json:"end_index"`
		URL        string `json:"url"`
		Title      string `json:"title"`
	}
	return json.Marshal(wire{
		Type:       "url_citation",
		StartIndex: a.StartIndex,
		EndIndex:   a.EndIndex,
		URL:        a.URL,
		Title:      a.Title,
	})
}

// ResponsesFileCitationAnnotation is a file_citation annotation on output text.
type ResponsesFileCitationAnnotation struct {
	FileID   string `json:"file_id"`
	Filename string `json:"filename,omitempty"`
	Index    int    `json:"index"`
}

func (*ResponsesFileCitationAnnotation) isResponsesAnnotation()          {}
func (*ResponsesFileCitationAnnotation) ResponsesAnnotationType() string { return "file_citation" }

func (a *ResponsesFileCitationAnnotation) MarshalJSON() ([]byte, error) {
	type wire struct {
		Type     string `json:"type"`
		FileID   string `json:"file_id"`
		Filename string `json:"filename,omitempty"`
		Index    int    `json:"index"`
	}
	return json.Marshal(wire{Type: "file_citation", FileID: a.FileID, Filename: a.Filename, Index: a.Index})
}

// ResponsesRawAnnotation preserves unknown annotation types for forward compatibility.
type ResponsesRawAnnotation struct {
	Type string          `json:"type"`
	JSON json.RawMessage `json:"-"`
}

func (*ResponsesRawAnnotation) isResponsesAnnotation()            {}
func (a *ResponsesRawAnnotation) ResponsesAnnotationType() string { return a.Type }

func (a *ResponsesRawAnnotation) MarshalJSON() ([]byte, error) {
	if len(a.JSON) > 0 {
		return a.JSON, nil
	}
	return json.Marshal(map[string]string{"type": a.Type})
}

// responsesUnmarshalAnnotation dispatches to the correct ResponsesAnnotation concrete type.
func responsesUnmarshalAnnotation(data []byte) (ResponsesAnnotation, error) {
	typ, err := jsonunion.Type[string](data, "annotation")
	if err != nil {
		return nil, err
	}
	switch typ {
	case "url_citation":
		return jsonunion.Decode[ResponsesAnnotation](data, &ResponsesURLCitationAnnotation{}, "url_citation annotation")
	case "file_citation":
		return jsonunion.Decode[ResponsesAnnotation](data, &ResponsesFileCitationAnnotation{}, "file_citation annotation")
	default:
		return &ResponsesRawAnnotation{Type: typ, JSON: data}, nil
	}
}
