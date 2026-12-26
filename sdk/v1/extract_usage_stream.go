package v1

// StreamSummarizer is the incremental counterpart to ExtractSummary's SSE
// path: instead of buffering a whole vendor SSE body and walking it once at
// the end, it harvests the Summary frame-by-frame as they arrive, retaining
// only the running canonical stream state and the Summary merged so far.
// Feeding every frame of a body to a StreamSummarizer yields the
// same Summary that ExtractSummary would return for the concatenated body —
// same per-frame translation, same "last non-empty field wins" rule — so a
// streamed observer never has to retain the whole stream to report usage.
//
// Not safe for concurrent use: one stream, one summarizer, one goroutine
// (the translator closure it holds carries per-stream state).
type StreamSummarizer struct {
	tr             Translator
	toCanon        func([]byte) ([]byte, error)
	affectsSummary func([]byte) bool
	found          Summary
}

// NewStreamSummarizer builds a summarizer bound to tr's to-canonical stream
// transform, skipping the frames its SummaryStream predicate rejects when tr
// implements one. A nil translator yields a no-op summarizer (Summary stays
// zero), matching ExtractSummary(nil, …).
func NewStreamSummarizer(tr Translator) *StreamSummarizer {
	if tr == nil {
		return &StreamSummarizer{}
	}
	// toCanon may be nil: the translator declares no stream transform, i.e.
	// the wire IS canonical SSE and frames are harvested directly.
	toCanon, affects := summaryStream(tr)
	return &StreamSummarizer{toCanon: toCanon, affectsSummary: affects, tr: tr}
}

// summaryStream returns tr's to-canonical transform and, when tr implements
// SummaryStream, the predicate naming the frames worth translating.
func summaryStream(tr Translator) (func([]byte) ([]byte, error), func([]byte) bool) {
	if ss, ok := tr.(SummaryStream); ok {
		return ss.NewSummaryStream()
	}
	return tr.NewToCanonicalStream(), nil
}

// Observe feeds one vendor SSE frame — a single event, WITHOUT the trailing
// blank-line separator (it is re-appended internally, mirroring
// extractSummaryFromSSE which feeds the closure separator-terminated chunks).
// Each non-empty field of a generation.completed event replaces the retained
// one (last non-empty field wins), exactly as the batch ExtractSummary does;
// the response id is the first one a frame carries, completion or not.
func (s *StreamSummarizer) Observe(frame []byte) {
	if s == nil || s.tr == nil || len(frame) == 0 {
		return
	}
	s.found.readResponseID(s.tr, frame)
	if s.affectsSummary != nil && !s.affectsSummary(frame) {
		return
	}
	input := make([]byte, 0, len(frame)+2)
	input = append(input, frame...)
	input = append(input, '\n', '\n')

	canon := input // toCanon nil: wire is already canonical SSE.
	if s.toCanon != nil {
		c, err := s.toCanon(input)
		if err != nil || len(c) == 0 {
			return
		}
		canon = c
	}
	s.found.merge(harvestSummaryFromCanonicalSSE(canon))
}

// Summary returns the Summary harvested so far (zero until a frame with a
// response id or usage is seen). Nil-safe.
func (s *StreamSummarizer) Summary() Summary {
	if s == nil {
		return Summary{}
	}
	return s.found
}
