# Backend (Go)

## 文件结构

```
backend/
├── cmd/
│   ├── server/main.go         HTTP server 入口
│   ├── migrate/main.go        DB migration runner
│   └── bootstrap/main.go      一次性 Operator 初始化（见 @../docs/nats-auth.md）
├── internal/
│   ├── config/config.go       env config（viper）
│   ├── operator/
│   │   ├── operator.go        Operator NKey 加载、Account JWT 签发
│   │   └── operator_test.go
│   ├── tenant/
│   │   ├── service.go         Account 生命周期业务逻辑（pushAndRecord 统一 push + 状态落库）
│   │   ├── repository.go      sqlc 查询封装
│   │   └── resolver.go        push/delete Account JWT 到 NATS resolver
│   ├── credential/
│   │   ├── service.go         User JWT 签发、吊销、轮换
│   │   ├── crypto.go          AES-256-GCM（见 @../docs/nats-auth.md）
│   │   └── credential_test.go
│   ├── jetstream/
│   │   ├── manager.go         per-tenant NATS 连接池
│   │   └── admin.go           Stream/Consumer/KV/OBJ CRUD
│   ├── monitor/
│   │   ├── sysaccount.go      System Account 订阅，缓存统计
│   │   └── metrics.go         WebSocket 广播
│   ├── api/
│   │   ├── router.go
│   │   ├── middleware/
│   │   │   ├── auth.go        Admin JWT 校验
│   │   │   └── tenant.go      tenant_id 注入 context
│   │   └── handler/
│   │       ├── auth.go
│   │       ├── tenants.go
│   │       ├── credentials.go
│   │       ├── jetstream.go
│   │       └── monitor.go
│   └── db/
│       ├── migrations/        golang-migrate .sql 文件
│       └── sqlc/              sqlc 生成代码（不手写）
├── go.mod
└── sqlc.yaml
```

## API 路由

```
POST   /api/v1/auth/login
POST   /api/v1/auth/refresh

GET    /api/v1/tenants
POST   /api/v1/tenants                            # 生成 NKey → 签 JWT → push → 入 DB
GET    /api/v1/tenants/:id
PUT    /api/v1/tenants/:id                        # 更新 limits → 重签 → push
DELETE /api/v1/tenants/:id
POST   /api/v1/tenants/:id/suspend                # delete from resolver
POST   /api/v1/tenants/:id/activate               # re-push JWT

GET    /api/v1/tenants/:id/credentials
POST   /api/v1/tenants/:id/credentials            # 返回 .creds（仅此一次）
DELETE /api/v1/tenants/:id/credentials/:cid       # 重签 Account JWT + push
POST   /api/v1/tenants/:id/credentials/:cid/rotate

GET    /api/v1/tenants/:id/jetstream/streams
POST   /api/v1/tenants/:id/jetstream/streams
DELETE /api/v1/tenants/:id/jetstream/streams/:name
POST   /api/v1/tenants/:id/jetstream/streams/:name/purge
GET    /api/v1/tenants/:id/jetstream/kv
POST   /api/v1/tenants/:id/jetstream/kv
DELETE /api/v1/tenants/:id/jetstream/kv/:bucket

POST   /api/v1/admin/reconcile
GET    /api/v1/monitor/resolver                    # sys 连接状态 + 未同步租户明细

GET    /api/v1/monitor/server
GET    /api/v1/monitor/tenants
GET    /api/v1/monitor/tenants/:id
WS     /api/v1/ws/monitor
```

## 认证

- 浏览器：`/api/v1/auth/login` 拿到 HS256 JWT，作为 `Authorization: Bearer <jwt>`
- 单一管理员凭据由 env 配置（`ADMIN_USERNAME` / `ADMIN_PASSWORD`），启动时 bcrypt cost=12 预哈希后比对
- 机器调用方（服务/agent）：`X-API-Key: <key>`，key 静态配置在 `API_KEYS`（`名字:key` 逗号分隔），与管理员同等权限；中间件 `RequireAdminOrAPIKey` 先查该头（sha256 + ConstantTimeCompare），无头回落 JWT；context 身份为 key 名字，可归因。空 `API_KEYS` = 关闭

## 启动迁移

