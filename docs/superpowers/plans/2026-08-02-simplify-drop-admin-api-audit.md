# Simplify Auth Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Drop the `admin_users`, `api_keys`, and `audit_logs` tables and their associated code. Admin identity lives in env vars (`ADMIN_USERNAME`, `ADMIN_PASSWORD`); only JWT-based auth remains.

**Architecture:** Replace DB-backed admin lookup with env-configured bcrypt comparison at login. JWT `sub` becomes the constant `"admin"`. Remove all API key handling (path, repo, handler, tests). Remove audit middleware and every call site. Single PR, single linear sequence of commits.

**Tech Stack:** Go 1.22+ (chi v5, pgx/v5, golang-jwt/v5, bcrypt), React 18 + Vite + TypeScript, TanStack Query v5, golang-migrate, PostgreSQL 16.

**Spec:** `docs/superpowers/specs/2026-08-02-simplify-drop-admin-api-audit-design.md`

**Working directory:** `/workspace/nats-admin`

---

## File map

Files modified or created in this plan (each task says exactly which lines to touch):

| Layer | Path | Action |
|---|---|---|
| DB migrations | `backend/internal/db/migrations/000003_drop_unused_tables.{up,down}.sql` | create |
| DB migrations | `backend/cmd/nats-admin/migrations/000003_drop_unused_tables.{up,down}.sql` | create |
| Config | `backend/internal/config/config.go` | rewrite BootstrapAdminEmail → AdminUsername + AdminPassword |
| Handler | `backend/internal/api/handler/auth.go` | rewrite: env-based login, no pgxpool |
| Handler | `backend/internal/api/handler/auth_test.go` | create (new) |
| Middleware | `backend/internal/api/middleware/auth.go` | drop API key branch, change sub check, change AdminID return type |
| Middleware | `backend/internal/api/middleware/auth_test.go` | drop API key tests, update signature |
| Router | `backend/internal/api/router.go` | drop APIKeys, WithAudit, /settings/api-keys |
| Server | `backend/cmd/nats-admin/server.go` | drop seedAdmin + apikey setup + audit init; hash admin password; pass hash to NewAuthHandler |
| Handler | `backend/internal/api/handler/credentials.go` | strip 2 AuditSet calls |
| Handler | `backend/internal/api/handler/tenants.go` | strip 6 AuditSet calls |
| Backend delete | `backend/internal/apikey/` (whole dir) | delete |
| Backend delete | `backend/internal/api/handler/apikeys.go` | delete |
| Backend delete | `backend/internal/api/handler/apikeys_test.go` | delete |
| Backend delete | `backend/internal/api/middleware/audit.go` | delete |
| Backend delete | `backend/cmd/nats-admin/migrations/000002_api_keys.{up,down}.sql` | delete |
| Frontend delete | `frontend/src/api/apikeys.ts` | delete |
| Frontend delete | `frontend/src/pages/settings/api-keys/` (whole dir) | delete |
| Frontend delete | `frontend/src/pages/tenants/detail/audit.tsx` | delete |
| Frontend | `frontend/src/App.tsx` | drop 2 route entries + 2 imports |
| Frontend | `frontend/src/components/layout/sidebar.tsx` | drop "设置" item |
| Frontend | `frontend/src/pages/tenants/detail/index.tsx` | drop audit tab |
| Frontend | `frontend/src/pages/login/index.tsx` | email → username rename |
| Frontend | `frontend/src/components/auth/reauth-modal.tsx` | email → username rename |
| Docs | `docs/db-schema.md` | drop 3 table sections |
| Docs | `backend/CLAUDE.md` | update env table + remove api key sections |
| Docs | `frontend/CLAUDE.md` | drop /settings/api-keys route |

---

## Task 1: Add migration 000003_drop_unused_tables

**Files:**
- Create: `backend/internal/db/migrations/000003_drop_unused_tables.up.sql`
- Create: `backend/internal/db/migrations/000003_drop_unused_tables.down.sql`
- Create: `backend/cmd/nats-admin/migrations/000003_drop_unused_tables.up.sql`
- Create: `backend/cmd/nats-admin/migrations/000003_drop_unused_tables.down.sql`

- [ ] **Step 1: Create the up migration in `backend/internal/db/migrations/`**

Write to `backend/internal/db/migrations/000003_drop_unused_tables.up.sql`:

```sql
-- 003_drop_unused_tables.sql
-- Drops tables for unused subsystems after simplifying auth to env-configured single admin.
-- audit_logs CASCADE drops its trigger function too. The remaining tables
-- (tenants, tenant_keys, user_credentials) are required by credential
-- issuance/revocation and stay.

DROP TABLE IF EXISTS api_keys;
DROP TABLE IF EXISTS audit_logs CASCADE;
DROP TABLE IF EXISTS admin_users;
```

- [ ] **Step 2: Create the down migration in `backend/internal/db/migrations/`**

Write to `backend/internal/db/migrations/000003_drop_unused_tables.down.sql`:

