package tenant

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("tenant not found")

// Repo is the persistence interface consumed by tenant.Service. The pgx
// implementation is *Repository; tests inject fakes.
type Repo interface {
	Create(ctx context.Context, t *Tenant) error
	Get(ctx context.Context, id uuid.UUID) (*Tenant, error)
	List(ctx context.Context) ([]*Tenant, error)
	UpdateJWTAndLimits(ctx context.Context, t *Tenant) error
	UpdateAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error
	UpdateResolverState(ctx context.Context, id uuid.UUID, synced bool, errMsg *string) error
	SetStatus(ctx context.Context, id uuid.UUID, status string) error
	SoftDelete(ctx context.Context, id uuid.UUID) error
	SaveEncryptedSeed(ctx context.Context, id uuid.UUID, enc, nonce []byte) error
	LoadEncryptedSeed(ctx context.Context, id uuid.UUID) (enc, nonce []byte, err error)
}

type Tenant struct {
	ID               uuid.UUID  `json:"id"`
	Name             string     `json:"name"`
	Slug             string     `json:"slug"`
	AccountPublicKey string     `json:"account_public_key"`
	AccountJWT       string     `json:"account_jwt"`
	JSMemoryStorage  int64      `json:"js_max_memory_storage"`
	JSDiskStorage    int64      `json:"js_max_disk_storage"`
	JSMaxStreams     int32      `json:"js_max_streams"`
	JSMaxConsumers   int32      `json:"js_max_consumers"`
	MaxConnections   int32      `json:"max_connections"`
	MaxSubscriptions int32      `json:"max_subscriptions"`
	Status           string     `json:"status"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	ResolverSynced   bool       `json:"resolver_synced"`
	ResolverError    *string    `json:"resolver_error,omitempty"`
	SyncedAt         *time.Time `json:"synced_at,omitempty"`
}

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

var _ Repo = (*Repository)(nil)

const insertTenantSQL = `
INSERT INTO tenants (
  name, slug, account_public_key, account_jwt,
  js_max_memory_storage, js_max_disk_storage, js_max_streams, js_max_consumers,
  max_connections, max_subscriptions
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
RETURNING id, created_at, updated_at
`

func (r *Repository) Create(ctx context.Context, t *Tenant) error {
	return r.pool.QueryRow(ctx, insertTenantSQL,
		t.Name, t.Slug, t.AccountPublicKey, t.AccountJWT,
		t.JSMemoryStorage, t.JSDiskStorage, t.JSMaxStreams, t.JSMaxConsumers,
		t.MaxConnections, t.MaxSubscriptions,
	).Scan(&t.ID, &t.CreatedAt, &t.UpdatedAt)
}

const selectTenantSQL = `
SELECT id, name, slug, account_public_key, account_jwt,
       js_max_memory_storage, js_max_disk_storage, js_max_streams, js_max_consumers,
       max_connections, max_subscriptions, status, created_at, updated_at,
       resolver_synced, resolver_error, synced_at
FROM tenants
WHERE id = $1 AND status <> 'deleted'
`

func (r *Repository) Get(ctx context.Context, id uuid.UUID) (*Tenant, error) {
	t := &Tenant{}
	err := r.pool.QueryRow(ctx, selectTenantSQL, id).Scan(
		&t.ID, &t.Name, &t.Slug, &t.AccountPublicKey, &t.AccountJWT,
		&t.JSMemoryStorage, &t.JSDiskStorage, &t.JSMaxStreams, &t.JSMaxConsumers,
		&t.MaxConnections, &t.MaxSubscriptions, &t.Status,
		&t.CreatedAt, &t.UpdatedAt,
		&t.ResolverSynced, &t.ResolverError, &t.SyncedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

const listTenantsSQL = `
SELECT id, name, slug, account_public_key, account_jwt,
       js_max_memory_storage, js_max_disk_storage, js_max_streams, js_max_consumers,
       max_connections, max_subscriptions, status, created_at, updated_at,
       resolver_synced, resolver_error, synced_at
FROM tenants
WHERE status <> 'deleted'
ORDER BY created_at DESC
`

func (r *Repository) List(ctx context.Context) ([]*Tenant, error) {
	rows, err := r.pool.Query(ctx, listTenantsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Tenant
	for rows.Next() {
		t := &Tenant{}
		if err := rows.Scan(
			&t.ID, &t.Name, &t.Slug, &t.AccountPublicKey, &t.AccountJWT,
			&t.JSMemoryStorage, &t.JSDiskStorage, &t.JSMaxStreams, &t.JSMaxConsumers,
			&t.MaxConnections, &t.MaxSubscriptions, &t.Status,
			&t.CreatedAt, &t.UpdatedAt,
			&t.ResolverSynced, &t.ResolverError, &t.SyncedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

const updateTenantJWTAndLimitsSQL = `
UPDATE tenants SET
  account_jwt = $2,
  js_max_memory_storage = $3,
  js_max_disk_storage = $4,
  js_max_streams = $5,
  js_max_consumers = $6,
  max_connections = $7,
  max_subscriptions = $8,
  updated_at = NOW()
WHERE id = $1
RETURNING updated_at
`

func (r *Repository) UpdateJWTAndLimits(ctx context.Context, t *Tenant) error {
	return r.pool.QueryRow(ctx, updateTenantJWTAndLimitsSQL,
		t.ID, t.AccountJWT,
		t.JSMemoryStorage, t.JSDiskStorage, t.JSMaxStreams, t.JSMaxConsumers,
		t.MaxConnections, t.MaxSubscriptions,
	).Scan(&t.UpdatedAt)
}

const setStatusSQL = `UPDATE tenants SET status = $2, updated_at = NOW() WHERE id = $1`

func (r *Repository) SetStatus(ctx context.Context, id uuid.UUID, status string) error {
	_, err := r.pool.Exec(ctx, setStatusSQL, id, status)
	return err
}

const deleteTenantSQL = `UPDATE tenants SET status = 'deleted', updated_at = NOW() WHERE id = $1`

func (r *Repository) SoftDelete(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, deleteTenantSQL, id)
	return err
}

const insertSeedSQL = `
INSERT INTO tenant_keys (tenant_id, encrypted_seed, nonce, key_version)
VALUES ($1, $2, $3, 1)
ON CONFLICT (tenant_id) DO UPDATE SET
  encrypted_seed = EXCLUDED.encrypted_seed,
  nonce          = EXCLUDED.nonce,
  key_version    = tenant_keys.key_version + 1
`

func (r *Repository) SaveEncryptedSeed(ctx context.Context, id uuid.UUID, enc, nonce []byte) error {
	_, err := r.pool.Exec(ctx, insertSeedSQL, id, enc, nonce)
	return err
}

const selectSeedSQL = `SELECT encrypted_seed, nonce FROM tenant_keys WHERE tenant_id = $1`

func (r *Repository) LoadEncryptedSeed(ctx context.Context, id uuid.UUID) (enc, nonce []byte, err error) {
	err = r.pool.QueryRow(ctx, selectSeedSQL, id).Scan(&enc, &nonce)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	return
}

const updateAccountJWTSQL = `UPDATE tenants SET account_jwt = $2, updated_at = NOW() WHERE id = $1`

func (r *Repository) UpdateAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error {
	_, err := r.pool.Exec(ctx, updateAccountJWTSQL, id, jwtStr)
	return err
}

const updateResolverStateSQL = `
UPDATE tenants SET
  resolver_synced = $2,
  resolver_error  = $3,
  synced_at       = CASE WHEN $2 THEN NOW() ELSE synced_at END,
  updated_at      = NOW()
WHERE id = $1
`

func (r *Repository) UpdateResolverState(ctx context.Context, id uuid.UUID, synced bool, errMsg *string) error {
	_, err := r.pool.Exec(ctx, updateResolverStateSQL, id, synced, errMsg)
	return err
}

// Pool exposes the underlying pool for direct SQL when service methods need it.
func (r *Repository) Pool() *pgxpool.Pool { return r.pool }

var _ = time.Now
