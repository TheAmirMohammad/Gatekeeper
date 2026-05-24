package accounting

import (
	"strings"
	"sync"
)

// PriceRate defines cost in micro-dollars ($0.000001) per 1,000,000 tokens.
type PriceRate struct {
	InputPerMTokMicros  int64
	OutputPerMTokMicros int64
}

// PricingTable provides model token pricing.
type PricingTable struct {
	mu    sync.RWMutex
	rates map[string]PriceRate
}

// NewPricingTable initializes default model prices.
func NewPricingTable() *PricingTable {
	pt := &PricingTable{
		rates: make(map[string]PriceRate),
	}
	// Default known model pricing (micro-dollars per million tokens)
	pt.rates["mock/mock-echo"] = PriceRate{InputPerMTokMicros: 0, OutputPerMTokMicros: 0}
	pt.rates["anthropic/claude-3-5-sonnet-20241022"] = PriceRate{InputPerMTokMicros: 3_000_000, OutputPerMTokMicros: 15_000_000} // $3 / $15
	pt.rates["gemini/gemini-1.5-flash"] = PriceRate{InputPerMTokMicros: 75_000, OutputPerMTokMicros: 300_000}                     // $0.075 / $0.30
	pt.rates["ollama/llama3.2"] = PriceRate{InputPerMTokMicros: 100_000, OutputPerMTokMicros: 100_000}
	return pt
}

// CalculateCost computes total integer cost in micro-dollars with ceiling round up.
func (pt *PricingTable) CalculateCost(provider, model string, inTokens, outTokens int) int64 {
	pt.mu.RLock()
	defer pt.mu.RUnlock()

	k := provider + "/" + model
	rate, ok := pt.rates[k]
	if !ok {
		// Fallback check by model name alone
		for key, r := range pt.rates {
			if strings.HasSuffix(key, "/"+model) {
				rate = r
				ok = true
				break
			}
		}
		if !ok {
			// Conservative default: $1.00 / MTok in, $2.00 / MTok out
			rate = PriceRate{InputPerMTokMicros: 1_000_000, OutputPerMTokMicros: 2_000_000}
		}
	}

	// Ceiling integer arithmetic: ceil(tokens * rate / 1_000_000)
	var inCost int64
	if inTokens > 0 && rate.InputPerMTokMicros > 0 {
		inCost = (int64(inTokens)*rate.InputPerMTokMicros + 999_999) / 1_000_000
	}

	var outCost int64
	if outTokens > 0 && rate.OutputPerMTokMicros > 0 {
		outCost = (int64(outTokens)*rate.OutputPerMTokMicros + 999_999) / 1_000_000
	}

	return inCost + outCost
}