- `server` 启动时默认先跑迁移（`AUTO_MIGRATE=true`），再开连接池、再监听端口；迁移失败直接退出，不带病服务
- 用 golang-migrate 的 postgres advisory lock，多副本同时启动会串行化
- `AUTO_MIGRATE=false` 可关闭（此时必须由部署流程自己跑 `nats-admin migrate up "$DATABASE_URL"`）
- 迁移是二进制内嵌的（`cmd/nats-admin/migrations`），新增迁移文件要一并提交

## Resolver 同步与自愈

- 所有 push 走 `tenant.Service.pushAndRecord`：成功置 `resolver_synced=true`，失败把服务端拒绝原文写入 `resolver_error`
- 创建租户在 resolver 不可达/push 被拒时硬失败（HTTP 503）并回滚，杜绝「DB 有、resolver 无」的漂移
- 删除/停用租户先从 resolver 移除账号（`$SYS.REQ.CLAIMS.DELETE` 请求体必须是 operator 自签名的 JWT，携带 `accounts` 列表，直接发公钥会被判为 malformed request），失败则不标记删除并返回 503，杜绝「DB 已删、resolver 仍在」的漂移
- `superviseSysConn`：sys 连接永久断开后重拨并重挂 resolver/monitor
- `runReconcile`：启动即推 + 每 `RECONCILE_INTERVAL` 全量幂等重推 active 租户
- supervisor 只重建 system 连接，不重推 system account JWT 本身；若漂移源于 SYS JWT 缺失（如 operator 更换），需按 bootstrap 流程重新植入后再等自动恢复

## 连接池（per-tenant）

```go
// manager.go — 避免每次请求建立新连接
// 用 nats.UserJWTAndSeed() 替代落盘 .creds，防止 seed 临时文件泄露
type Manager struct {
    mu    sync.RWMutex
    conns map[uuid.UUID]*nats.Conn
}

func (m *Manager) GetJS(tenantID uuid.UUID, jwtStr, seed string) (nats.JetStreamContext, error) {
    m.mu.RLock()
    conn, ok := m.conns[tenantID]
    m.mu.RUnlock()
    if ok && conn.IsConnected() {
        return conn.JetStream()
    }
    // write-lock，double-check，建立新连接
    nc, _ := nats.Connect(url,
        nats.UserJWTAndSeed(jwtStr, seed),   // 不落盘
        nats.ClosedHandler(func(c *nats.Conn) {
            m.mu.Lock()
            delete(m.conns, tenantID)        // 必须清理，防止死循环重连
            m.mu.Unlock()
        }),
    )
    m.conns[tenantID] = nc
    return nc.JetStream()
}
```

## 环境变量

```env
PORT=8080
ENV=development
DATABASE_URL=postgres://admin:secret@localhost:5432/nats_admin?sslmode=disable
NATS_URL=nats://localhost:4222
OPERATOR_SEED=SO...                  # 绝不入 DB
SYSTEM_ACCOUNT_SEED=SA...
MASTER_KEY=<64-char hex, 32 bytes>   # AES-256 key
JWT_SECRET=<64 chars>
JWT_EXPIRY=24h
RECONCILE_INTERVAL=2m               # 周期全量重推 active 租户的间隔
AUTO_MIGRATE=true                    # 启动时自动执行迁移（默认开；关掉则须自行跑 migrate）
API_KEYS=svc:key1,agent:key2        # 机器调用方 X-API-Key（可选，空=关闭）
ADMIN_USERNAME=admin
ADMIN_PASSWORD=changeme
```

## 依赖

```
github.com/nats-io/nats.go         v1.36.0
github.com/nats-io/nkeys           v0.4.7
github.com/nats-io/jwt/v2          v2.7.0
github.com/go-chi/chi/v5           v5.1.0
github.com/go-chi/cors             v1.2.1
github.com/jackc/pgx/v5            v5.6.0
github.com/golang-jwt/jwt/v5       v5.2.1   # admin web JWT，≠ NATS JWT
github.com/google/uuid             v1.6.0
golang.org/x/crypto                v0.24.0  # bcrypt
github.com/spf13/viper             v1.19.0
# tools
github.com/sqlc-dev/sqlc           v1.27.0
github.com/golang-migrate/migrate/v4 v4.17.0
```

## 开发命令

```bash
sqlc generate                              # 修改 SQL 后执行
go run ./cmd/nats-admin migrate up "$DATABASE_URL"
go run ./cmd/nats-admin server
go test ./internal/... -race -count=1
```
