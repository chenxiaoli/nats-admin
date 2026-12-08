package tenant

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chenxiaoli/nats-admin/internal/operator"
	"github.com/google/uuid"
	"github.com/nats-io/nkeys"
)

// --- fake Repo ---

type fakeRepo struct {
	tenants     map[uuid.UUID]*Tenant
	seeds       map[uuid.UUID][]byte
	stateCalls  map[uuid.UUID][]fakeState
	softDeleted []uuid.UUID
}

type fakeState struct {
	synced bool
	errMsg *string
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{tenants: map[uuid.UUID]*Tenant{}, seeds: map[uuid.UUID][]byte{}, stateCalls: map[uuid.UUID][]fakeState{}}
}

func (f *fakeRepo) Create(_ context.Context, t *Tenant) error {
	t.ID, t.CreatedAt, t.UpdatedAt = uuid.New(), mustNow(), mustNow()
	f.tenants[t.ID] = t
	return nil
}
func (f *fakeRepo) Get(_ context.Context, id uuid.UUID) (*Tenant, error) {
	if t, ok := f.tenants[id]; ok && t.Status != "deleted" {
		return t, nil
	}
	return nil, ErrNotFound
}
func (f *fakeRepo) List(_ context.Context) ([]*Tenant, error) {
	var out []*Tenant
	for _, t := range f.tenants {
		out = append(out, t)
	}
	return out, nil
}
func (f *fakeRepo) UpdateJWTAndLimits(_ context.Context, t *Tenant) error { f.tenants[t.ID] = t; return nil }
func (f *fakeRepo) UpdateAccountJWT(_ context.Context, id uuid.UUID, jwt string) error {
	f.tenants[id].AccountJWT = jwt
	return nil
}
func (f *fakeRepo) UpdateResolverState(_ context.Context, id uuid.UUID, synced bool, errMsg *string) error {
	f.stateCalls[id] = append(f.stateCalls[id], fakeState{synced, errMsg})
	if t, ok := f.tenants[id]; ok {
		t.ResolverSynced = synced
		t.ResolverError = errMsg
	}
	return nil
}
func (f *fakeRepo) SetStatus(_ context.Context, id uuid.UUID, status string) error {
	f.tenants[id].Status = status
	return nil
}
func (f *fakeRepo) SoftDelete(_ context.Context, id uuid.UUID) error {
	f.softDeleted = append(f.softDeleted, id)
	f.tenants[id].Status = "deleted"
	return nil
}
func (f *fakeRepo) SaveEncryptedSeed(_ context.Context, id uuid.UUID, enc, _ []byte) error {
	f.seeds[id] = enc
	return nil
}
func (f *fakeRepo) LoadEncryptedSeed(_ context.Context, id uuid.UUID) ([]byte, []byte, error) {
	enc, ok := f.seeds[id]
	if !ok {
		return nil, nil, ErrNotFound
	}
	return enc, nil, nil
}

// --- fake Pusher ---

type fakePusher struct {
	err       error
	deleteErr error
	pushes    []string
	deletes   []string
}

func (f *fakePusher) Push(_ context.Context, jwt string) error {
	if f.err != nil {
		return errors.Join(ErrPushRejected, f.err)
	}
	f.pushes = append(f.pushes, jwt)
	return nil
}
func (f *fakePusher) Delete(_ context.Context, pub string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deletes = append(f.deletes, pub)
	return nil
}

// --- helpers ---

func mustNow() time.Time { return time.Now().UTC() }

func newTestService(t *testing.T, pusher Pusher) (*Service, *fakeRepo) {
	t.Helper()
	okp, _ := nkeys.CreateOperator()
	seed, _ := okp.Seed()
	t.Setenv("OPERATOR_SEED", string(seed))
	op, err := operator.LoadFromEnv()
	if err != nil {
		t.Fatalf("load operator: %v", err)
	}
	master := make([]byte, 32)
	repo := newFakeRepo()
	return NewService(repo, pusher, op, master), repo
}

func TestCreate_ResolverNil_HardFailsAndRollsBack(t *testing.T) {
	svc, repo := newTestService(t, nil)

	_, err := svc.Create(context.Background(), CreateRequest{Name: "acme", Slug: "acme"})
	if !errors.Is(err, ErrPushUnreachable) {
		t.Fatalf("expected ErrPushUnreachable, got %v", err)
	}
	if len(repo.softDeleted) != 1 {
		t.Fatalf("expected rollback soft-delete, got %d", len(repo.softDeleted))
	}
	got, err := repo.Get(context.Background(), repo.softDeleted[0])
	if !errors.Is(err, ErrNotFound) && got != nil {
		t.Fatalf("tenant should be gone, got %v %v", got, err)
	}
}

