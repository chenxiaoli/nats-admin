# NATS Admin

A web-based management platform for [NATS](https://nats.io/) that handles the full lifecycle of multi-tenant deployments: account provisioning, user credential issuance/revocation, JetStream resource management, and real-time cluster monitoring.

Built on NATS decentralized JWT authentication model (Operator → Account → User trust chain) with AES-256-GCM encrypted key storage and per-tenant subject isolation.

## Features

- **Tenant Management** — Create, suspend, activate, and delete NATS accounts with configurable limits (connections, subscriptions, JetStream storage/streams/consumers).
- **Credential Issuance** — Generate scoped `.creds` files with custom pub/sub subject permissions. Revocation re-signs the Account JWT and pushes to the resolver immediately.
- **JetStream Admin** — Manage Streams and KV Buckets per tenant with create, list, purge, and delete operations through per-tenant connections.
- **Real-time Monitoring** — Server stats (connections, messages, bytes, uptime) and per-account connection counts via System Account subscriptions, with WebSocket push to the dashboard.
- **Resolver Reconciliation** — Every account-JWT push records per-tenant sync state (`resolver_synced` / `resolver_error`). Creates hard-fail when the resolver is unreachable, a supervisor re-dials the system-account connection, and all active tenants are re-pushed idempotently at startup and on a configurable interval (`RECONCILE_INTERVAL`, default 2m). The dashboard surfaces drift with per-tenant and global re-push actions.

## Architecture

```
Operator NKey (SO...)  ──signs──▶  Account JWT  (per tenant)
                                    │
Account NKey  (SA...)  ──signs──▶  User JWT     (per credential)
                                    │
User NKey     (SU...)  ─embedded─▶ .creds file  (one-time download)
```

- Each tenant gets an isolated NATS Account with its own subject namespace.
- User credentials are scoped by pub/sub permissions within the account.
- Account seeds are AES-256-GCM encrypted at rest; the master key lives in an environment variable.
- The backend connects to NATS as a System Account user for resolver management and monitoring, and as per-tenant users for JetStream operations.

## Tech Stack

| Layer | Choice | Purpose |
|-------|--------|---------|
| Backend | Go 1.22+ | NATS ecosystem has no non-Go alternatives for nkeys/jwt |
| HTTP Router | chi v5 | Lightweight middleware composition |
| Database | PostgreSQL 18 | Tenant metadata, encrypted keys |
| DB Access | pgx/v5 | Direct SQL, no ORM |
| Frontend | React 18 + Vite + TypeScript | SPA |
| UI | TailwindCSS | Utility-first styling |
| Data Fetching | TanStack Query v5 | Server state management |
| Admin Auth | JWT HS256 | Separate from NATS JWT chain |
| Seed Encryption | AES-256-GCM | Master key from env |

## Prerequisites

- Go 1.22+
- Node.js 18+ with pnpm
- Docker & Docker Compose (for PostgreSQL and NATS)
- A running NATS 2.10+ server with operator mode enabled

## Quick Start

The backend ships as a single `nats-admin` binary with three subcommands: `bootstrap`, `migrate`, `server`.

### 1. Start infrastructure

```bash
docker compose up -d
```

This starts PostgreSQL (port 5432), NATS (port 4222, monitor port 8222), and the backend (port 8080, image `ghcr.io/chenxiaoli/nats-admin:latest`). For local development, run only the dependencies and start the backend from source:

```bash
docker compose up -d nats postgres   # or: nats   if running Postgres natively
```

### 2. Bootstrap the Operator

First-time only. Generates the Operator NKey, System Account, and prints the env vars to set:

```bash
cd backend
go run ./cmd/nats-admin bootstrap
```

Copy the printed `OPERATOR_SEED`, `SYSTEM_ACCOUNT_SEED`, and Operator JWT into your `.env` and `nats/operator.jwt`.

### 3. Run database migrations

```bash
go run ./cmd/nats-admin migrate up "$DATABASE_URL"
```

### 4. Start the backend

```bash
go run ./cmd/nats-admin server
```

Server listens on `:8080` by default.

### 5. Start the frontend

```bash
cd ../frontend
pnpm install
pnpm dev
```

Frontend dev server runs on `:5173` with API proxy to `:8080`. Login with the username + password from your env (`ADMIN_USERNAME` / `ADMIN_PASSWORD`).

## Environment Variables

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `PORT` | No | `8080` | HTTP server port |
| `ENV` | No | `development` | Environment name |
| `DATABASE_URL` | **Yes** | — | PostgreSQL connection string |
| `NATS_URL` | **Yes** | — | NATS server URL (e.g. `nats://localhost:4222`) |
| `RESOLVER_DIR` | No | `/data/nats/resolver` | NATS account resolver directory |
| `OPERATOR_SEED` | **Yes** | — | Operator NKey seed (`SO...`), never stored in DB |
| `SYSTEM_ACCOUNT_SEED` | **Yes** | — | System Account NKey seed (`SA...`) |
| `MASTER_KEY` | **Yes** | — | 64-char hex string (32 bytes) for AES-256-GCM seed encryption |
| `JWT_SECRET` | **Yes** | — | 64+ char hex string for admin JWT signing |
| `JWT_EXPIRY` | No | `24h` | Admin JWT token expiry |
| `ADMIN_USERNAME` | **Yes** | — | Admin username for the web UI |
| `ADMIN_PASSWORD` | **Yes** | — | Admin password (bcrypt cost=12 at startup) |

## API Reference

### Auth

| Method | Path | Description |
|--------|------|-------------|
| POST | `/api/v1/auth/login` | Admin login `{username, password}` → JWT |
| POST | `/api/v1/auth/refresh` | Refresh JWT (re-validates credentials) |

Two authentication methods, both with full admin access:

- **Browser/admin UI**: `Authorization: Bearer <jwt>` from `/auth/login`
- **Machine callers (services/agents)**: `X-API-Key: <key>` — static keys configured
  in `API_KEYS` (`name:key` comma-separated env var, e.g.
  `API_KEYS=billing-svc:9f2c...,agent-runner:3a71...`). Generate with
  `openssl rand -hex 32`. Empty `API_KEYS` disables this path.

```bash
curl -H "X-API-Key: $KEY" http://localhost:8080/api/v1/tenants
```

### Tenants

| Method | Path | Description |
|--------|------|-------------|
| GET | `/api/v1/tenants` | List all tenants |
| POST | `/api/v1/tenants` | Create tenant (generates NKey → signs JWT → pushes to resolver → saves to DB) |
| GET | `/api/v1/tenants/:id` | Get tenant details |
| PUT | `/api/v1/tenants/:id` | Update limits (re-signs Account JWT → pushes to resolver) |
| DELETE | `/api/v1/tenants/:id` | Soft-delete tenant (removes from resolver) |
| POST | `/api/v1/tenants/:id/suspend` | Suspend tenant (removes Account JWT from resolver) |
| POST | `/api/v1/tenants/:id/activate` | Reactivate tenant (re-pushes Account JWT) |

### Credentials

| Method | Path | Description |
|--------|------|-------------|
| GET | `/api/v1/tenants/:id/credentials` | List credentials for tenant |
| POST | `/api/v1/tenants/:id/credentials` | Issue credential (returns `.creds` file, one-time) |
| DELETE | `/api/v1/tenants/:id/credentials/:cid` | Revoke credential (re-signs Account JWT with revocation) |

### JetStream

| Method | Path | Description |
|--------|------|-------------|
| GET | `/api/v1/tenants/:id/jetstream/streams` | List streams |
| POST | `/api/v1/tenants/:id/jetstream/streams` | Create stream |
| DELETE | `/api/v1/tenants/:id/jetstream/streams/:name` | Delete stream |
| POST | `/api/v1/tenants/:id/jetstream/streams/:name/purge` | Purge stream messages |
| GET | `/api/v1/tenants/:id/jetstream/streams/:name/consumers` | List consumers on a stream |
| POST | `/api/v1/tenants/:id/jetstream/streams/:name/consumers` | Create consumer |
| GET | `/api/v1/tenants/:id/jetstream/streams/:name/consumers/:consumer` | Get consumer detail |
| DELETE | `/api/v1/tenants/:id/jetstream/streams/:name/consumers/:consumer` | Delete consumer |
| GET | `/api/v1/tenants/:id/jetstream/kv` | List KV buckets |
| POST | `/api/v1/tenants/:id/jetstream/kv` | Create KV bucket |
| DELETE | `/api/v1/tenants/:id/jetstream/kv/:bucket` | Delete KV bucket |

### Admin

| Method | Path | Description |
|--------|------|-------------|
| POST | `/api/v1/admin/reconcile` | Re-push all active tenant JWTs to the resolver |

### Monitoring

| Method | Path | Description |
|--------|------|-------------|
| GET | `/api/v1/monitor/server` | Server stats snapshot |
| GET | `/api/v1/monitor/tenants` | All account stats |
| GET | `/api/v1/monitor/tenants/:id` | Single account stats |
| WS | `/api/v1/ws/monitor` | Real-time stats push (WebSocket) |

## Deployment

### Production Checklist

- **Operator Seed**: Store in a secrets manager (Vault, AWS Secrets Manager), never in container images or compose files.
- **MASTER_KEY**: Rotate by re-encrypting all tenant seeds with the new key.
- **TLS**: Terminate TLS at a reverse proxy (nginx, Caddy) in front of the backend.
- **NATS Server**: Use the provided `nats/server.conf` as a base. In production, enable TLS on client and leafnode ports, and restrict the monitoring endpoint to internal networks.
- **Database**: Use managed PostgreSQL with SSL. Run migrations as part of the deploy pipeline.
- **Resolver Directory**: Mount as a persistent volume. The backend re-seeds on startup, but a warm resolver reduces initial latency.
- **Frontend**: Embedded into the binary at build time (`pnpm build` output copied to `backend/cmd/nats-admin/frontend_dist/`); no separate static-file step at runtime.

### Docker Compose

The included `docker-compose.yml` is production-shaped: it runs NATS, the managed backend image (`ghcr.io/chenxiaoli/nats-admin:latest`), and expects an external PostgreSQL via `DATABASE_URL`. For production:

1. Provide a managed Postgres (RDS, Cloud SQL) and pass `DATABASE_URL` with SSL.
2. Mount a production `nats/server.conf` with TLS and appropriate `operator` JWT path.
3. Store `OPERATOR_SEED`, `SYSTEM_ACCOUNT_SEED`, `MASTER_KEY`, `JWT_SECRET`, `ADMIN_PASSWORD` in your secrets manager and inject via `environment` or `env_file`.

## Direct Server Deployment (Linux + systemd)

Run the `nats-admin` binary directly on a host (no Docker). PostgreSQL and NATS can live on this host, on separate VMs, or be managed services (RDS, Cloud SQL, Synadia, etc.) — point `DATABASE_URL` and `NATS_URL` at wherever they actually are.

The build produces one self-contained binary with the SPA and SQL migrations embedded via `//go:embed`, so there is exactly one artifact to ship.

### 1. Build the binary (on a build host)

```bash
scripts/build.sh                  # default: linux/amd64 → backend/nats-admin
# or: GOOS=darwin GOARCH=arm64 scripts/build.sh
```

The script runs `pnpm build`, copies the SPA into the embed path, and runs `go build` with CGO disabled. A built-in sanity check aborts the build if the embedded bundle still uses a stale `email` payload (the bug that bit us before). Output is a single static binary at `backend/nats-admin` with the SPA and SQL migrations embedded via `//go:embed`.

Copy `backend/nats-admin` to the server at `/usr/local/bin/nats-admin`.

### 2. Make sure PostgreSQL and NATS are reachable

They do **not** have to run on this host. From the server, verify you can reach them:

```bash
psql "postgres://nats_admin:<pw>@<pg-host>:5432/nats_admin?sslmode=require" -c '\conninfo'
nc -vz <nats-host> 4222
```

If you do want to run them on the same host (dev/single-VM setup):

```bash
apt install -y postgresql nats-server
sudo -u postgres createuser -P nats_admin
sudo -u postgres createdb -O nats_admin nats_admin
# place server.conf + operator.jwt at /etc/nats/, then:
systemctl enable --now postgresql nats-server
```

### 3. First-time Operator bootstrap (one-off)

```bash
sudo -u nats-admin ADMIN_PASSWORD='<your-password>' \
  /usr/local/bin/nats-admin bootstrap
```

The command prints `OPERATOR_SEED`, `SYSTEM_ACCOUNT_SEED`, and the Operator JWT — copy them into `/etc/nats-admin/env` and `/etc/nats/operator.jwt`.

### 4. Configure env

Create `/etc/nats-admin/env` (mode `0600`, owner `root:root`). Replace the host placeholders with wherever Postgres and NATS actually live:

```env
PORT=8080
ENV=production
DATABASE_URL=postgres://nats_admin:<pw>@<pg-host>:5432/nats_admin?sslmode=require
NATS_URL=nats://<nats-host>:4222
OPERATOR_SEED=SO...
SYSTEM_ACCOUNT_SEED=SA...
MASTER_KEY=<64-char hex, openssl rand -hex 32>
JWT_SECRET=<64-char hex, openssl rand -hex 32>
JWT_EXPIRY=24h
ADMIN_USERNAME=admin
ADMIN_PASSWORD=<your-password>
```

### 5. Run migrations

```bash
sudo -u nats-admin set -a && . /etc/nats-admin/env && \
  /usr/local/bin/nats-admin migrate up "$DATABASE_URL"
```

### 6. systemd unit

Create `/etc/systemd/system/nats-admin.service`:

```ini
[Unit]
Description=NATS Admin
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=nats-admin
Group=nats-admin
EnvironmentFile=/etc/nats-admin/env
ExecStart=/usr/local/bin/nats-admin server
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=/var/lib/nats-admin

[Install]
WantedBy=multi-user.target
```

```bash
useradd --system --home /var/lib/nats-admin --shell /usr/sbin/nologin nats-admin
mkdir -p /var/lib/nats-admin && chown nats-admin:nats-admin /var/lib/nats-admin
systemctl daemon-reload
systemctl enable --now nats-admin
journalctl -u nats-admin -f     # tail logs
```

### 7. TLS via reverse proxy (recommended)

The binary speaks plain HTTP on `:8080`. Terminate TLS in front:

```bash
apt install -y caddy
```

`/etc/caddy/Caddyfile`:

```caddy
admin.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

```bash
systemctl reload caddy
```

### 8. Upgrades

```bash
# After copying a new binary to /usr/local/bin/nats-admin
sudo -u postgres /usr/local/bin/nats-admin migrate up "$(grep DATABASE_URL /etc/nats-admin/env | cut -d= -f2-)" # if migrations changed
systemctl restart nats-admin
```

## Project Structure

```
.
├── backend/
│   ├── cmd/nats-admin/            # Single binary, subcommands below
│   │   ├── main.go                # server | migrate | bootstrap dispatch
│   │   ├── server.go              # HTTP server entrypoint
│   │   ├── migrate.go             # DB migration runner
│   │   ├── bootstrap.go           # One-time Operator + System Account init
│   │   ├── frontend.go            # Embedded SPA static handler
│   │   └── migrations/            # golang-migrate .sql files (alt. path)
│   ├── internal/
│   │   ├── config/                # Environment config (viper)
│   │   ├── operator/              # Operator NKey loading, Account JWT signing
│   │   ├── tenant/                # Account lifecycle, resolver push/delete
│   │   ├── credential/            # User JWT issuance, revocation
│   │   ├── jetstream/             # Per-tenant NATS connection pool, Stream/Consumer/KV CRUD
│   │   ├── monitor/               # System Account subscriptions, WebSocket hub
│   │   ├── api/                   # Router, middleware, handlers
│   │   └── db/                    # Migrations, sqlc generated code
│   ├── go.mod
│   └── .env                       # Local env (gitignored)
├── frontend/
│   ├── src/
│   │   ├── api/                    # TanStack Query hooks
│   │   ├── pages/                  # Route components
│   │   ├── components/             # Shared UI components
│   │   └── lib/                    # Utilities
│   ├── package.json
│   └── vite.config.ts
├── nats/
│   └── server.conf                 # NATS server configuration
├── docs/
│   ├── nats-auth.md                # NATS JWT auth model reference
│   └── db-schema.md                # Database schema documentation
├── docker-compose.yml
└── .gitignore
```

## License

[MIT](LICENSE)
