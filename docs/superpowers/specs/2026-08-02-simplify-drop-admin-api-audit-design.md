# Simplify: drop admin_users, api_keys, audit_logs; env-configured single admin

**Date:** 2026-08-02
**Status:** Approved (brainstorming iteration 2 — supersedes the email→username-only spec)

## Context

Earlier discussion proposed renaming `admin_users.email` → `admin_users.username`. That question dissolves once we accept the bigger simplification this spec describes:

1. There is exactly one admin per deployment.
2. Admin identity belongs in env config, not a DB table.
3. `api_keys` (CI/backend auth) and `audit_logs` (operation history) are not used.

Removing all three tables removes the only places in the system that need DB-backed user / log data. The remaining DB tables (`tenants`, `tenant_keys`, `user_credentials`) are required by credential issuance/revocation and stay.

The user's stated direction: keep credential issuance/revocation intact; drop everything else admin-related.

## Goals

- No `admin_users`, `api_keys`, or `audit_logs` tables in the database.
- Single admin configured via env (`ADMIN_USERNAME`, `ADMIN_PASSWORD`).
- Credential issuance/revocation flow unchanged.
- No API key auth path — only JWT (still HS256, same `JWT_SECRET`).

## Non-Goals

- Multi-admin per deployment (still single-admin model).
- Admin password reset / change flow.
- Replacing the HS256 JWT scheme with anything else.
- Reusing any of the dropped modules as libraries elsewhere.
- Restoring the `email` column or any `admin_users` schema.

## Design

### Database

New migration `000003_drop_unused_tables`:

```sql
-- up
DROP TABLE IF EXISTS api_keys;
DROP TABLE IF EXISTS audit_logs CASCADE;   -- CASCADE drops the trigger/function too
DROP TABLE IF EXISTS admin_users;

-- down (kept for symmetry with previous migrations)
CREATE TABLE admin_users (
  id            UUID         PRIMARY KEY DEFAULT gen_random_uuid(),
  email         VARCHAR(200) UNIQUE NOT NULL,
  password_hash VARCHAR(100) NOT NULL,
  role          VARCHAR(20)  NOT NULL DEFAULT 'admin'
                 CHECK (role IN ('super', 'admin', 'viewer')),
  created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
-- (full down re-creates the three tables — kept in the .down.sql file)

-- Also: drop the existing 000002_api_keys migration's footprint on fresh deploys
-- by leaving the migration file in place. It's already applied on existing
-- DBs, so we don't need a special "merge" step. The 000003 .down.sql must
-- recreate it for rollback symmetry.
```

Note: `000002_api_keys` is already applied on existing DBs, so its files stay in place but contribute no useful state on fresh deploys (000003 drops the table). The `down.sql` of 000003 recreates the three tables for rollback symmetry.

Add to both migration directories:
- `backend/internal/db/migrations/000003_drop_unused_tables.{up,down}.sql`
- `backend/cmd/nats-admin/migrations/000003_drop_unused_tables.{up,down}.sql`

### Backend

**`backend/internal/config/config.go`**

- Remove `BootstrapAdminEmail` field.
- Add `AdminUsername string` and `AdminPassword string` fields.
- Bind to env `ADMIN_USERNAME` and `ADMIN_PASSWORD`.
- Defaults: `"admin"` and `"changeme"`.

**`backend/internal/api/handler/auth.go`**

- `loginReq.Email` → `loginReq.Username` (JSON tag `"username"`).
- Drop the `pgxpool.Pool` dependency entirely.
- Drop `pgx` import.
- Login flow:
  1. Compare `req.Username` to `h.adminUsername` (constant string from config). Mismatch → `401 invalid credentials`.
  2. `bcrypt.CompareHashAndPassword([]byte(h.adminPasswordHash), []byte(req.Password))`. Mismatch → `401 invalid credentials`. (`h.adminPasswordHash` is the bcrypt cost-12 hash computed once at construction time from `h.adminPassword` plaintext. We could accept a pre-hashed value in env later, but YAGNI for now.)
  3. Sign HS256 JWT with `sub = "admin"` (constant), `role = "super"`, `exp = now + expiry`, `iat = now`.
- The handler keeps its `Login` signature so the router doesn't change.

**`backend/internal/api/middleware/auth.go`**

