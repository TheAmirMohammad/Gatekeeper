package router

import (
	"strings"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

// ComplexityTier represents model routing tier based on prompt analysis.
type ComplexityTier string

const (
	TierFast  ComplexityTier = "fast"
	TierSmart ComplexityTier = "smart"
)

// ClassifyRequest inspects prompt length, reasoning indicators, and code keywords to choose fast vs smart tier.
func ClassifyRequest(req *openai.ChatCompletionRequest) ComplexityTier {
	if len(req.Messages) == 0 {
		return TierFast
	}

	totalLen := 0
	hasCodeOrReasoning := false

	reasoningKeywords := []string{
		"prove", "theorem", "derive", "explain step by step", "complex",
		"refactor", "algorithm", "architecture", "tradeoff", "optimize",
		"debug", "analyze why", "compare and contrast",
	}

	codeKeywords := []string{
		"func ", "class ", "def ", "import ", "SELECT ", "CREATE TABLE",
		"```", "package ", "namespace",
	}

	for _, m := range req.Messages {
		totalLen += len(m.Content)
		lower := strings.ToLower(m.Content)

		for _, kw := range reasoningKeywords {
			if strings.Contains(lower, kw) {
				hasCodeOrReasoning = true
				break
			}
		}

		if !hasCodeOrReasoning {
			for _, kw := range codeKeywords {
				if strings.Contains(m.Content, kw) {
					hasCodeOrReasoning = true
					break
				}
			}
		}
	}

	// Long conversations or reasoning tasks route to smart model tier
	if totalLen > 800 || hasCodeOrReasoning || len(req.Messages) > 4 {
		return TierSmart
	}

	return TierFast
}
