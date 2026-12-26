package usagelog_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/wyolet/relay/app/adapter"
	"github.com/wyolet/relay/app/usagelog"
	"github.com/wyolet/relay/internal/adapterspecs"
	"github.com/wyolet/relay/pkg/adapters"
	"github.com/wyolet/relay/pkg/catalogkind/pricing"
	"github.com/wyolet/relay/pkg/lifecycle"
	sdkcatalog "github.com/wyolet/relay/sdk/catalog"
	sdkusage "github.com/wyolet/relay/sdk/usage"
	v1 "github.com/wyolet/relay/sdk/v1"
)

// cacheWriteRates is, in USD per million, input 1, cache reads 0.1, cache writes 1.25, 12-hour cache writes 2.5 and output 6, less the meters named in without.
func cacheWriteRates(without ...pricing.Meter) []pricing.Rate {
	rates := []pricing.Rate{
		{Meter: pricing.MeterTokensInput, Unit: pricing.UnitPerMillion, Amount: 1},
		{Meter: pricing.MeterTokensCacheRead, Unit: pricing.UnitPerMillion, Amount: 0.1},
		{Meter: pricing.MeterTokensCacheCreation, Unit: pricing.UnitPerMillion, Amount: 1.25},
		{Meter: pricing.MeterTokensCacheCreation12h, Unit: pricing.UnitPerMillion, Amount: 2.5},
		{Meter: pricing.MeterTokensOutput, Unit: pricing.UnitPerMillion, Amount: 6},
	}
	return slices.DeleteFunc(rates, func(r pricing.Rate) bool { return slices.Contains(without, r.Meter) })
}

func recordedEvent(t *testing.T, shape adapters.Name, file string, rates []pricing.Rate) usagelog.Event {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "sdk", "adapters", "testdata", "openai", file))
	if err != nil {
		t.Fatal(err)
	}
	sheet := &pricing.Pricing{Spec: pricing.Spec{Currency: "USD", Rates: rates}}
	pricer := usagelog.NewPricer(func(string) (*pricing.Pricing, bool) { return sheet, true })
	spec := adapter.NewRegistry(adapterspecs.Specs()...).Spec(shape)

	lc := lifecycle.NewContext("req-1", "pipeline", time.Now())
	lc.PricingID = "pr-1"
	lc.Translator = spec.Translator
	if filepath.Ext(file) == ".sse" {
		reg := lifecycle.New()
		reg.RegisterStreamObserver(usagelog.NewStreamUsageFactory(pricer, ""))
		sess := reg.NewStreamSession(lc)
		if _, err := sess.Write(body); err != nil {
			t.Fatal(err)
		}
		sess.Finish()
		got, ok := lc.Collected(usagelog.Namespace)
		if !ok {
			t.Fatal("no usage event collected")
		}
		return *got.(*usagelog.Event)
	}
	sum, err := v1.ExtractSummary(spec.Translator, body)
	if err != nil {
		t.Fatal(err)
	}
	lc.SetResponseSummary(sum)
	got, err := usagelog.NewUsageHook(pricer, "").Fill(lc, &lifecycle.PostFlightEvent{Status: 200, ResponseBody: body})
	if err != nil {
		t.Fatal(err)
	}
	return *got.(*usagelog.Event)
}