- Remove `apiKeyIDKey`, `APIKeyID`, `apiKeyPrefix` constants and `Authenticator` interface.
- Remove the `nak_live_…` branch from `RequireAdmin`.
- Drop `Authenticator` parameter from `RequireAdmin(secret)`.
- Remove `APIKeyID` references in `audit.go` (but `audit.go` is also deleted — see below).
- JWT parsing path stays; `sub` is `"admin"`. Replace `uuid.Parse(sub)` with `sub == "admin"` check (constant string). On mismatch → `401 unauthorized`.

**`backend/internal/api/middleware/auth_test.go`**

- Delete tests `TestRequireAdmin_APIKey_Valid`, `TestRequireAdmin_APIKey_Invalid`, `TestRequireAdmin_APIKey_NoAuthenticator`.
- Adjust remaining tests to call `RequireAdmin(secret)` without the `Authenticator` parameter.

**`backend/internal/api/router.go`**

- Remove `APIKeys *handler.APIKeysHandler` from `Deps`.
- Remove `WithAudit(d.Pool)` from middleware chain.
- Remove `/settings/api-keys` route block.

**`backend/cmd/nats-admin/server.go`**

- Delete `seedAdmin` function and its call site.
- Delete `apikey` package import + `apikeyRepo`, `apikeySvc` construction.
- Delete `handler.NewAPIKeysHandler(...)` + `d.APIKeys` field.
- Delete `Authenticator` field in `Deps`.
- Compute `adminHash, _ := bcrypt.GenerateFromPassword([]byte(cfg.AdminPassword), 12)` at startup; pass `NewAuthHandler(pool, jwtSecret, expiry)` — wait, the auth handler no longer needs `pool`. New signature: `NewAuthHandler(username, passwordHash string, jwtSecret []byte, expiry time.Duration)`. Pre-hash at server startup, pass the hash.

**Files to delete (backend)**

- `backend/internal/apikey/` (entire directory: `service.go`, `service_test.go`, `repository.go`)
- `backend/internal/api/handler/apikeys.go`
- `backend/internal/api/handler/apikeys_test.go`
- `backend/internal/api/middleware/audit.go`
- `backend/cmd/nats-admin/migrations/000002_api_keys.up.sql`
- `backend/cmd/nats-admin/migrations/000002_api_keys.down.sql`

**Audit call-site cleanup** (these `middleware.AuditSet` lines must be removed):

- `backend/internal/api/handler/credentials.go:72, :91`
- `backend/internal/api/handler/tenants.go:56, :112, :122, :132, :142, :152`

