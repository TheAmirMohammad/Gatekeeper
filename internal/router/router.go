package router

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gatekeeper/gatekeeper/internal/auth"
	"github.com/gatekeeper/gatekeeper/internal/breaker"
	"github.com/gatekeeper/gatekeeper/internal/openai"
	"github.com/gatekeeper/gatekeeper/internal/provider"
)

// Target represents a resolved provider and concrete model name.
type Target struct {
	ProviderName string
	ModelName    string
	Provider     provider.Provider
}

// Router routes requests across model aliases, providers, fallback chains, and circuit breakers.
type Router struct {
	providers map[string]provider.Provider
	breaker   breaker.CircuitBreaker
}

// NewRouter initializes the routing engine.
func NewRouter(providers map[string]provider.Provider, cb breaker.CircuitBreaker) *Router {
	return &Router{
		providers: providers,
		breaker:   cb,
	}
}

// ResolveChain returns the ordered candidate targets for a model under tenant policy.
func (r *Router) ResolveChain(reqModel string, policy auth.Policy) ([]Target, error) {
	// Verify allowed models
	if !isModelAllowed(reqModel, policy.AllowedModels) {
		return nil, fmt.Errorf("model %q is not in the allowed models for tenant", reqModel)
	}

	var candidateModels []string
	// Check if alias
	if chain, ok := policy.Aliases[reqModel]; ok && len(chain) > 0 {
		candidateModels = append(candidateModels, chain...)
	} else {
		candidateModels = append(candidateModels, reqModel)
		// Check fallback chains
		if fallbacks, ok := policy.FallbackChains[reqModel]; ok {
			candidateModels = append(candidateModels, fallbacks...)
		}
	}

	var targets []Target
	for _, m := range candidateModels {
		t, err := r.resolveTarget(m)
		if err == nil {
			targets = append(targets, t)
		}
	}

	if len(targets) == 0 {
		return nil, fmt.Errorf("no available providers configured for model %q", reqModel)
	}

	return targets, nil
}

func (r *Router) resolveTarget(modelStr string) (Target, error) {
	// Support explicit provider/model syntax: e.g. "anthropic/claude-3-5-sonnet"
	parts := strings.SplitN(modelStr, "/", 2)
	if len(parts) == 2 {
		pName, mName := parts[0], parts[1]
		if p, ok := r.providers[pName]; ok {
			return Target{ProviderName: pName, ModelName: mName, Provider: p}, nil
		}
	}

	// Heuristic provider routing
	switch {
	case strings.HasPrefix(modelStr, "claude-"):
		if p, ok := r.providers["anthropic"]; ok {
			return Target{ProviderName: "anthropic", ModelName: modelStr, Provider: p}, nil
		}
	case strings.HasPrefix(modelStr, "gemini-"):
		if p, ok := r.providers["gemini"]; ok {
			return Target{ProviderName: "gemini", ModelName: modelStr, Provider: p}, nil
		}
	case strings.HasPrefix(modelStr, "llama") || strings.HasPrefix(modelStr, "mistral"):
		if p, ok := r.providers["ollama"]; ok {
			return Target{ProviderName: "ollama", ModelName: modelStr, Provider: p}, nil
		}
	case strings.HasPrefix(modelStr, "mock-"):
		if p, ok := r.providers["mock"]; ok {
			return Target{ProviderName: "mock", ModelName: modelStr, Provider: p}, nil
		}
	}

	// Fallback to default or mock provider
	if p, ok := r.providers["mock"]; ok {
		return Target{ProviderName: "mock", ModelName: modelStr, Provider: p}, nil
	}
	for name, p := range r.providers {
		return Target{ProviderName: name, ModelName: modelStr, Provider: p}, nil
	}

	return Target{}, fmt.Errorf("provider not found for %s", modelStr)
}

func isModelAllowed(model string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		if a == "*" || strings.EqualFold(a, model) {
			return true
		}
	}
	return false
}

// ExecuteChat executes non-streaming chat across the fallback chain with breaker checks.
func (r *Router) ExecuteChat(ctx context.Context, req *openai.ChatCompletionRequest, policy auth.Policy) (*openai.ChatCompletionResponse, Target, int, error) {
	targets, err := r.ResolveChain(req.Model, policy)
	if err != nil {
		return nil, Target{}, 0, err
	}

	var lastErr error
	var attemptErrs []string
	attempts := 0

	for _, target := range targets {
		attempts++
		if r.breaker != nil && !r.breaker.Allow(ctx, target.ProviderName, target.ModelName) {
			lastErr = fmt.Errorf("%s/%s: circuit breaker OPEN", target.ProviderName, target.ModelName)
			attemptErrs = append(attemptErrs, lastErr.Error())
			continue
		}

		targetReq := *req
		targetReq.Model = target.ModelName

		resp, err := target.Provider.Chat(ctx, &targetReq)
		if err == nil {
			if r.breaker != nil {
				r.breaker.RecordSuccess(ctx, target.ProviderName, target.ModelName)
			}
			return resp, target, attempts, nil
		}

		lastErr = err
		// Check retryability
		var normErr *provider.NormalizedError
		if errors.As(err, &normErr) && !normErr.Retryable {
			// Non-retryable error (e.g. 400 Bad Request, 401 Auth) -> return immediately
			return nil, target, attempts, err
		}

		// Record failure
		if r.breaker != nil {
			r.breaker.RecordFailure(ctx, target.ProviderName, target.ModelName)
		}
		attemptErrs = append(attemptErrs, fmt.Sprintf("%s/%s failed: %v", target.ProviderName, target.ModelName, err))
	}

	if lastErr != nil {
		return nil, Target{}, attempts, lastErr
	}
	return nil, Target{}, attempts, fmt.Errorf("all providers in fallback chain failed (attempts: %d): %s", attempts, strings.Join(attemptErrs, "; "))
}

// ExecuteStream initiates streaming across the fallback chain before the first byte is sent.
func (r *Router) ExecuteStream(ctx context.Context, req *openai.ChatCompletionRequest, policy auth.Policy) (provider.Stream, Target, int, error) {
	targets, err := r.ResolveChain(req.Model, policy)
	if err != nil {
		return nil, Target{}, 0, err
	}

	var lastErr error
	var attemptErrs []string
	attempts := 0

	for _, target := range targets {
		attempts++
		if r.breaker != nil && !r.breaker.Allow(ctx, target.ProviderName, target.ModelName) {
			lastErr = fmt.Errorf("%s/%s: circuit breaker OPEN", target.ProviderName, target.ModelName)
			attemptErrs = append(attemptErrs, lastErr.Error())
			continue
		}

		targetReq := *req
		targetReq.Model = target.ModelName

		stream, err := target.Provider.ChatStream(ctx, &targetReq)
		if err == nil {
			if r.breaker != nil {
				r.breaker.RecordSuccess(ctx, target.ProviderName, target.ModelName)
			}
			return stream, target, attempts, nil
		}

		lastErr = err
		var normErr *provider.NormalizedError
		if errors.As(err, &normErr) && !normErr.Retryable {
			return nil, target, attempts, err
		}

		if r.breaker != nil {
			r.breaker.RecordFailure(ctx, target.ProviderName, target.ModelName)
		}
		attemptErrs = append(attemptErrs, fmt.Sprintf("%s/%s failed: %v", target.ProviderName, target.ModelName, err))
	}

	if lastErr != nil {
		return nil, Target{}, attempts, lastErr
	}
	return nil, Target{}, attempts, fmt.Errorf("all providers in fallback chain failed (attempts: %d): %s", attempts, strings.Join(attemptErrs, "; "))
}
