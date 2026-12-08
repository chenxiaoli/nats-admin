package tenant

import (
	"context"
	"fmt"
	"log"
	"regexp"

	"github.com/chenxiaoli/nats-admin/internal/crypto"
	"github.com/chenxiaoli/nats-admin/internal/operator"
	"github.com/google/uuid"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

var slugRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,48}[a-z0-9])?$`)

type CreateRequest struct {
	Name             string
	Slug             string
	JSMemoryStorage  int64
	JSDiskStorage    int64
	JSMaxStreams     int32
	JSMaxConsumers   int32
	MaxConnections   int32
	MaxSubscriptions int32
}

// Pusher is the resolver-facing dependency of Service; *Resolver implements it.
type Pusher interface {
	Push(ctx context.Context, accountJWT string) error
	Delete(ctx context.Context, accountPubKey string) error
}

type Service struct {
	repo     Repo
	resolver Pusher
	op       *operator.Operator
	master   []byte
}

func NewService(repo Repo, res Pusher, op *operator.Operator, master []byte) *Service {
	return &Service{repo: repo, resolver: res, op: op, master: master}
}

// pushAndRecord pushes an account JWT through the resolver and persists the
// sync outcome. Every push site must go through it — a tenant must never be
// usable while its account JWT is absent from the resolver.
func (s *Service) pushAndRecord(ctx context.Context, id uuid.UUID, jwtStr string) error {
	if s.resolver == nil {
		msg := "resolver unavailable: system account connection down"
		s.recordState(ctx, id, false, &msg)
		return fmt.Errorf("%w: %s", ErrPushUnreachable, msg)
	}
	if err := s.resolver.Push(ctx, jwtStr); err != nil {
		msg := err.Error()
		s.recordState(ctx, id, false, &msg)
		return err
	}
	s.recordState(ctx, id, true, nil)
	return nil
}

func (s *Service) recordState(ctx context.Context, id uuid.UUID, synced bool, errMsg *string) {
	if err := s.repo.UpdateResolverState(ctx, id, synced, errMsg); err != nil {
		log.Printf("warn: persist resolver state for %s: %v", id, err)
	}
}

type Created struct {
	Tenant *Tenant
	Seed   string
}

func (s *Service) Create(ctx context.Context, req CreateRequest) (*Created, error) {
	if !slugRe.MatchString(req.Slug) {
		return nil, fmt.Errorf("invalid slug: %q", req.Slug)
	}

	akp, err := nkeys.CreateAccount()
	if err != nil {
		return nil, fmt.Errorf("create account nkey: %w", err)
	}
	apub, _ := akp.PublicKey()
	aseed, _ := akp.Seed()

	claims := operator.NewAccountClaims(apub, req.Name)
	claims.Limits.JetStreamLimits = jwt.JetStreamLimits{
		MemoryStorage: req.JSMemoryStorage,
		DiskStorage:   req.JSDiskStorage,
		Streams:       int64(req.JSMaxStreams),
		Consumer:      int64(req.JSMaxConsumers),
	}
	if req.MaxConnections > 0 {
		claims.Limits.Conn = int64(req.MaxConnections)
	}
	if req.MaxSubscriptions > 0 {
		claims.Limits.Subs = int64(req.MaxSubscriptions)
	}
	operatorJWT, err := s.op.SignAccountClaims(claims)
	if err != nil {
		return nil, fmt.Errorf("sign account jwt: %w", err)
	}

	t := &Tenant{
		Name:             req.Name,
		Slug:             req.Slug,
		AccountPublicKey: apub,
		AccountJWT:       operatorJWT,
		JSMemoryStorage:  req.JSMemoryStorage,
		JSDiskStorage:    req.JSDiskStorage,
		JSMaxStreams:     req.JSMaxStreams,
		JSMaxConsumers:   req.JSMaxConsumers,
		MaxConnections:   req.MaxConnections,
		MaxSubscriptions: req.MaxSubscriptions,
		Status:           "active",
	}

	if err := s.repo.Create(ctx, t); err != nil {
		return nil, fmt.Errorf("insert tenant: %w", err)
	}

	enc, nonce, err := crypto.Encrypt(s.master, aseed)
	if err != nil {
		_ = s.repo.SoftDelete(ctx, t.ID)
		return nil, fmt.Errorf("encrypt account seed: %w", err)
	}
	if err := s.repo.SaveEncryptedSeed(ctx, t.ID, enc, nonce); err != nil {
		_ = s.repo.SoftDelete(ctx, t.ID)
		return nil, fmt.Errorf("save encrypted seed: %w", err)
	}

	if err := s.pushAndRecord(ctx, t.ID, operatorJWT); err != nil {
		_ = s.repo.SoftDelete(ctx, t.ID)
		return nil, fmt.Errorf("push account jwt: %w", err)
	}

	return &Created{Tenant: t, Seed: string(aseed)}, nil
}

func (s *Service) UpdateLimits(ctx context.Context, id uuid.UUID, req CreateRequest) (*Tenant, error) {
	t, err := s.repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	claims, err := jwt.DecodeAccountClaims(t.AccountJWT)
	if err != nil {
		return nil, fmt.Errorf("decode current account jwt: %w", err)
	}
	claims.Limits.JetStreamLimits = jwt.JetStreamLimits{
		MemoryStorage: req.JSMemoryStorage,
		DiskStorage:   req.JSDiskStorage,
		Streams:       int64(req.JSMaxStreams),
		Consumer:      int64(req.JSMaxConsumers),
	}
	claims.Limits.Conn = int64(req.MaxConnections)
	claims.Limits.Subs = int64(req.MaxSubscriptions)

	newJWT, err := s.op.SignAccountClaims(claims)
	if err != nil {
		return nil, fmt.Errorf("re-sign: %w", err)
	}
	t.AccountJWT = newJWT
	t.JSMemoryStorage = req.JSMemoryStorage
	t.JSDiskStorage = req.JSDiskStorage
	t.JSMaxStreams = req.JSMaxStreams
	t.JSMaxConsumers = req.JSMaxConsumers
	t.MaxConnections = req.MaxConnections
	t.MaxSubscriptions = req.MaxSubscriptions

	if err := s.repo.UpdateJWTAndLimits(ctx, t); err != nil {
		return nil, err
	}
	if err := s.pushAndRecord(ctx, id, newJWT); err != nil {
		return nil, fmt.Errorf("limits 已写入 DB，但 push 失败已记录（resolver_error），后台周期 reconcile 会自动重推；也可在管理后台手动重推: %w", err)
	}
	return t, nil
}

func (s *Service) Suspend(ctx context.Context, id uuid.UUID) error {
	t, err := s.repo.Get(ctx, id)
	if err != nil {
		return err
	}
	if s.resolver != nil {
		if err := s.resolver.Delete(ctx, t.AccountPublicKey); err != nil {
			return err
		}
	}
	return s.repo.SetStatus(ctx, id, "suspended")
}

func (s *Service) Activate(ctx context.Context, id uuid.UUID) error {
	t, err := s.repo.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := s.pushAndRecord(ctx, id, t.AccountJWT); err != nil {
		return err
	}
	return s.repo.SetStatus(ctx, id, "active")
}

func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	t, err := s.repo.Get(ctx, id)
	if err != nil {
		return err
	}
	if s.resolver != nil {
		// The account must leave the resolver before the tenant is marked
		// deleted — otherwise the DB claims the tenant is gone while its
		// account JWT still grants access.
		if err := s.resolver.Delete(ctx, t.AccountPublicKey); err != nil {
			return fmt.Errorf("delete account from resolver: %w", err)
		}
	}
	return s.repo.SoftDelete(ctx, id)
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Tenant, error) {
	return s.repo.Get(ctx, id)
}

func (s *Service) List(ctx context.Context) ([]*Tenant, error) {
	return s.repo.List(ctx)
}

func (s *Service) AccountSeedForSigning(ctx context.Context, id uuid.UUID) (string, error) {
	enc, nonce, err := s.repo.LoadEncryptedSeed(ctx, id)
	if err != nil {
		return "", err
	}
	pt, err := crypto.Decrypt(s.master, enc, nonce)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

// AccountKeyPair returns the decrypted account NKey for a tenant. Callers
// that need to sign user JWTs (e.g. the JetStream manager when establishing
// per-tenant connections) use this to derive user credentials.
func (s *Service) AccountKeyPair(ctx context.Context, id uuid.UUID) (nkeys.KeyPair, error) {
	seed, err := s.AccountSeedForSigning(ctx, id)
	if err != nil {
		return nil, err
	}
	return nkeys.FromSeed([]byte(seed))
}

// UpdateAccountJWT overwrites the tenants.account_jwt column.
func (s *Service) UpdateAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error {
	return s.repo.UpdateAccountJWT(ctx, id, jwtStr)
}

// PushAccountJWT pushes the given JWT string to the NATS resolver and
// records the sync outcome for the tenant.
func (s *Service) PushAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error {
	return s.pushAndRecord(ctx, id, jwtStr)
}

// ReconcileResult is the per-tenant outcome of a reconcile pass.
type ReconcileResult struct {
	TenantID         uuid.UUID `json:"tenant_id"`
	Name             string    `json:"name"`
	AccountPublicKey string    `json:"account_public_key"`
	OK               bool      `json:"ok"`
	Error            string    `json:"error,omitempty"`
}

// ReconcileAll pushes every active tenant's account JWT to the resolver,
// persisting per-tenant sync state. Idempotent: $SYS.REQ.CLAIMS.UPDATE
// overwrites the existing entry. Used at startup and periodically so a
// wiped resolver is repopulated from the DB without manual intervention.
func (s *Service) ReconcileAll(ctx context.Context) ([]ReconcileResult, error) {
	tenants, err := s.repo.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	var results []ReconcileResult
	for _, t := range tenants {
		if t.Status != "active" {
			continue
		}
		r := ReconcileResult{
			TenantID:         t.ID,
			Name:             t.Name,
			AccountPublicKey: t.AccountPublicKey,
			OK:               true,
		}
		if err := s.pushAndRecord(ctx, t.ID, t.AccountJWT); err != nil {
			r.OK = false
			r.Error = err.Error()
		}
		results = append(results, r)
	}
	return results, nil
}
