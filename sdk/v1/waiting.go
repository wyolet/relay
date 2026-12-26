package v1

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// TranslatorFor returns tr as it reads the response to req, serialized under rules. What the rules added to the request is not in the result (WireRulesReader). A turn that ends normally while a call of req runs (RunningCalls) has FinishReasonWaiting in place of FinishReasonStop, in the response, the stream and the Summary. The response alone does not tell that a call runs, so whatever reads its finish reason has to read it through this. It is tr itself when neither applies, when req is nil, and when the wire is canonical, whose finish reason its writer has worked out.
//
// Like tr, the result holds no per-stream state. Of tr's optional companions it has SummaryStream and SummaryDecoder only.
func TranslatorFor(tr Translator, req *Request, rules WireRules) Translator {
	if tr == nil || req == nil {
		return tr
	}
	if _, canonical := tr.(IdentityTranslator); canonical {
		return tr
	}
	if r, ok := tr.(WireRulesReader); ok {
		tr = r.ReaderFor(req, rules)
	}
	if len(RunningCalls(req.Input)) == 0 {
		return tr
	}
	return waitingTranslator{tr}
}

type waitingTranslator struct{ Translator }

var (
	_ SummaryStream  = waitingTranslator{}
	_ SummaryDecoder = waitingTranslator{}
)

func (t waitingTranslator) ParseResponse(body []byte) (*Response, error) {
	resp, err := t.Translator.ParseResponse(body)
	if err != nil || resp == nil {
		return resp, err
	}
	resp.FinishReason = reasonWhileRunning(resp.Status, resp.FinishReason)
	return resp, nil
}

// DecodeSummary parses the whole response, because a Summary does not hold the status that tells a normal end from a failed one.
func (t waitingTranslator) DecodeSummary(body []byte) (Summary, error) {
	resp, err := t.ParseResponse(body)
	if err == nil && resp != nil {
		return Summary{Tokens: resp.Usage, FinishReason: resp.FinishReason, ServiceTier: resp.ServiceTier, ResponseID: resp.ID}, nil
	}
	if d, ok := t.Translator.(SummaryDecoder); ok {
		return d.DecodeSummary(body)
	}
	return Summary{}, err
}

func (t waitingTranslator) NewToCanonicalStream() func(chunk []byte) ([]byte, error) {
	return streamWhileRunning(t.Translator.NewToCanonicalStream())
}

func (t waitingTranslator) NewSummaryStream() (func(chunk []byte) ([]byte, error), func(frame []byte) bool) {
	toCanon, affectsSummary := summaryStream(t.Translator)
	return streamWhileRunning(toCanon), affectsSummary
}

func reasonWhileRunning(status Status, reason FinishReason) FinishReason {
	if status == StatusCompleted && reason == FinishReasonStop {
		return FinishReasonWaiting
	}
	return reason
}

func streamWhileRunning(toCanon func([]byte) ([]byte, error)) func([]byte) ([]byte, error) {
	if toCanon == nil {
		return nil
	}
	return func(chunk []byte) ([]byte, error) {
		canon, err := toCanon(chunk)
		if err != nil || !bytes.Contains(canon, []byte(EventGenerationCompleted)) {
			return canon, err
		}
		return completeWhileRunning(canon)
	}
}

// completeWhileRunning returns the canonical events in canon with the finish reason of a generation.completed among them worked out for a running call.
func completeWhileRunning(canon []byte) ([]byte, error) {
	out := make([]byte, 0, len(canon)+len(FinishReasonWaiting))
	for len(canon) > 0 {
		n, frame, _ := SplitSSEFrames(canon, true)
		raw := canon[:n]
		canon = canon[n:]
		event, data, _ := ParseSSEChunk(frame)
		if event != EventGenerationCompleted {
			out = append(out, raw...)
			continue
		}
		var ev GenerationCompletedEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return nil, fmt.Errorf("%s: %w", EventGenerationCompleted, err)
		}
		ev.FinishReason = reasonWhileRunning(ev.Status, ev.FinishReason)
		data, err := json.Marshal(ev)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EventGenerationCompleted, err)
		}
		out = append(out, SSEFrame{Event: EventGenerationCompleted, Data: data}.Bytes()...)
	}
	return out, nil
}