func TestCreate_Success_RecordsSynced(t *testing.T) {
	svc, repo := newTestService(t, &fakePusher{})

	out, err := svc.Create(context.Background(), CreateRequest{Name: "acme", Slug: "acme"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	st := repo.tenants[out.Tenant.ID]
	if !st.ResolverSynced || st.ResolverError != nil {
		t.Fatalf("expected synced state, got %+v", st)
	}
}

func TestCreate_PushRejected_RecordsErrorAndRollsBack(t *testing.T) {
	pushErr := errors.New("operator signature mismatch")
	svc, repo := newTestService(t, &fakePusher{err: pushErr})

	_, err := svc.Create(context.Background(), CreateRequest{Name: "acme", Slug: "acme"})
	if !errors.Is(err, ErrPushRejected) {
		t.Fatalf("expected ErrPushRejected, got %v", err)
	}
	if len(repo.softDeleted) != 1 {
		t.Fatalf("expected rollback, got %d", len(repo.softDeleted))
	}
	id := repo.softDeleted[0]
	calls := repo.stateCalls[id]
	if len(calls) != 1 || calls[0].synced {
		t.Fatalf("expected one failed state record, got %+v", calls)
	}
	if calls[0].errMsg == nil || !strings.Contains(*calls[0].errMsg, "operator signature mismatch") {
		t.Fatalf("expected error text preserved, got %+v", calls[0])
	}
}

func TestReconcileAll_OnlyActive_WithDetail(t *testing.T) {
	svc, repo := newTestService(t, &fakePusher{})
	ctx := context.Background()

	a := &Tenant{Name: "a", Slug: "a", Status: "active", AccountPublicKey: "AAA", AccountJWT: "jwta"}
	b := &Tenant{Name: "b", Slug: "b", Status: "suspended", AccountPublicKey: "BBB", AccountJWT: "jwtb"}
	for _, tt := range []*Tenant{a, b} {
		_ = svc.repo.Create(ctx, tt)
	}

	results, err := svc.ReconcileAll(ctx)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result (skip suspended), got %d", len(results))
	}
	r := results[0]
	if r.Name != "a" || r.AccountPublicKey != "AAA" || !r.OK || r.Error != "" {
		t.Fatalf("unexpected result: %+v", r)
	}
	if !repo.tenants[a.ID].ResolverSynced {
		t.Fatal("active tenant should be synced after reconcile")
	}
	if repo.tenants[b.ID].ResolverSynced {
		t.Fatal("suspended tenant must not be touched")
	}
}

func TestReconcileAll_FailureCarriesErrorText(t *testing.T) {
	pushErr := errors.New("resolver rejected claim push: bad signature")
	svc, _ := newTestService(t, &fakePusher{err: pushErr})
	ctx := context.Background()
	_ = svc.repo.Create(ctx, &Tenant{Name: "a", Slug: "a", Status: "active", AccountPublicKey: "AAA", AccountJWT: "jwta"})

	results, err := svc.ReconcileAll(ctx)
	if err != nil {
		t.Fatalf("reconcile list error: %v", err)
	}
	if len(results) != 1 || results[0].OK || !strings.Contains(results[0].Error, "bad signature") {
		t.Fatalf("expected failed detail with reason, got %+v", results)
	}
}

func TestActivate_PushFailure_RecordedNotSilent(t *testing.T) {
	svc, repo := newTestService(t, nil)
	suspended := &Tenant{Name: "x", Slug: "x", Status: "suspended"}
	if err := svc.repo.Create(context.Background(), suspended); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	id := suspended.ID

	if err := svc.Activate(context.Background(), id); !errors.Is(err, ErrPushUnreachable) {
		t.Fatalf("expected ErrPushUnreachable, got %v", err)
	}
	if calls := repo.stateCalls[id]; len(calls) != 1 || calls[0].synced {
		t.Fatalf("expected failed state record, got %+v", calls)
	}
}

func TestDelete_ResolverFailure_DoesNotSoftDelete(t *testing.T) {
	pusher := &fakePusher{deleteErr: errors.New("resolver unreachable")}
	svc, repo := newTestService(t, pusher)
	ctx := context.Background()

	tenant := &Tenant{Name: "acme", Slug: "acme", Status: "active", AccountPublicKey: "AKEY"}
	if err := repo.Create(ctx, tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	if err := svc.Delete(ctx, tenant.ID); err == nil {
		t.Fatal("expected delete to fail when the resolver refuses")
	}
	if len(repo.softDeleted) != 0 {
		t.Fatalf("tenant must stay visible while its account is still live, got %d soft-deletes", len(repo.softDeleted))
	}
}

func TestDelete_Success_SoftDeletes(t *testing.T) {
	pusher := &fakePusher{}
	svc, repo := newTestService(t, pusher)
	ctx := context.Background()

	tenant := &Tenant{Name: "acme", Slug: "acme", Status: "active", AccountPublicKey: "AKEY"}
	if err := repo.Create(ctx, tenant); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}

	if err := svc.Delete(ctx, tenant.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(repo.softDeleted) != 1 || repo.softDeleted[0] != tenant.ID {
		t.Fatalf("expected soft-delete, got %v", repo.softDeleted)
	}
	if len(pusher.deletes) != 1 || pusher.deletes[0] != "AKEY" {
		t.Fatalf("expected the account key to be removed from the resolver, got %v", pusher.deletes)
	}
}
