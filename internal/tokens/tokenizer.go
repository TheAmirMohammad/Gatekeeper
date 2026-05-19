package tokens

import (
	"regexp"
	"unicode/utf8"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

// Regex matching common subword/word chunks similar to tiktoken/cl100k_base pattern.
var bpePattern = regexp.MustCompile(`(?i:'s|'t|'re|'ve|'m|'ll|'d)|[^\r\n\p{L}\p{N}]?\p{L}+|\p{N}{1,3}| ?[^\s\p{L}\p{N}]+[\r\n]*|\s*[\r\n]+|\s+`)

// CountTextTokens estimates token count for text.
// Returns (tokenCount, isEstimated).
func CountTextTokens(model, text string) (int, bool) {
	if text == "" {
		return 0, true
	}

	// For OpenAI models or mock, use BPE subword pattern estimation
	matches := bpePattern.FindAllString(text, -1)
	if len(matches) > 0 {
		count := 0
		for _, m := range matches {
			runeCount := utf8.RuneCountInString(m)
			if runeCount > 4 {
				count += (runeCount + 3) / 4
			} else {
				count++
			}
		}
		return count, true
	}

	// Fallback character-ratio heuristic (4 chars per token)
	chars := utf8.RuneCountInString(text)
	count := (chars + 3) / 4
	if count < 1 {
		count = 1
	}
	return count, true
}

// CountMessagesTokens estimates total prompt tokens including ChatML framing tokens.
func CountMessagesTokens(model string, messages []openai.ChatMessage) (int, bool) {
	total := 0
	// ChatML framing overhead: 3 tokens per message (<|im_start|>role\ncontent<|im_end|>)
	for _, msg := range messages {
		total += 3
		c, _ := CountTextTokens(model, msg.Content)
		total += c
		if msg.Role != "" {
			rTokens, _ := CountTextTokens(model, msg.Role)
			total += rTokens
		}
	}
	// 3 tokens for assistant response primer
	total += 3
	return total, true
}

// EstimateWorstCaseTokens computes prompt estimate + max_tokens for reserve budget/rate-limits.
func EstimateWorstCaseTokens(model string, messages []openai.ChatMessage, maxTokens int) int {
	promptTokens, _ := CountMessagesTokens(model, messages)
	if maxTokens <= 0 {
		maxTokens = 4096 // default allocation
	}
	return promptTokens + maxTokens
}