```sql
-- Recreate the three dropped tables for rollback symmetry.

CREATE TABLE admin_users (
  id            UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
  email         VARCHAR(200) UNIQUE NOT NULL,
  password_hash VARCHAR(100) NOT NULL,
  role          VARCHAR(20)  NOT NULL DEFAULT 'admin'
                 CHECK (role IN ('super', 'admin', 'viewer')),
  created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE TABLE api_keys (
  id           UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
  admin_id     UUID         NOT NULL REFERENCES admin_users(id) ON DELETE CASCADE,
  name         VARCHAR(100) NOT NULL,
  key_prefix   VARCHAR(12)  NOT NULL,
  key_hash     VARCHAR(64)  NOT NULL,
  last_used_at TIMESTAMPTZ,
  created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  revoked_at   TIMESTAMPTZ,
  UNIQUE(admin_id, name)
);
CREATE INDEX api_keys_hash_idx ON api_keys (key_hash) WHERE revoked_at IS NULL;

CREATE TABLE audit_logs (
  id          BIGSERIAL    PRIMARY KEY,
  admin_id    UUID,
  tenant_id   UUID,
  action      VARCHAR(100) NOT NULL,
  resource    VARCHAR(100),
  resource_id TEXT,
  detail      JSONB,
  ip_addr     INET,
  created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
CREATE INDEX audit_logs_tenant_time_idx ON audit_logs (tenant_id, created_at DESC);
CREATE INDEX audit_logs_time_idx        ON audit_logs (created_at DESC);

CREATE OR REPLACE FUNCTION audit_logs_no_modify() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'audit_logs is append-only';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER audit_logs_no_update
BEFORE UPDATE OR DELETE ON audit_logs
FOR EACH ROW EXECUTE FUNCTION audit_logs_no_modify();
```

- [ ] **Step 3: Mirror the same two files into `backend/cmd/nats-admin/migrations/`**

Copy the exact contents of the two files just created into:
- `backend/cmd/nats-admin/migrations/000003_drop_unused_tables.up.sql`
- `backend/cmd/nats-admin/migrations/000003_drop_unused_tables.down.sql`

Both migration directories must be in sync — verified by the build-time comparison the existing project enforces.

- [ ] **Step 4: Apply the migration to the dev DB**

```bash
cd /workspace/nats-admin/backend && go run ./cmd/migrate/... up
```

Expected: 000003 applied; no errors. Verify with:

```bash
PGPASSWORD=nats_admin_dev123 psql -h localhost -U nats_admin_dev -d nats_admin_dev -c "\dt"
```

Expected output lists only: `tenants`, `tenant_keys`, `user_credentials`, `schema_migrations`. (`api_keys`, `admin_users`, `audit_logs` are gone.)

- [ ] **Step 5: Commit**

```bash
cd /workspace/nats-admin && git add backend/internal/db/migrations/000003_drop_unused_tables.up.sql backend/internal/db/migrations/000003_drop_unused_tables.down.sql backend/cmd/nats-admin/migrations/000003_drop_unused_tables.up.sql backend/cmd/nats-admin/migrations/000003_drop_unused_tables.down.sql && git commit -m "feat(db): drop unused tables (admin_users, api_keys, audit_logs)"
```

---

## Task 2: Update config to use env-driven admin

**Files:**
- Modify: `backend/internal/config/config.go:12-89`

- [ ] **Step 1: Replace the admin fields in `Config` struct**

In `backend/internal/config/config.go`, change the field block (currently lines 23-24):

```go
	BootstrapAdminEmail    string
	BootstrapAdminPassword string
```

to:

```go
	AdminUsername string
	AdminPassword string
```

- [ ] **Step 2: Replace the return values in `Load()`**

In the same file, in the `return &Config{...}` block (currently lines 67-80), replace:

```go
		BootstrapAdminEmail:    v.GetString("BOOTSTRAP_ADMIN_EMAIL"),
		BootstrapAdminPassword: v.GetString("BOOTSTRAP_ADMIN_PASSWORD"),
```

with:

```go
		AdminUsername: v.GetString("ADMIN_USERNAME"),
		AdminPassword: v.GetString("ADMIN_PASSWORD"),
```

- [ ] **Step 3: Update the defaults in `setDefaults()`**

In the same file, in `setDefaults` (currently lines 84-88), replace:

```go
	v.SetDefault("BOOTSTRAP_ADMIN_EMAIL", "admin@example.com")
	v.SetDefault("BOOTSTRAP_ADMIN_PASSWORD", "changeme")
```

with:

```go
	v.SetDefault("ADMIN_USERNAME", "admin")
	v.SetDefault("ADMIN_PASSWORD", "changeme")
```

- [ ] **Step 4: Build to verify**

```bash
cd /workspace/nats-admin/backend && go build ./...
```

Expected: compile errors pointing at `server.go` (uses `BootstrapAdminEmail`) and `auth.go` (queries `admin_users`). These are intentional — fixed in later tasks.

- [ ] **Step 5: Commit**

```bash
cd /workspace/nats-admin && git add backend/internal/config/config.go && git commit -m "refactor(config): admin identity from env (ADMIN_USERNAME, ADMIN_PASSWORD)"
```

---

## Task 3: Rewrite auth handler for env-based login

**Files:**
- Modify: `backend/internal/api/handler/auth.go` (full rewrite)
- Create: `backend/internal/api/handler/auth_test.go`

- [ ] **Step 1: Write the failing test for the env-based login handler**

Write to `backend/internal/api/handler/auth_test.go`:

