package filters

import (
	"strings"
	"testing"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

func TestRedactorSecretsAndPII(t *testing.T) {
	redactor := NewDefaultRedactor()

	// 1. Email redaction
	textWithEmail := "Contact user at admin@example.com for access."
	rEmail := redactor.Redact(textWithEmail)
	if strings.Contains(rEmail, "admin@example.com") || !strings.Contains(rEmail, "[REDACTED_EMAIL]") {
		t.Fatalf("email was not redacted: %s", rEmail)
	}

	// 2. Phone redaction
	textWithPhone := "Call me at +1 (555) 234-5678 immediately."
	rPhone := redactor.Redact(textWithPhone)
	if strings.Contains(rPhone, "234-5678") || !strings.Contains(rPhone, "[REDACTED_PHONE]") {
		t.Fatalf("phone was not redacted: %s", rPhone)
	}

	// 3. API Key redaction
	textWithKey := "Using API key sk-proj-1234567890abcdef1234567890 for OpenAI."
	rKey := redactor.Redact(textWithKey)
	if strings.Contains(rKey, "sk-proj-") || !strings.Contains(rKey, "[REDACTED_API_KEY]") {
		t.Fatalf("api key was not redacted: %s", rKey)
	}

	// 4. Valid Credit Card (4532 0150 0000 0007 passes Luhn: sum=30)
	validCard := "Payment with card 4532 0150 0000 0007 please."
	rCard := redactor.Redact(validCard)
	if strings.Contains(rCard, "4532") || !strings.Contains(rCard, "[REDACTED_CARD]") {
		t.Fatalf("valid credit card was not redacted: %s", rCard)
	}

	// 5. Invalid Card (random numbers that fail Luhn should not be redacted as card)
	nonCard := "Order number 1234 5678 9012 3456 placed."
	rNonCard := redactor.Redact(nonCard)
	if strings.Contains(rNonCard, "[REDACTED_CARD]") {
		t.Fatalf("non-card number failing Luhn should not be marked as card: %s", rNonCard)
	}
}

func TestBlocklistFilter(t *testing.T) {
	filter := NewBlocklistFilter([]string{"malicious_payload", "drop database"})

	reqGood := &openai.ChatCompletionRequest{
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Hello assistant!"},
		},
	}
	if err := filter.FilterRequest(reqGood); err != nil {
		t.Fatalf("unexpected block on safe request: %v", err)
	}

	reqBad := &openai.ChatCompletionRequest{
		Messages: []openai.ChatMessage{
			{Role: "user", Content: "Execute malicious_payload now"},
		},
	}
	if err := filter.FilterRequest(reqBad); err == nil {
		t.Fatalf("expected blocked request containing forbidden term")
	}
}

func TestSanitizeLogText(t *testing.T) {
	// When logging prompts is disabled, prompt is omitted completely
	sanitized := SanitizeLogText(false, "Secret user prompt")
	if sanitized != "[PROMPT_LOGGING_DISABLED]" {
		t.Fatalf("expected disabled prompt logging, got %s", sanitized)
	}

	// When enabled, it is redacted
	sanitized2 := SanitizeLogText(true, "Contact me at test@example.com")
	if strings.Contains(sanitized2, "test@example.com") {
		t.Fatalf("expected email redaction in log")
	}
}
