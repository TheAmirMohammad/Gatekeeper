package tokens

import (
	"testing"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

func TestCountTextTokens(t *testing.T) {
	text := "Hello world! This is a test of the Gatekeeper token counter."
	count, est := CountTextTokens("gpt-4", text)
	if !est {
		t.Fatalf("expected estimated=true")
	}
	if count < 10 || count > 25 {
		t.Fatalf("unexpected token count: %d", count)
	}
}

func TestCountMessagesTokens(t *testing.T) {
	messages := []openai.ChatMessage{
		{Role: "system", Content: "You are a helpful assistant."},
		{Role: "user", Content: "Hello!"},
	}
	count, _ := CountMessagesTokens("gpt-4", messages)
	// System: 3 framing + ~6 tokens; User: 3 framing + ~2 tokens; +3 primer = ~14 tokens
	if count < 10 || count > 25 {
		t.Fatalf("unexpected prompt token count: %d", count)
	}
}