```go
package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func newTestAuthHandler(t *testing.T) (*AuthHandler, string) {
	t.Helper()
	password := "s3cret-pass"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}
	return NewAuthHandler("admin", string(hash), []byte("test-secret-test-secret-test-secret-1234"), time.Hour), password
}

func postLogin(h *AuthHandler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.Login(rr, req)
	return rr
}

func TestLogin_Success(t *testing.T) {
	h, password := newTestAuthHandler(t)
	rr := postLogin(h, `{"username":"admin","password":"`+password+`"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
		AdminID   string    `json:"admin_id"`
		Role      string    `json:"role"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Token == "" {
		t.Fatal("token is empty")
	}
	if resp.AdminID != "admin" {
		t.Fatalf("admin_id: got %q, want admin", resp.AdminID)
	}
	if resp.Role != "super" {
		t.Fatalf("role: got %q, want super", resp.Role)
	}
}

func TestLogin_WrongPassword(t *testing.T) {
	h, _ := newTestAuthHandler(t)
	rr := postLogin(h, `{"username":"admin","password":"nope"}`)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", rr.Code)
	}
}

func TestLogin_WrongUsername(t *testing.T) {
	h, password := newTestAuthHandler(t)
	rr := postLogin(h, `{"username":"root","password":"`+password+`"}`)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", rr.Code)
	}
}

func TestLogin_BadJSON(t *testing.T) {
	h, _ := newTestAuthHandler(t)
	rr := postLogin(h, `not-json`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", rr.Code)
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

```bash
cd /workspace/nats-admin/backend && go test ./internal/api/handler/... -run TestLogin -v
```

Expected: compile error — `NewAuthHandler` signature mismatch. (The handler still expects `(pool, secret, expiry)`.)

- [ ] **Step 3: Rewrite `auth.go` to env-based login**

Replace the contents of `backend/internal/api/handler/auth.go` with:

```go
package handler

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	adminSub  = "admin"
	adminRole = "super"
)

type AuthHandler struct {
	adminUsername    string
	adminPasswordHash []byte
	jwtSecret        []byte
	expiry           time.Duration
}

// NewAuthHandler authenticates against an env-configured single admin.
// passwordHash must already be a bcrypt cost-12 hash; the server hashes
// the plaintext at startup and passes the result here.
func NewAuthHandler(username, passwordHash string, jwtSecret []byte, expiry time.Duration) *AuthHandler {
	return &AuthHandler{
		adminUsername:     username,
		adminPasswordHash: []byte(passwordHash),
		jwtSecret:         jwtSecret,
		expiry:            expiry,
	}
}

type loginReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type loginResp struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	AdminID   string    `json:"admin_id"`
	Role      string    `json:"role"`
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Username != h.adminUsername {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	if bcrypt.CompareHashAndPassword(h.adminPasswordHash, []byte(req.Password)) != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	exp := time.Now().Add(h.expiry)
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":  adminSub,
		"role": adminRole,
		"exp":  exp.Unix(),
		"iat":  time.Now().Unix(),
	})
	signed, err := tok.SignedString(h.jwtSecret)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, loginResp{Token: signed, ExpiresAt: exp, AdminID: adminSub, Role: adminRole})
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}
```

- [ ] **Step 4: Run the test to verify it passes**

```bash
cd /workspace/nats-admin/backend && go test ./internal/api/handler/... -run TestLogin -v
```

Expected: 4 tests pass.

- [ ] **Step 5: Commit**

```bash
cd /workspace/nats-admin && git add backend/internal/api/handler/auth.go backend/internal/api/handler/auth_test.go && git commit -m "feat(auth): env-based admin login, JWT sub=admin"
```

---

## Task 4: Drop API key branch and change sub check in middleware

**Files:**
- Modify: `backend/internal/api/middleware/auth.go` (full rewrite)
- Modify: `backend/internal/api/middleware/auth_test.go` (drop 3 tests, update 1 test)

- [ ] **Step 1: Update `auth_test.go` to drop API key tests and update signature**

In `backend/internal/api/middleware/auth_test.go`:

1. Delete the imports `context`, `errors` (no longer needed). Keep `time`.
2. Delete the entire `stubAuthenticator` struct and its method.
3. Delete the tests `TestRequireAdmin_APIKey_Valid`, `TestRequireAdmin_APIKey_Invalid`, `TestRequireAdmin_APIKey_NoAuthenticator`.
4. In `TestRequireAdmin_NonUUIDSub`, change the expected behavior — `"not-a-uuid"` is no longer "non-uuid", it is simply not `"admin"`. The test stays as-is: it still expects 401, which is still correct.
5. Update `runMiddleware` to call `RequireAdmin([]byte(testSecret))` (single arg).
6. Update `TestRequireAdmin_ValidToken` to mint a token with `sub: "admin"` instead of a random UUID.

The resulting file should look like:

```go
package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "test-secret-test-secret-test-secret-1234"

func mintToken(t *testing.T, exp time.Time, sub string) string {
	t.Helper()
	if sub == "" {
		sub = "admin"
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":  sub,
		"role": "admin",
		"exp":  exp.Unix(),
		"iat":  time.Now().Unix(),
	})
	signed, err := tok.SignedString([]byte(testSecret))
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func protectedHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func runMiddleware(req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	mw := RequireAdmin([]byte(testSecret))(http.HandlerFunc(protectedHandler))
	mw.ServeHTTP(rr, req)
	return rr
}

