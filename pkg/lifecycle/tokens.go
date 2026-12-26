package lifecycle

import (
	"maps"

	"github.com/wyolet/relay/sdk/usage"
	v1 "github.com/wyolet/relay/sdk/v1"
)

type TokenExtractor interface {
	ExtractTokens(body []byte) usage.Tokens
}

// ResponseSummarizer optionally decodes a buffered response once for both
// settlement and the usage hook. False means the shape has no summary.
type ResponseSummarizer interface {
	SummarizeResponse(body []byte) (v1.Summary, bool)
}

// CacheWritesInInput is optionally implemented by a TokenExtractor whose upstream counts the tokens written to its prompt cache inside its input count.
type CacheWritesInInput interface {
	CacheWritesInInput() bool
}

// LimitTokens returns the counts to charge to token rate limits: t, with cache writes added to input when e's upstream counts them there, so a limit on input covers the input that upstream reports.
func LimitTokens(e TokenExtractor, t usage.Tokens) usage.Tokens {
	written := t["cache_creation"]
	if c, ok := e.(CacheWritesInInput); !ok || !c.CacheWritesInInput() || written <= 0 {
		return t
	}
	out := maps.Clone(t)
	out["input"] += written
	return out
}

// ChargedTokens reuses the stream or handler's summary. Even without a
// terminal completion an upstream may have reported billable usage.
func ChargedTokens(lc *Context, e TokenExtractor, body []byte) usage.Tokens {
	tokens, streamed := lc.StreamTokens()
	if !streamed {
		sum, ok := lc.ResponseSummary()
		if rs, canSummarize := e.(ResponseSummarizer); !ok && canSummarize {
			sum, ok = rs.SummarizeResponse(body)
			if ok {
				lc.SetResponseSummary(sum)
			}
		}
		if ok {
			tokens = sum.Tokens
		}
	}
	if len(tokens) == 0 && len(body) > 0 && e != nil {
		return e.ExtractTokens(body)
	}
	return tokens
}