// The made-up answers report 12,000 prompt tokens, 4,000 of them read from the cache and 7,000 written to it, and 100 output tokens. The Responses stream says that 4,000 of the writes are for 12 hours. The buffered Responses answer is OpenAI's own, for gpt-6.2-sol: 5,274 prompt tokens, 5,240 read and 31 written for 30 minutes, and 15 output tokens.
func TestUsageRecord_CacheWritesInsideThePromptTotal(t *testing.T) {
	chat := sdkusage.Tokens{"input": 1000, "cache_read": 4000, "cache_creation": 7000, "output": 100}
	responses := sdkusage.Tokens{"input": 1000, "cache_read": 4000, "cache_creation": 7000, "cache_creation_12h": 4000, "output": 100}
	real := sdkusage.Tokens{"input": 3, "cache_read": 5240, "cache_creation": 31, "output": 15}
	const chatAnswer, chatStream = "chat-cache-write/response.json", "chat-cache-write/stream.sse"
	const realAnswer, responsesStream = "responses-cache-write/response.json", "responses-cache-write/stream.sse"
	const write, write12h = pricing.MeterTokensCacheCreation, pricing.MeterTokensCacheCreation12h

	tests := []struct {
		name       string
		shape      adapters.Name
		files      []string
		without    []pricing.Meter
		wantTokens sdkusage.Tokens
		wantNanos  int64
	}{
		// Nanos per token: input 1000, read 100, write 1250, 12-hour write 2500, output 6000.
		// 1000×1000 + 4000×100 + 7000×1250 + 100×6000
		{"chat, both rates", adapters.OpenAI, []string{chatAnswer, chatStream}, nil, chat, 10_750_000},
		// (12,000 − 4000)×1000 + 4000×100 + 100×6000
		{"chat, neither rate", adapters.OpenAI, []string{chatAnswer, chatStream}, []pricing.Meter{write, write12h}, chat, 9_000_000},
		// 1000×1000 + 4000×100 + 3000×1250 + 4000×2500 + 100×6000
		{"responses, both rates", adapters.OpenAIResponses, []string{responsesStream}, nil, responses, 15_750_000},
		// 1000×1000 + 4000×100 + 7000×1250 + 100×6000
		{"responses, no 12-hour rate", adapters.OpenAIResponses, []string{responsesStream}, []pricing.Meter{write12h}, responses, 10_750_000},
		// (1000 + 3000)×1000 + 4000×100 + 4000×2500 + 100×6000
		{"responses, only the 12-hour rate", adapters.OpenAIResponses, []string{responsesStream}, []pricing.Meter{write}, responses, 15_000_000},
		// (12,000 − 4000)×1000 + 4000×100 + 100×6000
		{"responses, neither rate", adapters.OpenAIResponses, []string{responsesStream}, []pricing.Meter{write, write12h}, responses, 9_000_000},
		// 3×1000 + 5240×100 + 31×1250 + 15×6000
		{"OpenAI's own, both rates", adapters.OpenAIResponses, []string{realAnswer}, nil, real, 655_750},
		// (5274 − 5240)×1000 + 5240×100 + 15×6000
		{"OpenAI's own, neither rate", adapters.OpenAIResponses, []string{realAnswer}, []pricing.Meter{write, write12h}, real, 648_000},
	}
	for _, tc := range tests {
		for _, file := range tc.files {
			t.Run(tc.name+", "+file, func(t *testing.T) {
				rates := cacheWriteRates(tc.without...)
				ev := recordedEvent(t, tc.shape, file, rates)
				if diff := cmp.Diff(tc.wantTokens, ev.Tokens); diff != "" {
					t.Fatalf("tokens (-want +got):\n%s", diff)
				}
				if ev.CostNanos == nil || *ev.CostNanos != tc.wantNanos {
					t.Fatalf("cost = %v, want %d (breakdown %v)", ev.CostNanos, tc.wantNanos, ev.CostBreakdown)
				}

				binding := sdkcatalog.Binding{}
				for _, r := range rates {
					binding.Pricing = append(binding.Pricing, sdkcatalog.Rate{Meter: string(r.Meter), Unit: string(r.Unit), Amount: r.Amount})
				}
				usd, unpriced, ok := binding.CostBreakdown(ev.Tokens)
				if diff := usd*1e9 - float64(tc.wantNanos); !ok || len(unpriced) != 0 || diff > 1e-3 || diff < -1e-3 {
					t.Fatalf("SDK cost = %.9f USD ok = %v unpriced = %v, want %d nanos", usd, ok, unpriced, tc.wantNanos)
				}
			})
		}
	}
}
