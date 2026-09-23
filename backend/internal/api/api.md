# NATS Admin API Reference

Complete reference for the NATS Admin HTTP API. Written for programmatic
callers — services and agents — that manage tenants, issue credentials, and
monitor the NATS cluster.

- **Browsable spec (Redoc)**: `http://<host>:8080/api/docs` — no auth needed
- **This guide, rendered**: `http://<host>:8080/api/docs/guide`
- **This guide, raw markdown**: `http://<host>:8080/api/docs/guide.md`
- **Machine-readable spec (OpenAPI 3.1)**: `http://<host>:8080/api/docs/openapi.yaml`
  (repo copy: [`backend/internal/api/openapi.yaml`](openapi.yaml), embedded
  into the binary — one source)

- **Base URL**: `http://<host>:8080/api/v1`
- **Content type**: JSON for requests and responses, except credential
  issuance (`text/plain`) and all error bodies (`text/plain`).

## Authentication

Every endpoint except `POST /auth/login` requires one of two credentials.
Both grant identical, full admin access — there are no roles or scopes.

| Caller | Credential | How |
|---|---|---|
| Service / agent | Static API key | `X-API-Key: <key>` header |
| Admin UI / human | Session JWT | `Authorization: Bearer <jwt>` from `POST /auth/login` |

- API keys are configured server-side in the `API_KEYS` env var
  (`name:key` comma-separated). Ask the operator for a key; keys are never
  listed or rotated through the API.
- If **both** headers are present, `X-API-Key` wins.
- Auth failures return `401` with body `unauthorized` (plain text). An
  **expired JWT** additionally carries `WWW-Authenticate: SessionExpired` —
  re-login rather than retrying.
- There is no rate limiting and no pagination; list endpoints return
  everything.

```bash
# Machine caller
curl -H "X-API-Key: $KEY" http://localhost:8080/api/v1/tenants
```

## Conventions and gotchas

1. **Errors are plain text, not JSON.** Only `message`-style lowercase strings
   (`unauthorized`, `bad request`, `not found`, `invalid tenant id`, free-form
   service errors). Do not JSON-parse non-2xx bodies.
2. **`null` vs `[]`**: `GET /tenants` returns `null` (not `[]`) when there
   are no tenants; `results` in reconcile and `unsynced` in resolver health
   behave the same way. JetStream list endpoints normalize to `[]`. Handle
   both.
3. **`-1` means unlimited** in every limit field (NATS JWT semantics).
4. **Timestamps** are RFC3339 UTC. **Durations** (server `uptime`) are Go
   duration strings (`16m5s`, `1h2m3s`).
5. **Two different `{id}` types**: tenant routes take the tenant **UUID**;
   `GET /monitor/tenants/{id}` takes the account **public key** (`A` prefix,
   56 chars).
6. **One-time secrets**: `account_seed` (tenant creation response) and the
   `.creds` body (credential issuance) are shown exactly once. Persist them
   before returning a response to your own caller.

## Auth endpoints

### POST /auth/login

Also bound to `POST /auth/refresh` — identical handler; refreshing requires
re-submitting credentials, not the old token.

```json
POST /auth/login
{ "username": "admin", "password": "..." }

200 →
{ "token": "eyJ...", "expires_at": "2026-09-23T20:40:00Z", "admin_id": "admin", "role": "super" }
```

Errors: `400` malformed JSON (`bad request`), `401` wrong credentials
(`invalid credentials`).

## Tenants

