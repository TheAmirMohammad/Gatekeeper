package filters

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/gatekeeper/gatekeeper/internal/openai"
)

// RequestFilter inspects or mutates incoming requests.
type RequestFilter interface {
	FilterRequest(req *openai.ChatCompletionRequest) error
}

// ResponseFilter sanitizes or redacts outgoing content.
type ResponseFilter interface {
	FilterResponse(content string) string
}

// Regex patterns for secrets and PII
var (
	emailRegex = regexp.MustCompile(`(?i)[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}`)
	phoneRegex = regexp.MustCompile(`(?:\+?1[-. ]?)?\(?([0-9]{3})\)?[-. ]?([0-9]{3})[-. ]?([0-9]{4})`)
	jwtRegex   = regexp.MustCompile(`\beyJ[a-zA-Z0-9_-]{10,}\.eyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\b`)
	apiKeyRegex = regexp.MustCompile(`\b(?:sk-[a-zA-Z0-9_-]{20,}|sk-ant-[a-zA-Z0-9_-]{20,}|gk_[a-zA-Z0-9_-]{20,})\b`)
	pemKeyRegex = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
	cardRegex   = regexp.MustCompile(`\b(?:\d{4}[ -]?\d{4}[ -]?\d{4}[ -]?\d{4}|\d{4}[ -]?\d{6}[ -]?\d{5}|\d{13,19})\b`)
)

// Redactor performs redaction of PII and secrets on text.
type Redactor struct {
	RedactEmail  bool
	RedactPhone  bool
	RedactCards  bool
	RedactKeys   bool
	RedactJWT    bool
	BlockedWords []string
}

// NewDefaultRedactor creates a redactor with common protections enabled.
func NewDefaultRedactor() *Redactor {
	return &Redactor{
		RedactEmail: true,
		RedactPhone: true,
		RedactCards: true,
		RedactKeys:  true,
		RedactJWT:   true,
	}
}

// Redact cleans sensitive text.
func (r *Redactor) Redact(text string) string {
	if text == "" {
		return ""
	}

	res := text

	// Redact private keys
	if r.RedactKeys {
		res = pemKeyRegex.ReplaceAllString(res, "[REDACTED_PRIVATE_KEY]")
		res = apiKeyRegex.ReplaceAllString(res, "[REDACTED_API_KEY]")
	}

	// Redact JWT tokens
	if r.RedactJWT {
		res = jwtRegex.ReplaceAllString(res, "[REDACTED_JWT]")
	}

	// Redact Email
	if r.RedactEmail {
		res = emailRegex.ReplaceAllString(res, "[REDACTED_EMAIL]")
	}

	// Redact Phone
	if r.RedactPhone {
		res = phoneRegex.ReplaceAllString(res, "[REDACTED_PHONE]")
	}

	// Redact Credit Cards with Luhn check
	if r.RedactCards {
		res = cardRegex.ReplaceAllStringFunc(res, func(match string) string {
			digits := extractDigits(match)
			if len(digits) >= 13 && len(digits) <= 19 && isValidLuhn(digits) {
				return "[REDACTED_CARD]"
			}
			return match
		})
	}

	return res
}

func extractDigits(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if unicode.IsDigit(r) {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

// isValidLuhn validates card number via the Luhn formula.
func isValidLuhn(digits string) bool {
	sum := 0
	alternate := false
	for i := len(digits) - 1; i >= 0; i-- {
		n, err := strconv.Atoi(string(digits[i]))
		if err != nil {
			return false
		}
		if alternate {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		alternate = !alternate
	}
	return sum%10 == 0
}

// BlocklistFilter blocks requests containing forbidden words/terms.
type BlocklistFilter struct {
	BlockedWords []string
}

func NewBlocklistFilter(blocked []string) *BlocklistFilter {
	return &BlocklistFilter{BlockedWords: blocked}
}

func (b *BlocklistFilter) FilterRequest(req *openai.ChatCompletionRequest) error {
	if len(b.BlockedWords) == 0 {
		return nil
	}

	for _, msg := range req.Messages {
		contentLower := strings.ToLower(msg.Content)
		for _, w := range b.BlockedWords {
			if strings.Contains(contentLower, strings.ToLower(w)) {
				return fmt.Errorf("request contains blocked term: %q", w)
			}
		}
	}
	return nil
}

// SanitizeLogText sanitizes any text before writing to server logs.
func SanitizeLogText(logPrompts bool, rawText string) string {
	if !logPrompts {
		return "[PROMPT_LOGGING_DISABLED]"
	}
	redactor := NewDefaultRedactor()
	return redactor.Redact(rawText)
}
