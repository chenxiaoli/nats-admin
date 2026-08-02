# Admin Login: email → username

**Date:** 2026-08-02
**Status:** Approved

## Context

The web console currently authenticates admins by `email + password`. Because there is exactly one admin per deployment (configured via env at bootstrap), the `email` field carries no useful meaning — it is not used for notifications, password resets, or anything else. The user has asked to switch to `username + password` for clarity.

Scope is intentionally narrow: rename one column, one struct field, one env var, and the corresponding UI inputs. No new features (password reset, multi-admin UI, etc.) are in scope.

## Goals

- Admin authenticates with `username + password` instead of `email + password`.
- Existing seeded admin continues to work (data preserved by a rename migration).
- No backwards-compatibility shim — old clients must use the new field name.

## Non-Goals

- Password change / reset flow.
- Admin management UI (create/delete/list admins from the web console).
- Multi-admin per deployment (still single-admin model).
- Removing or merging the duplicated migration directories
  (`backend/cmd/nats-admin/migrations/` and `backend/internal/db/migrations/`) —
  this is a pre-existing smell unrelated to this change.

## Design

### Database

New migration `000003_admin_username`:

```sql
-- up
ALTER TABLE admin_users RENAME COLUMN email TO username;

-- down
ALTER TABLE admin_users RENAME COLUMN username TO email;
```

Both migration directories (`backend/internal/db/migrations/` and
`backend/cmd/nats-admin/migrations/`) get the new file. They already hold
identical copies of the earlier migrations; we follow the same pattern.

Column type stays `VARCHAR(200) UNIQUE NOT NULL` — long enough for any
username, same uniqueness guarantee.

### Backend

**`backend/internal/config/config.go`**

- Rename field `BootstrapAdminEmail` → `BootstrapAdminUsername`.
- Rename env binding `BOOTSTRAP_ADMIN_EMAIL` → `BOOTSTRAP_ADMIN_USERNAME`.
- Rename default `"admin@example.com"` → `"admin"`.

**`backend/internal/api/handler/auth.go`**

- Rename `loginReq.Email` → `loginReq.Username` with JSON tag `"username"`.
- Change SQL `WHERE email = $1` → `WHERE username = $1`.
- Nothing else changes: bcrypt comparison, JWT signing, claim shape, and
  the `invalid credentials` error message are all preserved. Wrong
  username and wrong password both still surface as the same
  `401 invalid credentials` to avoid revealing which one is invalid.

**`backend/cmd/nats-admin/server.go`** (`seedAdmin`)

- `INSERT INTO admin_users (email, password_hash, role)` → `INSERT INTO admin_users (username, password_hash, role)`.
- `cfg.BootstrapAdminEmail` → `cfg.BootstrapAdminUsername`.
- Log message updates accordingly.

No other backend files reference `email` for admin auth (verified: only
`config.go`, `auth.go`, and `server.go` mention it; the other matches are
unrelated `email`/`Email` strings — `golang-jwt` claim `Email` field in
deps, etc.).

### Frontend

**`frontend/src/pages/login/index.tsx`**

- State `email` → `username`, default value `'admin'` (matches new env default).
- POST body `{ email, password }` → `{ username, password }`.
- Label `Email` → `用户名` (matching the Chinese-language UI elsewhere).

**`frontend/src/components/auth/reauth-modal.tsx`**

- Same three renames as the login page.

No other frontend file sends `email` to `/auth/login` (verified).

### Documentation

- `docs/db-schema.md`: update `admin_users` definition (`email` → `username`).
- `backend/CLAUDE.md`: update env table (`BOOTSTRAP_ADMIN_EMAIL` →
  `BOOTSTRAP_ADMIN_USERNAME`, default value).

## Data Flow (unchanged)

```
Login form → POST /api/v1/auth/login {username, password}
  → AuthHandler.Login
    → SELECT id, password_hash, role FROM admin_users WHERE username = $1
    → bcrypt.CompareHashAndPassword
    → sign HS256 JWT (sub = admin id, role, exp)
  → 200 {token, expires_at, admin_id, role}
```

## Error Handling (unchanged)

- Missing/invalid JSON body → `400 bad request`.
- Unknown username or wrong password → `401 invalid credentials`
  (indistinguishable on purpose).
- All other failures → `500 internal error`.
- Backend startup with empty `BOOTSTRAP_ADMIN_USERNAME` or
  `BOOTSTRAP_ADMIN_PASSWORD` → `seedAdmin` returns an error and the
  process exits via the existing bootstrap path. (Behavior preserved
  from the email version.)

## Testing / Verification

Manual, on the running dev stack:

1. `go run ./cmd/migrate/... up` — confirm migration applies cleanly.
   `psql $DATABASE_URL -c "\d admin_users"` shows `username`, not `email`.
2. Restart backend with `BOOTSTRAP_ADMIN_USERNAME=admin`,
   `BOOTSTRAP_ADMIN_PASSWORD=<existing>` (env kept from previous setup).
   Confirm the existing admin row still authenticates.
3. `curl -X POST .../auth/login -d '{"username":"admin","password":"..."}'`
   returns 200 + JWT. Wrong username → 401.
4. With a fresh DB (no admin row), restart backend → bootstrap seeds the
   admin with `username='admin'`. `psql` confirms the row.
5. Frontend: open `/login`, enter `admin` + password, redirect to
   `/tenants` succeeds.
6. Regression: trigger session-expired modal (wait for JWT_EXPIRY, or
   manually clear the token), confirm re-auth with `username` works.
7. Smoke: hit a protected endpoint (`/tenants`) with the new JWT — 200.

## Risks

- **Forgotten env var name**: an operator upgrading an existing
  deployment will see `seedAdmin` silently fall back to the default
  `admin` username if `BOOTSTRAP_ADMIN_USERNAME` is unset while
  `BOOTSTRAP_ADMIN_PASSWORD` is set. Mitigation: keep the seed path's
  "either both or neither" semantics (existing code already enforces
  this — both empty means skip, both set means upsert). Add nothing
  new; existing logs already announce which username was seeded.
- **Two migration directories**: easy to forget to add the file to
  both. Mitigation: checklist in the implementation step requires
  adding the up/down pair to both paths.

## Rollout

Single PR. No feature flag. Steps in execution order:

1. Add migration 000003 to both migration directories (up + down).
2. Edit `config.go`, `auth.go`, `server.go`.
3. Edit the two frontend files.
4. `migrate up`.
5. Restart backend + frontend dev servers.
6. Manual login + reauth smoke test.
7. Update `docs/db-schema.md` and `backend/CLAUDE.md`.
8. Commit, push.