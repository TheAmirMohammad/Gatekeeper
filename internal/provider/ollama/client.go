package ollama

import (
	"net/http"
	"strings"

	"github.com/gatekeeper/gatekeeper/internal/provider"
	"github.com/gatekeeper/gatekeeper/internal/provider/openaicompat"
)

// New creates an Ollama provider using OpenAI compatibility layer.
func New(name, baseURL string, httpClient *http.Client) provider.Provider {
	if baseURL == "" {
		baseURL = "http://localhost:11434/v1"
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	if !strings.HasSuffix(baseURL, "/v1") {
		baseURL += "/v1"
	}
	return openaicompat.New(name, baseURL, "", httpClient)
}