After these are removed, `middleware.AuditSet` itself can be deleted (it's only defined in `audit.go`, which is being deleted). The `middleware` package keeps `auth.go` and `tenant.go`.

### Frontend

**Files to delete (frontend)**

- `frontend/src/api/apikeys.ts`
- `frontend/src/pages/settings/api-keys/` (entire directory)
- `frontend/src/pages/tenants/detail/audit.tsx`

**Files to modify (frontend)**

- `frontend/src/App.tsx`: drop imports of `TenantAudit` and `APIKeysPage`; drop their route entries.
- `frontend/src/components/layout/sidebar.tsx`: drop the "设置" / `/settings/api-keys` menu item.
- `frontend/src/pages/tenants/detail/index.tsx`: drop the `audit` tab entry from the tabs array and from the URL matching branch.
- `frontend/src/pages/login/index.tsx`: rename `email` state → `username`; POST body uses `username`; default value `'admin'`; label "Email" → "用户名".
- `frontend/src/components/auth/reauth-modal.tsx`: same three renames.

### Documentation

- `docs/db-schema.md`: drop `admin_users`, `api_keys`, `audit_logs` sections.
- `backend/CLAUDE.md`: drop `BOOTSTRAP_ADMIN_EMAIL` from env table; add `ADMIN_USERNAME`, `ADMIN_PASSWORD`; drop api-key-related sections in auth/files structure.
- `frontend/CLAUDE.md`: drop `/settings/api-keys` route mention.

## Data Flow

Login:

```
Login form → POST /api/v1/auth/login {username, password}
  → AuthHandler.Login
    → if username != h.adminUsername → 401
    → bcrypt.CompareHashAndPassword(adminHash, password) → 401 if mismatch
    → sign HS256 JWT { sub: "admin", role: "super", exp, iat }
  → 200 {token, expires_at, admin_id: "admin", role: "super"}
```

Authenticated request:

```
Authorization: Bearer <jwt>
  → RequireAdmin
    → parse HS256 with secret
    → claims.sub must equal "admin"
    → put adminIDKey = "admin" in ctx (changed from uuid.UUID to string)
  → next handler
```

The `adminIDKey` context value type changes from `uuid.UUID` to `string`. Audit middleware that consumed it is deleted. No other consumer of `AdminID(ctx)` exists in the surviving code paths (verified by grep — all remaining call sites are inside files being deleted).

## Error Handling

- Wrong username or wrong password → `401 invalid credentials` (indistinguishable, as before).
- Missing admin env vars on startup → log a warning; allow startup with empty strings? **Decision**: at least one of `ADMIN_USERNAME` / `ADMIN_PASSWORD` being empty should fail the startup with a clear message. The current code's `seedAdmin` skips silently when both are empty; we replace that with an explicit `log.Fatal` if either is empty (single-admin deployment, must be configured).
- JWT `sub != "admin"` → `401 unauthorized`.
- Bcrypt compare error → `401 invalid credentials`.

## Testing / Verification

Manual, on the running dev stack:

1. `migrate up` — drops `admin_users`, `api_keys`, `audit_logs`. `\dt` shows only `tenants`, `tenant_keys`, `user_credentials`, plus `schema_migrations`.
2. Restart backend with `ADMIN_USERNAME=admin`, `ADMIN_PASSWORD=changeme` (or defaults). Startup succeeds; `seedAdmin` log line is gone.
3. Login with `admin` + `changeme` → 200 + JWT. Verify `claims.sub == "admin"` (decode JWT with `jwt.io`).
4. Login with wrong password → 401.
5. Login with wrong username → 401.
6. List existing tenants — succeeds (the regression-test critical path).
7. Issue a new credential for a tenant — succeeds; `.creds` file downloads.
8. Revoke a credential — succeeds; re-signed Account JWT pushed to resolver.
9. Try `GET /api/v1/settings/api-keys` → 404 (route removed).
10. Frontend: login page uses `用户名` field; submit with `admin` redirects to `/tenants`.
11. Frontend: trigger session expiry, reauth modal accepts `username`.
12. Frontend: tenant detail page has no audit tab. Sidebar has no "设置" item.

## Risks

- **Existing single-admin row in DB**: the dev DB has one admin seeded. Dropping `admin_users` loses it. Mitigation: the admin is now in env, so this is the intended outcome. No data needed from the dropped row.
- **Existing API keys**: if any were created in dev, they're dropped with the table. No CI integration uses them yet (verified). Acceptable.
- **Audit history loss**: any rows in `audit_logs` are dropped. No tooling reads this history. Acceptable.
- **`Authenticator` interface signature change**: `RequireAdmin`'s signature changes, breaking every call site in `router.go` and tests. Only `router.go` and `auth_test.go` are affected — both updated in this change.
- **Two migration directories**: still present, still duplicated. Adding `000003_drop_unused_tables` to both keeps parity. Out of scope to merge them.

## Rollout

Single PR. Steps in execution order:

1. Add migration `000003_drop_unused_tables.{up,down}.sql` to both migration directories.
2. Edit `config.go`: replace `BootstrapAdminEmail` with `AdminUsername` + `AdminPassword`.
3. Rewrite `auth.go` handler for env-based auth; drop `pgx` import.
4. Edit `middleware/auth.go`: drop `Authenticator`, drop `nak_live_` branch, change `sub` check from `uuid.Parse` to constant string compare. Update `adminIDKey` value type.
5. Edit `auth_test.go`: drop API key tests; update signature.
6. Edit `router.go`: drop `APIKeys`, `WithAudit`, `/settings/api-keys` route.
7. Delete `apikeys.go`, `apikeys_test.go`, `audit.go`, `internal/apikey/*`, `000002_api_keys.*.sql`.
8. Edit `server.go`: delete `seedAdmin`, delete apikey setup, compute admin hash at startup.
9. Strip `AuditSet` calls from `credentials.go`, `tenants.go`.
10. Delete `frontend/src/api/apikeys.ts`, `frontend/src/pages/settings/api-keys/`, `frontend/src/pages/tenants/detail/audit.tsx`.
11. Edit `frontend/src/App.tsx`, `sidebar.tsx`, `tenants/detail/index.tsx`: drop deleted routes/menu items.
12. Edit `frontend/src/pages/login/index.tsx`, `frontend/src/components/auth/reauth-modal.tsx`: rename `email` → `username`.
13. `migrate up`.
14. Restart backend + frontend dev servers.
15. Manual smoke test the full flow (verification checklist above).
16. Update `docs/db-schema.md`, `backend/CLAUDE.md`, `frontend/CLAUDE.md`.
17. Commit, push.