func TestRequireAdmin_MissingHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("expected no WWW-Authenticate, got %q", got)
	}
}

func TestRequireAdmin_MalformedHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("expected no WWW-Authenticate, got %q", got)
	}
}

func TestRequireAdmin_ExpiredToken(t *testing.T) {
	tok := mintToken(t, time.Now().Add(-1*time.Hour), "")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "SessionExpired" {
		t.Fatalf("WWW-Authenticate: got %q, want SessionExpired", got)
	}
}

func TestRequireAdmin_BadSignature(t *testing.T) {
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":  "admin",
		"exp":  time.Now().Add(time.Hour).Unix(),
	})
	signed, _ := tok.SignedString([]byte("wrong-secret-wrong-secret-wrong-secret-123"))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+signed)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("expected no WWW-Authenticate, got %q", got)
	}
}

func TestRequireAdmin_WrongSub(t *testing.T) {
	tok := mintToken(t, time.Now().Add(time.Hour), "not-admin")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
}

func TestRequireAdmin_ValidToken(t *testing.T) {
	tok := mintToken(t, time.Now().Add(time.Hour), "")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := runMiddleware(req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200", rr.Code)
	}
	if body := rr.Body.String(); body != "ok" {
		t.Fatalf("body: got %q", body)
	}
}
```

- [ ] **Step 2: Rewrite `middleware/auth.go`**

Replace the contents of `backend/internal/api/middleware/auth.go` with:

```go
package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

type ctxKey int

const adminIDKey ctxKey = 1

// AdminID returns the constant "admin" — there is exactly one admin
// per deployment. Returns "" if the context is not authenticated.
func AdminID(ctx context.Context) string {
	v, _ := ctx.Value(adminIDKey).(string)
	return v
}

const wwwAuthSessionExpired = "SessionExpired"

func RequireAdmin(secret []byte) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := r.Header.Get("Authorization")
			if !strings.HasPrefix(h, "Bearer ") {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			raw := strings.TrimPrefix(h, "Bearer ")

			parsed, err := jwt.Parse(raw, func(t *jwt.Token) (any, error) {
				if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
					return nil, jwt.ErrSignatureInvalid
				}
				return secret, nil
			})
			if err != nil {
				if errors.Is(err, jwt.ErrTokenExpired) {
					w.Header().Set("WWW-Authenticate", wwwAuthSessionExpired)
				}
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if !parsed.Valid {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			claims, _ := parsed.Claims.(jwt.MapClaims)
			sub, _ := claims["sub"].(string)
			if sub != "admin" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			ctx := context.WithValue(r.Context(), adminIDKey, sub)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
```

- [ ] **Step 3: Run middleware tests**

```bash
cd /workspace/nats-admin/backend && go test ./internal/api/middleware/... -v
```

Expected: all 6 tests pass. `TestRequireAdmin_NonUUIDSub` was renamed to `TestRequireAdmin_WrongSub` (same expectation: 401).

- [ ] **Step 4: Commit**

```bash
cd /workspace/nats-admin && git add backend/internal/api/middleware/auth.go backend/internal/api/middleware/auth_test.go && git commit -m "refactor(auth-mw): drop API key path, JWT sub=admin"
```

---

## Task 5: Update router (drop APIKeys, WithAudit, settings/api-keys)

**Files:**
- Modify: `backend/internal/api/router.go` (full rewrite)

- [ ] **Step 1: Rewrite `router.go`**

Replace the contents of `backend/internal/api/router.go` with:

```go
package api

import (
	"io/fs"

	"github.com/chenxiaoli/nats-admin/internal/api/handler"
	"github.com/chenxiaoli/nats-admin/internal/api/middleware"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Deps struct {
	Pool       *pgxpool.Pool
	JWTSecret  []byte
	Auth       *handler.AuthHandler
	Tenants    *handler.TenantsHandler
	Creds      *handler.CredentialsHandler
	JS         *handler.JetStreamHandler
	Mon        *handler.MonitorHandler
	FrontendFS fs.FS
}

func NewRouter(d Deps) *chi.Mux {
	r := chi.NewRouter()
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Authorization", "Content-Type"},
		AllowCredentials: false,
	}))

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/login", d.Auth.Login)

		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireAdmin(d.JWTSecret))
			r.Post("/auth/refresh", d.Auth.Login)

			r.Route("/tenants", func(r chi.Router) {
				r.Get("/", d.Tenants.List)
				r.Post("/", d.Tenants.Create)
				r.Route("/{id}", func(r chi.Router) {
					r.Use(middleware.InjectTenant())
					r.Get("/", d.Tenants.Get)
					r.Put("/", d.Tenants.Update)
					r.Delete("/", d.Tenants.Delete)
					r.Post("/suspend", d.Tenants.Suspend)
					r.Post("/activate", d.Tenants.Activate)
					r.Get("/credentials", d.Creds.List)
					r.Post("/credentials", d.Creds.Issue)
					r.Delete("/credentials/{cid}", d.Creds.Revoke)
					r.Get("/jetstream/streams", d.JS.ListStreams)
					r.Post("/jetstream/streams", d.JS.CreateStream)
					r.Delete("/jetstream/streams/{name}", d.JS.DeleteStream)
					r.Post("/jetstream/streams/{name}/purge", d.JS.PurgeStream)
					r.Get("/jetstream/streams/{name}/consumers", d.JS.ListConsumers)
					r.Post("/jetstream/streams/{name}/consumers", d.JS.CreateConsumer)
					r.Get("/jetstream/streams/{name}/consumers/{consumer}", d.JS.GetConsumer)
					r.Delete("/jetstream/streams/{name}/consumers/{consumer}", d.JS.DeleteConsumer)
					r.Get("/jetstream/kv", d.JS.ListKV)
					r.Post("/jetstream/kv", d.JS.CreateKV)
					r.Delete("/jetstream/kv/{bucket}", d.JS.DeleteKV)
				})
			})
			r.Get("/monitor/server", d.Mon.Servers)
			r.Get("/monitor/tenants", d.Mon.Tenants)
			r.Get("/monitor/tenants/{id}", d.Mon.TenantStats)
			r.Get("/ws/monitor", d.Mon.WebSocket)
			r.Post("/admin/reconcile", d.Tenants.Reconcile)
		})
	})

	if d.FrontendFS != nil {
		r.Handle("/*", staticHandler(d.FrontendFS))
	}
	return r
}
```

Note: the rewritten `Deps` no longer has `APIKeys` or `Authenticator` fields. The `/settings/api-keys` route block is gone. `WithAudit(d.Pool)` is removed.

- [ ] **Step 2: Verify the package compiles**

```bash
cd /workspace/nats-admin/backend && go build ./...
```

Expected: compile errors point at `server.go` (still passes the old `Deps` fields and calls `NewAuthHandler(pool, ...)`).

- [ ] **Step 3: Commit**

```bash
cd /workspace/nats-admin && git add backend/internal/api/router.go && git commit -m "refactor(router): drop api-keys routes and audit middleware"
```

---

## Task 6: Update server.go (drop seedAdmin + apikey setup; pre-hash admin password)

**Files:**
- Modify: `backend/cmd/nats-admin/server.go` (drop seedAdmin, apikey setup, audit setup; add bcrypt)

- [ ] **Step 1: Update imports**

In `backend/cmd/nats-admin/server.go`, change the import block:

Remove these two imports:
- `"github.com/chenxiaoli/nats-admin/internal/apikey"`
- `"github.com/jackc/pgx/v5/pgxpool"`

Keep all others.

- [ ] **Step 2: Drop the `seedAdmin` call from `runServer`**

Delete this block (currently lines 49-51):

```go
	if err := seedAdmin(ctx, pool, cfg); err != nil {
		log.Printf("warn: seed admin: %v", err)
	}
