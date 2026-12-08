package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chenxiaoli/nats-admin/internal/tenant"
)

func TestResolverHealth_UnsyncedActiveOnly(t *testing.T) {
	svc, repo := newHandlerSvc(t, &hfPusher{})
	created, err := svc.Create(context.Background(), tenant.CreateRequest{Name: "a", Slug: "a"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// suspended 租户不计入
	b := &tenant.Tenant{Name: "b", Slug: "b", Status: "suspended"}
	if err := repo.Create(context.Background(), b); err != nil {
		t.Fatalf("seed suspended: %v", err)
	}

	// 制造漂移：active 租户未同步且带错误原文
	msg := "resolver rejected claim push: bad signature"
	repo.tenants[created.Tenant.ID].ResolverSynced = false
	repo.tenants[created.Tenant.ID].ResolverError = &msg

	h := NewMonitorHandler(nil, nil, svc, tenant.NewResolver(nil, nil)) // nil conn → sys_conn.down
	req := httptest.NewRequest(http.MethodGet, "/monitor/resolver", nil)
	rec := httptest.NewRecorder()
	h.ResolverHealth(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		SysConn struct {
			Up bool `json:"up"`
		} `json:"sys_conn"`
		UnsyncedCount int `json:"unsynced_count"`
		Unsynced      []struct {
			Name          string `json:"name"`
			ResolverError string `json:"resolver_error"`
		} `json:"unsynced"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.SysConn.Up || out.UnsyncedCount != 1 || len(out.Unsynced) != 1 {
		t.Fatalf("unexpected payload: %+v", out)
	}
	if out.Unsynced[0].Name != "a" || out.Unsynced[0].ResolverError != msg {
		t.Fatalf("expected drift detail, got %+v", out.Unsynced[0])
	}
}
