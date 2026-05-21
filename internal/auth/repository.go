package auth

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repository manages tenants, keys, and policies.
type Repository interface {
	GetTenant(ctx context.Context, id uuid.UUID) (*Tenant, error)
	FindKeysByPrefix(ctx context.Context, prefix string) ([]*APIKey, error)
	CreateTenant(ctx context.Context, tenant *Tenant) error
	CreateAPIKey(ctx context.Context, key *APIKey) error
	RevokeAPIKey(ctx context.Context, keyID uuid.UUID) error
	UpdatePolicy(ctx context.Context, tenantID uuid.UUID, policy Policy) error
}

// PostgresRepository implements Repository on PostgreSQL.
type PostgresRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresRepository(pool *pgxpool.Pool) *PostgresRepository {
	return &PostgresRepository{pool: pool}
}

func (r *PostgresRepository) GetTenant(ctx context.Context, id uuid.UUID) (*Tenant, error) {
	var t Tenant
	query := `SELECT id, name, status, created_at FROM tenants WHERE id = $1`
	err := r.pool.QueryRow(ctx, query, id).Scan(&t.ID, &t.Name, &t.Status, &t.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTenantDisabled
		}
		return nil, err
	}

	var docBytes []byte
	policyQuery := `SELECT doc FROM policies WHERE tenant_id = $1 ORDER BY version DESC LIMIT 1`
	err = r.pool.QueryRow(ctx, policyQuery, id).Scan(&docBytes)
	if err == nil {
		_ = json.Unmarshal(docBytes, &t.Policy)
	} else {
		t.Policy = DefaultPolicy()
	}

	return &t, nil
}

func (r *PostgresRepository) FindKeysByPrefix(ctx context.Context, prefix string) ([]*APIKey, error) {
	query := `SELECT id, tenant_id, prefix, key_hash, label, created_at, revoked_at FROM api_keys WHERE prefix = $1`
	rows, err := r.pool.Query(ctx, query, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var keys []*APIKey
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.TenantID, &k.Prefix, &k.KeyHash, &k.Label, &k.CreatedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		keys = append(keys, &k)
	}
	return keys, rows.Err()
}

func (r *PostgresRepository) CreateTenant(ctx context.Context, tenant *Tenant) error {
	query := `INSERT INTO tenants (id, name, status, created_at) VALUES ($1, $2, $3, $4)`
	_, err := r.pool.Exec(ctx, query, tenant.ID, tenant.Name, tenant.Status, tenant.CreatedAt)
	if err != nil {
		return err
	}

	docBytes, _ := json.Marshal(tenant.Policy)
	pQuery := `INSERT INTO policies (tenant_id, version, doc) VALUES ($1, 1, $2)`
	_, err = r.pool.Exec(ctx, pQuery, tenant.ID, docBytes)
	return err
}

func (r *PostgresRepository) CreateAPIKey(ctx context.Context, key *APIKey) error {
	query := `INSERT INTO api_keys (id, tenant_id, prefix, key_hash, label, created_at) VALUES ($1, $2, $3, $4, $5, $6)`
	_, err := r.pool.Exec(ctx, query, key.ID, key.TenantID, key.Prefix, key.KeyHash, key.Label, key.CreatedAt)
	return err
}

func (r *PostgresRepository) RevokeAPIKey(ctx context.Context, keyID uuid.UUID) error {
	query := `UPDATE api_keys SET revoked_at = NOW() WHERE id = $1`
	_, err := r.pool.Exec(ctx, query, keyID)
	return err
}

func (r *PostgresRepository) UpdatePolicy(ctx context.Context, tenantID uuid.UUID, policy Policy) error {
	docBytes, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	query := `
		INSERT INTO policies (tenant_id, version, doc)
		VALUES ($1, COALESCE((SELECT MAX(version)+1 FROM policies WHERE tenant_id = $1), 1), $2)
	`
	_, err = r.pool.Exec(ctx, query, tenantID, docBytes)
	return err
}

// MemoryRepository provides thread-safe in-memory storage for testing.
type MemoryRepository struct {
	mu      sync.RWMutex
	tenants map[uuid.UUID]*Tenant
	keys    map[uuid.UUID]*APIKey
}

func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{
		tenants: make(map[uuid.UUID]*Tenant),
		keys:    make(map[uuid.UUID]*APIKey),
	}
}

func (m *MemoryRepository) GetTenant(ctx context.Context, id uuid.UUID) (*Tenant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tenants[id]
	if !ok {
		return nil, ErrTenantDisabled
	}
	cpy := *t
	return &cpy, nil
}

func (m *MemoryRepository) FindKeysByPrefix(ctx context.Context, prefix string) ([]*APIKey, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var res []*APIKey
	for _, k := range m.keys {
		if k.Prefix == prefix {
			cpy := *k
			res = append(res, &cpy)
		}
	}
	return res, nil
}

func (m *MemoryRepository) CreateTenant(ctx context.Context, tenant *Tenant) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cpy := *tenant
	m.tenants[tenant.ID] = &cpy
	return nil
}

func (m *MemoryRepository) CreateAPIKey(ctx context.Context, key *APIKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cpy := *key
	m.keys[key.ID] = &cpy
	return nil
}

func (m *MemoryRepository) RevokeAPIKey(ctx context.Context, keyID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if k, ok := m.keys[keyID]; ok {
		now := time.Now()
		k.RevokedAt = &now
	}
	return nil
}

func (m *MemoryRepository) UpdatePolicy(ctx context.Context, tenantID uuid.UUID, policy Policy) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tenants[tenantID]; ok {
		t.Policy = policy
	}
	return nil
}