```

- [ ] **Step 3: Drop the `apikey` service construction**

Delete these two lines (currently lines 78-79):

```go
	apikeyRepo := apikey.NewPgRepository(pool)
	apikeySvc := apikey.NewService(apikeyRepo)
```

- [ ] **Step 4: Compute the admin password hash and update the router construction**

Replace the router construction block (currently lines 118-129) with:

```go
	if cfg.AdminUsername == "" || cfg.AdminPassword == "" {
		log.Fatalf("ADMIN_USERNAME and ADMIN_PASSWORD must be set")
	}
	adminHash, err := bcrypt.GenerateFromPassword([]byte(cfg.AdminPassword), 12)
	if err != nil {
		return fmt.Errorf("bcrypt admin password: %w", err)
	}

	router := api.NewRouter(api.Deps{
		Pool:       pool,
		JWTSecret:  cfg.JWTSecret,
		Auth:       handler.NewAuthHandler(cfg.AdminUsername, string(adminHash), cfg.JWTSecret, cfg.JWTExpiry),
		Tenants:    handler.NewTenantsHandler(tenantSvc),
		Creds:      handler.NewCredentialsHandler(credSvc),
		JS:         handler.NewJetStreamHandler(jsAdmin),
		Mon:        handler.NewMonitorHandler(mon, monHub),
		FrontendFS: mustSub(frontendFS, "frontend_dist"),
	})
```

- [ ] **Step 5: Delete the `seedAdmin` function**

Delete the entire `seedAdmin` function (currently lines 270-293).

- [ ] **Step 6: Build to verify**

```bash
cd /workspace/nats-admin/backend && go build ./...
```

Expected: clean build. If `handler.NewAPIKeysHandler` is reported as unused elsewhere, search for and delete the import in `server.go`. If `pgxpool` is now unused in this file, remove it from imports (already done in Step 1).

- [ ] **Step 7: Commit**

```bash
cd /workspace/nats-admin && git add backend/cmd/nats-admin/server.go && git commit -m "refactor(server): drop seedAdmin + apikey setup; pre-hash admin password"
```

---

## Task 7: Delete backend files (apikey/, apikeys.go, audit.go, api_keys migrations)

**Files:**
- Delete: `backend/internal/apikey/service.go`
- Delete: `backend/internal/apikey/service_test.go`
- Delete: `backend/internal/apikey/repository.go`
- Delete: `backend/internal/api/handler/apikeys.go`
- Delete: `backend/internal/api/handler/apikeys_test.go`
- Delete: `backend/internal/api/middleware/audit.go`
- Delete: `backend/cmd/nats-admin/migrations/000002_api_keys.up.sql`
- Delete: `backend/cmd/nats-admin/migrations/000002_api_keys.down.sql`

- [ ] **Step 1: Remove the files**

```bash
cd /workspace/nats-admin/backend && \
  rm -rf internal/apikey && \
  rm internal/api/handler/apikeys.go internal/api/handler/apikeys_test.go && \
  rm internal/api/middleware/audit.go && \
  rm cmd/nats-admin/migrations/000002_api_keys.up.sql cmd/nats-admin/migrations/000002_api_keys.down.sql