A tenant is a NATS Account. Its lifecycle guarantees the DB and the NATS
resolver never silently diverge (see [Resolver sync semantics](#resolver-sync-semantics)).

### Tenant object

```json
{
  "id": "9a3a060e-2691-4b17-b52f-737864551342",
  "name": "Acme Corp",
  "slug": "acme",
  "account_public_key": "ACY4KVW4KLGXKW72RLUSTVNKRTXWAONC663BNC2XTLDIHUECZK5C7PFE",
  "account_jwt": "eyJ0eXAiOiJKV1QiLCJhbGciOiJlZDI1NTE5LW5rZXkifQ...",
  "js_max_memory_storage": 1073741824,
  "js_max_disk_storage": 107374182400,
  "js_max_streams": 100,
  "js_max_consumers": 1000,
  "max_connections": 500,
  "max_subscriptions": 2000,
  "status": "active",
  "created_at": "2026-09-22T18:12:44.291023Z",
  "updated_at": "2026-09-22T18:12:44.291023Z",
  "resolver_synced": true,
  "resolver_error": null,
  "synced_at": "2026-09-22T18:12:44.910288Z"
}
```

`status`: `active` | `suspended` | `deleted`. Deleted tenants are excluded
from lists and get-by-id but retained in the DB.

### GET /tenants

All non-deleted tenants, newest first. Body is `null` when empty.

### POST /tenants

Creates the Account NKey, signs the Account JWT with the Operator key,
pushes it to the resolver, then commits — **in that order**.

- `slug` must match `^[a-z0-9]([a-z0-9-]{0,48}[a-z0-9])?$`; `name`/`slug` are
  unique.
- `200` response includes `account_seed` (**one-time**; the server keeps an
  encrypted copy for signing user JWTs).
- `503` = resolver unreachable or rejected the push. **The tenant does not
  exist** — fully rolled back. Safe to retry the exact same request.
- Not idempotent: a client-side timeout may still have created the tenant;
  check with `GET /tenants` before retrying blindly.

### GET /tenants/{id}

`400` bad UUID (`bad id`), `404` (`not found`).

### PUT /tenants/{id}

Replaces the eight limit fields (`name`/`slug` in the body are ignored).
Re-signs and re-pushes the Account JWT. **The DB write lands first**: if the
push fails you get a `500`, but the limits are applied, `resolver_synced`
goes `false`, and the background reconcile (default every 2m) re-pushes.
Treat a `500` here as "applied, propagation pending" — verify with
`GET /monitor/resolver`, don't blind-retry.

### POST /tenants/{id}/suspend

Deletes the Account JWT from the resolver. NATS drops the tenant's client
connections immediately and rejects new ones. Reversible.

### POST /tenants/{id}/activate

Re-pushes the stored Account JWT; status returns to `active`.

### DELETE /tenants/{id}

Resolver delete + soft delete (`status=deleted`). The row and encrypted
account seed are retained; the slug/name stay taken.

## Credentials

User credentials belong to a tenant; the User JWT is signed by the tenant's
Account key. This is what you hand to end users/applications to connect to
NATS.

### GET /tenants/{id}/credentials

```json
[
  {
    "id": "c2d1f0aa-1111-4b17-b52f-737864551342",
    "name": "acme-producer",
    "user_public_key": "UBGXQ3LWKTW27JQNZK3KGXJD6LYUYQALB7RNVDKTPOXTNQCXFS4KSTMH",
    "pub_allow": ["acme.orders.>"],
    "sub_allow": ["acme.events.>"],
    "revoked_at": null,
    "expires_at": "2027-01-01T00:00:00Z",
    "created_at": "2026-09-22T18:20:01.112233Z"
  }
]
```

### POST /tenants/{id}/credentials

```json
{ "name": "acme-producer", "pub_allow": ["acme.orders.>"], "sub_allow": [], "expires_at": "2027-01-01T00:00:00Z" }
```

- Only `name` is required. Omit `pub_allow`/`sub_allow` (or pass `[]`) for
  unrestricted subjects within the account; pass subjects to whitelist
  (wildcards `*` and `>` allowed).
- `200` returns the NATS `.creds` file as `text/plain` — **the seed is never
  shown again**. The credential's UUID is in the `X-Credential-Id` response
  header; store it for revocation.

```
-----BEGIN NATS USER JWT-----
eyJ0eXAiOiJKV1QiLCJhbGciOiJlZDI1NTE5LW5rZXkifQ...
------END NATS USER JWT------

-----BEGIN USER NKEY SEED-----
SUAKYRHVIOREJVOA3L3FBC57XPPXW7PWTT5AMNJ4WZNSZI2PME7TDQZYPM
------END USER NKEY SEED------
```

### DELETE /tenants/{id}/credentials/{cid}

Revokes: the user's public key is added to the Account JWT revocation list,
the Account JWT is re-signed and pushed — NATS disconnects the user
immediately. The row is kept with `revoked_at` set. `404` if the credential
doesn't exist under this tenant.

## JetStream

All scoped to a tenant, executed over a per-tenant NATS connection with the
tenant's own credentials — a tenant can never see or touch another tenant's
streams. Most failures surface as `500` with the NATS error text.

| Method | Path | Notes |
|---|---|---|
| GET | `/tenants/{id}/jetstream/streams` | `{ "streams": [StreamInfo] }` |
| POST | `/tenants/{id}/jetstream/streams` | body `{name, subjects, max_bytes, max_msgs, replicas}`; `replicas` defaults 1 |
| DELETE | `/tenants/{id}/jetstream/streams/{name}` | 204 |
| POST | `/tenants/{id}/jetstream/streams/{name}/purge` | drop messages, keep config/consumers |
| GET | `/tenants/{id}/jetstream/streams/{name}/consumers` | `{ "consumers": [ConsumerInfo] }` |
| POST | `/tenants/{id}/jetstream/streams/{name}/consumers` | body `{durable!, filter_subject, ack_policy: none\|all\|explicit, max_deliver, max_ack_pending}` |
| GET | `/tenants/{id}/jetstream/streams/{name}/consumers/{consumer}` | |
| DELETE | `/tenants/{id}/jetstream/streams/{name}/consumers/{consumer}` | 204 |
| GET | `/tenants/{id}/jetstream/kv` | `{ "buckets": [KVBucketInfo] }` |
| POST | `/tenants/{id}/jetstream/kv` | body `{bucket!, history, max_bytes}` |
| DELETE | `/tenants/{id}/jetstream/kv/{bucket}` | 204 |

`StreamInfo` = `{name, subjects, messages, bytes}`;
`ConsumerInfo` = `{name, stream, num_pending, num_ack_pending, num_redelivered, delivered_stream_seq, ack_floor_stream_seq, created}`;
`KVBucketInfo` = `{bucket, values, history}`.

## Monitor

Read-only observability, sourced from the NATS system account.

### GET /monitor/server

```json
{ "servers": [ { "name": "nats-1", "id": "NAV5BOB4UQ6AFV5G...", "connections": 3, "subscriptions": 76, "in_msgs": 11, "out_msgs": 132, "in_bytes": 5924, "out_bytes": 84665, "uptime": "15m45s" } ] }
```

`id` is the **per-boot** server ID — it changes on every server restart;
entries for old IDs are evicted within ~30s by a sweep. Key entries by `id`
only within a single boot generation.

### GET /monitor/tenants

Per-account connection counters from the event cache. Accounts with no
recent activity may be absent.

### GET /monitor/tenants/{account_public_key}

**Takes the account public key, not the tenant UUID.** On-demand stats
query. `{"stats": {...}}` or `{"stats": null}` when the account is unknown
to the server.

### GET /monitor/resolver

```json
{
  "sys_conn": { "up": true, "since": "2026-09-22T20:33:46Z" },
  "last_reconcile_at": "2026-09-22T20:44:12Z",
  "unsynced_count": 0,
  "unsynced": null
}
```

`sys_conn.up` = system-account connection to NATS. `unsynced` lists
**active** tenants whose Account JWT is not confirmed in the resolver
(with the last error). During a NATS outage all active tenants show unsynced
— conservative by design; re-check after connectivity restores rather than
mass-re-pushing.

### GET /ws/monitor (WebSocket)

Upgrade with auth headers set (`X-API-Key` or `Authorization`); on connect
and every 5s the server sends one text frame:
`{"servers": [...], "accounts": [...]}` (same shapes as above). Client frames
are ignored. Note: browser WebSocket clients cannot set headers, so this
endpoint effectively serves non-browser callers — use the HTTP monitor
endpoints where headers aren't available.

## Admin

### POST /admin/reconcile

Idempotent full re-push of every active tenant's Account JWT. Runs
automatically at startup and every `RECONCILE_INTERVAL` (default 2m) — call
it manually only to force immediate convergence.

```json
{ "pushed": 3, "failed": 0, "results": [ { "tenant_id": "...", "name": "Acme Corp", "account_public_key": "ACY4...", "ok": true } ] }
```

`results` is `null` when there are no active tenants.

## Resolver sync semantics

Invariants every caller can rely on:

1. **Create is atomic**: `POST /tenants` either fully succeeds (DB + resolver)
   or returns `503` and leaves nothing behind.
2. **Every push is recorded**: `resolver_synced` / `resolver_error` /
   `synced_at` on the tenant reflect the last push attempt. This API never
   leaves drift silently.
3. **Self-healing**: a supervisor redials the system-account connection (5s
   backoff); reconcile re-pushes active tenants at startup and every 2m. A
   wiped or restarted NATS resolver repopulates from the DB without manual
   action.
4. **Revocation propagates through the Account JWT**: revoking a credential
   re-signs and re-pushes the Account JWT; NATS enforces the revocation
   server-side (revoked users cannot reconnect even with a valid signed JWT
   they cached).

## Typical agent flow

```bash
BASE=http://localhost:8080/api/v1
AUTH="X-API-Key: $KEY"

# 1. Create a tenant (limits are bytes / counts; -1 = unlimited)
TID=$(curl -s -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"name":"Acme Corp","slug":"acme","js_max_disk_storage":107374182400,"js_max_streams":100,"js_max_consumers":1000,"max_connections":500,"max_subscriptions":2000}' \
  $BASE/tenants | grep -o '"id":"[^"]*"' | head -1 | cut -d'"' -f4)

# 2. Issue a credential; SAVE THE .creds BODY — it is shown once
curl -s -H "$AUTH" -H 'Content-Type: application/json' \
  -d '{"name":"acme-producer","pub_allow":["acme.orders.>"]}' \
  -D headers.txt $BASE/tenants/$TID/credentials > user.creds
CID=$(grep -i x-credential-id headers.txt | tr -d '\r' | awk '{print $2}')

# 3. Hand user.creds to the user/application (nats -s nats://... --creds user.creds)

# 4. Later: revoke
curl -s -X DELETE -H "$AUTH" $BASE/tenants/$TID/credentials/$CID
```
