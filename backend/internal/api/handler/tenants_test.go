package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chenxiaoli/nats-admin/internal/operator"
	"github.com/chenxiaoli/nats-admin/internal/tenant"
	"github.com/google/uuid"
	"github.com/nats-io/nkeys"
)

type hfRepo struct {
	tenants    map[uuid.UUID]*tenant.Tenant
	stateCalls int
}

func (f *hfRepo) Create(_ context.Context, t *tenant.Tenant) error {
	t.ID = uuid.New()
	f.tenants[t.ID] = t
	return nil
}
func (f *hfRepo) Get(_ context.Context, id uuid.UUID) (*tenant.Tenant, error) {
	if t, ok := f.tenants[id]; ok && t.Status != "deleted" {
		return t, nil
	}
	return nil, tenant.ErrNotFound
}
func (f *hfRepo) List(_ context.Context) ([]*tenant.Tenant, error) {
	var out []*tenant.Tenant
	for _, t := range f.tenants {
		out = append(out, t)
	}
	return out, nil
}
func (f *hfRepo) UpdateJWTAndLimits(_ context.Context, t *tenant.Tenant) error { f.tenants[t.ID] = t; return nil }
func (f *hfRepo) UpdateAccountJWT(_ context.Context, id uuid.UUID, j string) error {
	f.tenants[id].AccountJWT = j
	return nil
}
func (f *hfRepo) UpdateResolverState(_ context.Context, id uuid.UUID, synced bool, errMsg *string) error {
	f.stateCalls++
	if t, ok := f.tenants[id]; ok {
		t.ResolverSynced = synced
		t.ResolverError = errMsg
	}
	return nil
}
func (f *hfRepo) SetStatus(_ context.Context, id uuid.UUID, s string) error { f.tenants[id].Status = s; return nil }
func (f *hfRepo) SoftDelete(_ context.Context, id uuid.UUID) error {
	f.tenants[id].Status = "deleted"
	return nil
}
func (f *hfRepo) SaveEncryptedSeed(_ context.Context, _ uuid.UUID, _, _ []byte) error { return nil }
func (f *hfRepo) LoadEncryptedSeed(_ context.Context, _ uuid.UUID) ([]byte, []byte, error) {
	return nil, nil, tenant.ErrNotFound
}

type hfPusher struct{ err error }

func (f *hfPusher) Push(_ context.Context, _ string) error {
	if f.err != nil {
		return errors.Join(tenant.ErrPushRejected, f.err)
	}
	return nil
}
func (f *hfPusher) Delete(_ context.Context, _ string) error { return nil }

func newHandlerSvc(t *testing.T, pusher tenant.Pusher) (*tenant.Service, *hfRepo) {
	t.Helper()
	okp, _ := nkeys.CreateOperator()
	seed, _ := okp.Seed()
	t.Setenv("OPERATOR_SEED", string(seed))
	op, _ := operator.LoadFromEnv()
	repo := &hfRepo{tenants: map[uuid.UUID]*tenant.Tenant{}}
	return tenant.NewService(repo, pusher, op, make([]byte, 32)), repo
}

func TestCreate_Returns503WhenResolverUnreachable(t *testing.T) {
	svc, _ := newHandlerSvc(t, nil)
	h := NewTenantsHandler(svc)

	req := httptest.NewRequest(http.MethodPost, "/tenants", strings.NewReader(`{"name":"acme","slug":"acme"}`))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "resolver unavailable") {
		t.Fatalf("expected reason in body, got %s", rec.Body.String())
	}
}

func TestCreate_Returns503WhenPushRejected(t *testing.T) {
	svc, _ := newHandlerSvc(t, &hfPusher{err: errors.New("bad operator")})
	h := NewTenantsHandler(svc)

	req := httptest.NewRequest(http.MethodPost, "/tenants", strings.NewReader(`{"name":"acme","slug":"acme"}`))
	rec := httptest.NewRecorder()
	h.Create(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
}

func TestReconcile_ReturnsDetail(t *testing.T) {
	svc, _ := newHandlerSvc(t, &hfPusher{})
	if _, err := svc.Create(context.Background(), tenant.CreateRequest{Name: "a", Slug: "a"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	h := NewTenantsHandler(svc)

	req := httptest.NewRequest(http.MethodPost, "/admin/reconcile", nil)
	rec := httptest.NewRecorder()
	h.Reconcile(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Pushed  int                      `json:"pushed"`
		Failed  int                      `json:"failed"`
		Results []tenant.ReconcileResult `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Pushed != 1 || out.Failed != 0 || len(out.Results) != 1 || !out.Results[0].OK {
		t.Fatalf("unexpected payload: %+v", out)
	}
}