```

- [ ] **Step 2: Build to verify nothing references them**

```bash
cd /workspace/nats-admin/backend && go build ./... && go test ./... -count=1
```

Expected: clean build, all surviving tests pass. If any test fails because it still references `apikey` or `audit`, fix it (likely a stale test file under another package — see Task 8).

- [ ] **Step 3: Commit**

```bash
cd /workspace/nats-admin && git add -A backend && git status --short && git commit -m "chore: remove apikey package, audit middleware, and api_keys migration"
```

Inspect the staged diff before committing — it should show only file deletions under the paths listed above. If anything else is staged (e.g., a stray `.gitignore` or build artifact), unstage it before committing.

---

## Task 8: Strip AuditSet call sites from credentials.go and tenants.go

**Files:**
- Modify: `backend/internal/api/handler/credentials.go` (remove 2 calls + import)
- Modify: `backend/internal/api/handler/tenants.go` (remove 6 calls + import)

- [ ] **Step 1: Strip AuditSet calls from `credentials.go`**

Open `backend/internal/api/handler/credentials.go` and:

1. Delete the `middleware` import (no longer needed if this is the only `middleware.*` call in the file).
2. Delete the call at line 72 (after the Issue function):
   ```go
   middleware.AuditSet(r, "credential", map[string]any{
   ```
   along with the corresponding closing `})` 2 lines below — i.e., the entire `middleware.AuditSet(...)` block at line 72.
3. Delete the call at line 91:
   ```go
   middleware.AuditSet(r, "credential", map[string]any{"tenant_id": tid, "credential_id": cid, "action": "revoke"})
   ```

- [ ] **Step 2: Strip AuditSet calls from `tenants.go`**

Open `backend/internal/api/handler/tenants.go` and:

1. Delete the `middleware` import (no longer needed if this is the only `middleware.*` call in the file).
2. Delete all six `middleware.AuditSet(...)` call sites (lines 56, 112, 122, 132, 142, 152). Each is a single line of the form `middleware.AuditSet(r, "...", map[string]any{...})`.

- [ ] **Step 3: Build to verify**

```bash
cd /workspace/nats-admin/backend && go build ./...
```

Expected: clean build. If `middleware` import remains in either file but unused, the build will fail with an unused-import error — delete it.

- [ ] **Step 4: Commit**

```bash
cd /workspace/nats-admin && git add backend/internal/api/handler/credentials.go backend/internal/api/handler/tenants.go && git commit -m "refactor(handlers): strip AuditSet call sites"
```

---

## Task 9: Delete frontend files (apikeys.ts, settings/api-keys/, audit.tsx)

**Files:**
- Delete: `frontend/src/api/apikeys.ts`
- Delete: `frontend/src/pages/settings/api-keys/` (whole directory)
- Delete: `frontend/src/pages/tenants/detail/audit.tsx`

- [ ] **Step 1: Remove the files**

```bash
cd /workspace/nats-admin/frontend && \
  rm src/api/apikeys.ts && \
  rm -rf src/pages/settings/api-keys && \
  rm src/pages/tenants/detail/audit.tsx
```

- [ ] **Step 2: Commit**

```bash
cd /workspace/nats-admin && git add -A frontend && git status --short && git commit -m "chore(frontend): remove api-keys and audit pages"
```

Inspect staged diff — only deletions under `frontend/src/api/apikeys.ts`, `frontend/src/pages/settings/api-keys/`, `frontend/src/pages/tenants/detail/audit.tsx`. Unstage anything else before committing.

---

## Task 10: Update frontend routing (App.tsx, sidebar, tenant detail index)

**Files:**
- Modify: `frontend/src/App.tsx`
- Modify: `frontend/src/components/layout/sidebar.tsx`
- Modify: `frontend/src/pages/tenants/detail/index.tsx`

- [ ] **Step 1: Update `App.tsx`**

Remove the two imports and two route entries:

- Delete line 15: `import TenantAudit from './pages/tenants/detail/audit';`
- Delete line 17: `import APIKeysPage from './pages/settings/api-keys';`
- Delete the route entry at line 43: `{ path: 'audit', element: <TenantAudit /> },`
- Delete the route entry at line 49: `{ path: 'settings/api-keys', element: <APIKeysPage /> },`

- [ ] **Step 2: Update `sidebar.tsx`**

Delete the `设置` item:

```tsx
  { label: '设置', path: '/settings/api-keys' },
```

The remaining items: `概览`, `租户`, `监控`.

- [ ] **Step 3: Update `tenants/detail/index.tsx`**

Remove the `audit` entry from the `tabs` array and the `'audit'` branch from the `currentTab` ternary:

- In the `tabs` array (line 9), delete `{ key: 'audit', label: '审计日志' },`.
- In the `currentTab` ternary (lines 18-24), delete the `: location.pathname.split('/').pop() === 'audit' ? 'audit' : ''` part, leaving the outer ternary as:

```tsx
  const currentTab = location.pathname.split('/').pop() === 'credentials'
    ? 'credentials'
    : location.pathname.split('/').pop() === 'jetstream'
      ? 'jetstream'
      : '';
