package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ErrInvalidKey is returned when the key is not recognized or fails validation.
var ErrInvalidKey = errors.New("invalid api key")

// ErrRevokedKey is returned when the key has been revoked.
var ErrRevokedKey = errors.New("api key has been revoked")

// ErrTenantDisabled is returned when the tenant is suspended.
var ErrTenantDisabled = errors.New("tenant is disabled")

// Policy defines the tenant policy doc.
type Policy struct {
	AllowedModels   []string            `json:"allowed_models"`
	Aliases         map[string][]string `json:"aliases"`
	FallbackChains  map[string][]string `json:"fallback_chains"`
	RequestsPerMin  int                 `json:"requests_per_min"`
	TokensPerMin    int                 `json:"tokens_per_min"`
	MonthlyBudget   int64               `json:"monthly_budget_micros"`
	CacheAllowed    bool                `json:"cache_allowed"`
	CacheTTLSeconds int                 `json:"cache_ttl_seconds"`
	LogPrompts      bool                `json:"log_prompts"`
	MaxBodyBytes    int64               `json:"max_body_bytes"`
}

// DefaultPolicy returns a permissive default policy.
func DefaultPolicy() Policy {
	return Policy{
		AllowedModels: []string{"*"},
		Aliases: map[string][]string{
			"fast":  {"mock-echo", "gemini-1.5-flash"},
			"smart": {"mock-echo", "claude-3-5-sonnet-20241022"},
			"local": {"mock-echo", "llama3.2"},
		},
		FallbackChains: map[string][]string{
			"claude-3-5-sonnet-20241022": {"gemini-1.5-flash", "mock-echo"},
		},
		RequestsPerMin:  120,
		TokensPerMin:    100000,
		MonthlyBudget:   100_000_000, // $100.00
		CacheAllowed:    true,
		CacheTTLSeconds: 300,
		LogPrompts:      false,
		MaxBodyBytes:    2 << 20, // 2MB
	}
}

// Tenant represents an authorized tenant.
type Tenant struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"` // active, suspended
	CreatedAt time.Time `json:"created_at"`
	Policy    Policy    `json:"policy"`
}

// APIKey represents a generated API key record.
type APIKey struct {
	ID        uuid.UUID  `json:"id"`
	TenantID  uuid.UUID  `json:"tenant_id"`
	Prefix    string     `json:"prefix"`
	KeyHash   []byte     `json:"-"`
	Label     string     `json:"label"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// HashKey computes SHA-256 digest of key.
func HashKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

// VerifyKey performs constant time comparison of key hash.
func VerifyKey(key string, expectedHash []byte) bool {
	computed := HashKey(key)
	return subtle.ConstantTimeCompare(computed, expectedHash) == 1
}

const base62Chars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func randomBase62(n int) (string, error) {
	bytes := make([]byte, n)
	for i := 0; i < n; i++ {
		num, err := rand.Int(rand.Reader, big.NewInt(int64(len(base62Chars))))
		if err != nil {
			return "", err
		}
		bytes[i] = base62Chars[num.Int64()]
	}
	return string(bytes), nil
}

// GenerateAPIKey generates a random high-entropy API key in format gk_<prefix>_<base62>.
func GenerateAPIKey(prefix string) (fullKey string, shortPrefix string, hash []byte, err error) {
	if prefix == "" {
		prefix = "live"
	}
	prefix = strings.TrimPrefix(prefix, "gk_")
	randomSecret, err := randomBase62(32)
	if err != nil {
		return "", "", nil, fmt.Errorf("failed to generate random bytes: %w", err)
	}

	shortPrefix = prefix
	fullKey = fmt.Sprintf("gk_%s_%s", prefix, randomSecret)
	hash = HashKey(fullKey)
	return fullKey, shortPrefix, hash, nil
}

// InvalidationMessage is published over Redis to notify other instances.
type InvalidationMessage struct {
	Type     string `json:"type"` // "revoke_key", "policy_update"
	Prefix   string `json:"prefix,omitempty"`
	TenantID string `json:"tenant_id,omitempty"`
}