```

- [ ] **Step 4: Type-check the frontend**

```bash
cd /workspace/nats-admin/frontend && pnpm tsc --noEmit
```

Expected: clean.

- [ ] **Step 5: Commit**

```bash
cd /workspace/nats-admin && git add frontend/src/App.tsx frontend/src/components/layout/sidebar.tsx frontend/src/pages/tenants/detail/index.tsx && git commit -m "refactor(frontend): remove audit tab, api-keys route, settings menu"
```

---

## Task 11: Rename email → username in login page

**Files:**
- Modify: `frontend/src/pages/login/index.tsx`

- [ ] **Step 1: Update state, default, body field, label**

In `frontend/src/pages/login/index.tsx`, apply these four edits:

1. Line 11: `const [email, setEmail] = useState('admin@example.com');` → `const [username, setUsername] = useState('admin');`
2. Line 21: `const r = await client.post('/auth/login', { email, password });` → `const r = await client.post('/auth/login', { username, password });`
3. Line 37: `<label className="mb-2 block text-sm">Email</label>` → `<label className="mb-2 block text-sm">用户名</label>`
4. Line 38: `value={email} onChange={(e) => setEmail(e.target.value)}` → `value={username} onChange={(e) => setUsername(e.target.value)}`

- [ ] **Step 2: Type-check**

```bash
cd /workspace/nats-admin/frontend && pnpm tsc --noEmit
```

Expected: clean.

- [ ] **Step 3: Commit**

```bash
cd /workspace/nats-admin && git add frontend/src/pages/login/index.tsx && git commit -m "refactor(login): username field instead of email"
```

---

## Task 12: Rename email → username in reauth modal

**Files:**
- Modify: `frontend/src/components/auth/reauth-modal.tsx`

- [ ] **Step 1: Update state, body field, label, validation**

In `frontend/src/components/auth/reauth-modal.tsx`, apply these edits:

1. Line 14: `const [email, setEmail] = useState('');` → `const [username, setUsername] = useState('');`
2. Line 22: `setEmail('');` → `setUsername('');`
3. Line 36: `const r = await client.post('/auth/login', { email, password });` → `const r = await client.post('/auth/login', { username, password });`
4. Line 57: `<label className="mt-4 mb-1 block text-sm">Email</label>` → `<label className="mt-4 mb-1 block text-sm">用户名</label>`
5. Line 61: `value={email}` → `value={username}`
6. Line 62: `onChange={(e) => setEmail(e.target.value)}` → `onChange={(e) => setUsername(e.target.value)}`
7. Line 85: `disabled={submitting || !email || !password}` → `disabled={submitting || !username || !password}`

- [ ] **Step 2: Type-check**

```bash
cd /workspace/nats-admin/frontend && pnpm tsc --noEmit
```

Expected: clean.

- [ ] **Step 3: Commit**

```bash
cd /workspace/nats-admin && git add frontend/src/components/auth/reauth-modal.tsx && git commit -m "refactor(reauth): username field instead of email"
```

---

## Task 13: Update documentation

**Files:**
- Modify: `docs/db-schema.md`
- Modify: `backend/CLAUDE.md`
- Modify: `frontend/CLAUDE.md`

- [ ] **Step 1: Update `docs/db-schema.md`**

Delete the sections for `admin_users` (lines 56-65 of `000001_init.up.sql` schema), `api_keys`, and `audit_logs` (the latter two are documented elsewhere in the file — grep for `## api_keys` / `## audit_logs` and delete those sections if present, or delete the schema subsections).

Verify with:

```bash
grep -n "admin_users\|api_keys\|audit_logs\|API Key" /workspace/nats-admin/docs/db-schema.md
```

Expected output: no matches.

- [ ] **Step 2: Update `backend/CLAUDE.md`**

In the env table, replace:

```
BOOTSTRAP_ADMIN_EMAIL=admin@example.com
BOOTSTRAP_ADMIN_PASSWORD=changeme
```

with:

```
ADMIN_USERNAME=admin
ADMIN_PASSWORD=changeme
```

In the file-structure tree, remove the entire `internal/apikey/` directory entry (lines 30-32 in the current file). Also remove `apikeys.go` from the `handler/` subtree.

In the Authentication section, remove the api-key paragraph (currently starts with "后端/CI：API key `nak_live_<32 base62>`..." — find and delete).

In the API Routes section, remove the three lines for `/api/v1/settings/api-keys`.

- [ ] **Step 3: Update `frontend/CLAUDE.md`**

In the 页面结构 list, remove `/settings/api-keys`. Remove `settings/api-keys/` from the file structure tree.

- [ ] **Step 4: Commit**

```bash
cd /workspace/nats-admin && git add docs/db-schema.md backend/CLAUDE.md frontend/CLAUDE.md && git commit -m "docs: remove admin_users/api_keys/audit_logs references"
```

---

## Task 14: Manual verification (full smoke test)

This task is not code — it's a checklist that the executing engineer runs against the dev stack.

- [ ] **Step 1: Apply pending migrations (already applied in Task 1, verify)**

```bash
cd /workspace/nats-admin/backend && go run ./cmd/migrate/... up
```

Expected: "no change" — 000003 already applied.

```bash
PGPASSWORD=nats_admin_dev123 psql -h localhost -U nats_admin_dev -d nats_admin_dev -c "\dt"
```

Expected: only `tenants`, `tenant_keys`, `user_credentials`, `schema_migrations`.

- [ ] **Step 2: Restart backend**

```bash
cd /workspace/nats-admin/backend && pkill -f "nats-admin" 2>/dev/null; sleep 1; nohup go run ./cmd/nats-admin/... > /tmp/nats-admin.log 2>&1 &
```

Tail the log:

```bash
tail -f /tmp/nats-admin.log
```

Expected: `listening on :8080`. No `bootstrapped admin user:` line (seedAdmin is gone).

- [ ] **Step 3: Verify login**

```bash
curl -s -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"changeme"}'
```

Expected: 200 with body containing `"token":"eyJ..."`, `"admin_id":"admin"`, `"role":"super"`.

- [ ] **Step 4: Verify wrong credentials**

```bash
curl -s -o /dev/null -w "%{http_code}\n" -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"wrong"}'
```

Expected: `401`.

```bash
curl -s -o /dev/null -w "%{http_code}\n" -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"root","password":"changeme"}'
```

Expected: `401`.

- [ ] **Step 5: Verify protected endpoints with new JWT**

```bash
TOKEN=$(curl -s -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"changeme"}' | grep -o '"token":"[^"]*"' | cut -d'"' -f4)
curl -s -o /dev/null -w "%{http_code}\n" -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/tenants
```

Expected: `200`.

- [ ] **Step 6: Verify credential issuance still works**

Pick a tenant ID from the previous response and:

```bash
curl -s -X POST "http://localhost:8080/api/v1/tenants/$TENANT_ID/credentials" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"name":"smoke-test-user"}'
```

Expected: 200 with a `.creds` body.

- [ ] **Step 7: Verify API keys route is gone**

```bash
curl -s -o /dev/null -w "%{http_code}\n" -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/settings/api-keys
```

Expected: `404`.

- [ ] **Step 8: Restart frontend, manually verify in browser**

```bash
cd /workspace/nats-admin/frontend && pkill -f "vite" 2>/dev/null; sleep 1; nohup pnpm dev > /tmp/vite.log 2>&1 &
```

Open `http://localhost:5173`. Verify:

- Login page shows "用户名" field, not "Email".
- Default value in the username field is `admin`.
- Submitting `admin` / `changeme` redirects to `/tenants`.
- Tenant list loads.
- A tenant detail page loads; no "审计日志" tab is visible in the tab bar.
- Sidebar has no "设置" item.
- Navigating to `/settings/api-keys` shows the app's not-found or redirects; does not render the old page.

- [ ] **Step 9: Verify session expiry still triggers reauth**

Manually clear the token in browser devtools, then trigger any protected request. The reauth modal appears with "用户名" + "密码" fields. Submit `admin` / `changeme` → modal closes, request resumes.

---

## Task 15: Final commit and push

- [ ] **Step 1: Confirm working tree is clean**

```bash
cd /workspace/nats-admin && git status
```

Expected: only unrelated working-tree noise from the dev environment (e.g., regenerated `frontend_dist/`, `backend/nats/operator.jwt`, `nats/server.conf`). No uncommitted code changes — every change should already be committed in its respective task.

If any uncommitted change exists, decide: stage and amend into the appropriate prior commit, or leave for a follow-up. Don't introduce an unrelated commit at the end.

- [ ] **Step 2: Push**

```bash
cd /workspace/nats-admin && git push origin master
```

Expected: push succeeds; remote reflects all 13 commits from this plan (Tasks 1-13).

- [ ] **Step 3: Report**

State in the user-facing message: number of commits pushed, branch, and a one-line summary. No summary of the spec or recap of the plan.

---

## Self-review

**Spec coverage check:** Each spec requirement maps to a task:

| Spec section | Task |
|---|---|
| Migration 000003 (both dirs) | Task 1 |
| `config.go`: AdminUsername + AdminPassword | Task 2 |
| `auth.go` rewrite (no DB, env-based) | Task 3 |
| `middleware/auth.go` drop API key branch, change sub check | Task 4 |
| `middleware/auth_test.go` drop API key tests, update signature | Task 4 |
| `router.go` drop APIKeys, WithAudit, /settings/api-keys | Task 5 |
| `server.go` drop seedAdmin + apikey + compute admin hash | Task 6 |
| Delete backend files | Task 7 |
| Strip AuditSet calls from credentials.go + tenants.go | Task 8 |
| Delete frontend files | Task 9 |
| Frontend routing cleanup | Task 10 |
| Frontend login page rename | Task 11 |
| Frontend reauth modal rename | Task 12 |
| Docs update | Task 13 |
| Manual verification | Task 14 |
| Push | Task 15 |

No gaps.

**Placeholder scan:** No "TBD"/"TODO"/"similar to" in the plan. Every code block shows the actual content.

**Type consistency:** `NewAuthHandler(username, passwordHash string, jwtSecret []byte, expiry time.Duration)` is used uniformly in Tasks 3 and 6. `AdminID(ctx) string` is used uniformly in Task 4's middleware and is consistent with the value type set by the middleware (`sub` is `string`). The constant `adminSub = "admin"` is referenced consistently between the auth handler (Task 3) and the auth middleware (Task 4).