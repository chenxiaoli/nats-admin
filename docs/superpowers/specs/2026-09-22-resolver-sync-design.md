# Resolver 同步防漂移设计

日期：2026-09-22
状态：待审阅

## 背景

prod 出现「签发凭证后客户端认证失败」。服务端日志证据链：

```
[WRN] Account [AA2PGJ7...] fetch took 1.9005s
[WRN] Account fetch failed: fetching jwt timed out
[ERR] 10.0.0.2:59272 - cid:88 - authentication error
```

nats-server 2.10 源码定位（`server/accounts.go:4253` `DirAccResolver.Fetch`）：resolver 目录中无该账号 `.jwt` 文件时，回退向集群广播 `$SYS.REQ.ACCOUNT.<pubkey>.CLAIMS.LOOKUP`，单机无节点应答，`DEFAULT_ACCOUNT_FETCH_TIMEOUT = 1900ms`（`const.go:236`）超时后拒绝连接。**服务端从未走到用户凭证校验，.creds 无辜；根因是账号 JWT 不在 resolver 中。**

后端代码存在三类缺陷使该状态可达且不可见：

1. **静默跳过**：启动时 system account 连接失败仅告警（`cmd/nats-admin/server.go:62`），此后 `res == nil`，创建租户时 push 整个被跳过（`internal/tenant/service.go:103` `if s.resolver != nil`）——DB 有租户、resolver 无账号，签发照常成功。违反 CLAUDE.md 约束 5（push 失败不允许状态漂移）。
2. **不自愈**：`ReconcileAll` 仅在启动时执行；NATS 侧文件丢失（重装/磁盘重置）或 push 被拒（如 operator 不匹配）后无恢复路径。
3. **不可见**：push 失败原因不持久化，管理后台无法感知同步状态。

## 目标

- 杜绝「创建即漂移」：resolver 不可达或拒绝时创建租户硬失败（用户已确认此语义）。
- 漂移自愈：周期性幂等重推所有 active 租户；system 连接断开后自动重建。
- 可见可操作：管理后台展示每个租户的 resolver 同步状态与失败原因，支持单租户重推与全量重推。

## 非目标

- pending→active 创建状态机（明确否决）。
- 多 server 集群的 resolver 复制语义、告警外发（webhook/email）、审计日志。
- 前端 .js 编译产物清理（独立问题）。

## 详细设计

### 1. 数据模型（migration 000004）

`backend/internal/db/migrations/000004_resolver_sync.up.sql`：

```sql
ALTER TABLE tenants
  ADD COLUMN resolver_synced BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN resolver_error  TEXT,
  ADD COLUMN synced_at       TIMESTAMPTZ;
```

`.down.sql` 删除三列。默认 `FALSE` 为保守回填：上线后首轮 reconcile 全量重推，顺带修复 prod 现存漂移（含 AA2PGJ7 事故租户，若其 status=active）。

`Tenant` 结构体（`internal/tenant/repository.go`）增加三个字段，JSON 标签 `resolver_synced` / `resolver_error,omitempty` / `synced_at,omitempty`，Select/Scan 同步扩展。

Repository 新增：

```sql
UPDATE tenants SET
  resolver_synced = $2,
  resolver_error  = $3,
  synced_at       = CASE WHEN $2 THEN NOW() ELSE synced_at END,
  updated_at      = NOW()
WHERE id = $1
```

### 2. 统一 push 入口（tenant 包）

依赖接口化：`Service` 的 `repo` 与 `resolver` 均改为接口（pgx 实现不变，`*Resolver` 实现之）：

```go
type Pusher interface {
    Push(ctx context.Context, accountJWT string) error
    Delete(ctx context.Context, accountPubKey string) error
}
```

新方法 `pushAndRecord(ctx, id uuid.UUID, jwtStr string) error`：

- `s.resolver == nil` → 记录 `resolver_synced=false, resolver_error="resolver unavailable: system account connection down"` → 返回 `ErrPushUnreachable`
- `Push` 失败 → 记录失败态与**错误原文** → 返回错误
- 成功 → 记录 `true`/NULL/NOW()

所有 push 点收敛到此方法：

| 调用点 | 变更 |
|---|---|
| `Create` | 删除 `if s.resolver != nil` 守卫，无条件 pushAndRecord；失败 → SoftDelete 回滚 + 返回错误（保持现有回滚模式） |
| `UpdateLimits` / `Activate` | 改走 pushAndRecord（失败仍返回错误，额外落状态） |
| `Revoke`（credential 包经 `PushAccountJWT`） | `PushAccountJWT` 内部改走 pushAndRecord |
| `ReconcileAll` | 见下 |

### 3. ReconcileAll 明细

签名改为返回结果明细：

```go
type ReconcileResult struct {
    TenantID         uuid.UUID `json:"tenant_id"`
    Name             string    `json:"name"`
    AccountPublicKey string    `json:"account_public_key"`
    OK               bool      `json:"ok"`
    Error            string    `json:"error,omitempty"`
}
func (s *Service) ReconcileAll(ctx) (results []ReconcileResult, err error)
```

仍只推 `status = active` 的租户，逐个 pushAndRecord。`POST /api/v1/admin/reconcile` 响应扩展为 `{"pushed": n, "failed": m, "results": [...]}`。

### 4. 连接自愈 supervisor

`connectSystemAccount`（server.go）增加选项：`nats.MaxReconnects(-1)`、`nats.RetryOnFailedConnect(true)`、`nats.ReconnectWait(2s)`、`nats.Timeout(5s)`。单次拨号即覆盖临时断连；conn 进入 CLOSED（典型：重连时认证被拒，如 operator 更换）才需重拨。

新增 supervisor goroutine（server.go，`runSysConnSupervisor`）：每 5s 检查 `conn.IsClosed()` → 重新铸 sys user JWT + 重拨 → `resolver.SetConn(nc)` + `monitor` 重订阅（`Monitor` 增加 `Restart(ctx)` = `Stop()+Start(ctx)`）→ 更新状态。

`Resolver` 扩展：

```go
func (r *Resolver) SetConn(nc *nats.Conn)              // RWMutex 保护
type ResolverStatus struct {
    Up             bool       `json:"up"`
    LastError      string     `json:"last_error,omitempty"`
    Since          time.Time  `json:"since"`
    LastReconcileAt time.Time `json:"last_reconcile_at,omitempty"`
}
func (r *Resolver) Status() ResolverStatus              // Push 失败/supervisor 重拨时更新
```

### 5. 周期 reconcile

`config.go` 增加 `ReconcileInterval time.Duration`（env `RECONCILE_INTERVAL`，viper GetDuration，默认 `2m`）。server.go 启动常驻 goroutine：立即执行一次（替代现有启动调用点）+ ticker 周期执行 `ReconcileAll`，完成时间写入 `Resolver.LastReconcileAt`。全量幂等重推（不做「只推未同步」，否则服务端文件丢失时 DB 标志仍为 true，无法检测）。

### 6. API 变更

- `POST /tenants`：push 类失败（`errors.Is(err, ErrPushUnreachable) || errors.Is(err, ErrPushRejected)`）返回 **503** + 错误原文；其余保持 400。
- 新增 `GET /api/v1/monitor/resolver`（router.go 挂载，`MonitorHandler` 增加方法与 `tenantSvc` 依赖）：

```json
{
  "sys_conn": {"up": true, "last_error": "", "since": "..."},
  "last_reconcile_at": "...",
  "unsynced_count": 1,
  "unsynced": [{"tenant_id": "...", "name": "...", "account_public_key": "A...",
                "resolver_error": "...", "updated_at": "..."}]
}
```

unsynced 定义：`status = 'active' AND resolver_synced = false`。
- 手动单租户重推复用现有 `POST /tenants/{id}/activate`（警告卡仅对 active 租户展示，语义不冲突）。

### 7. 前端

- `api/tenants.ts`：`Tenant` 类型加三字段；`useResolverHealth`（queryKey `['resolver-health']`，30s 轮询）；`useReconcile` mutation（`POST /admin/reconcile`）。
- `pages/tenants/list.tsx`：`status==='active' && !resolver_synced` 时行内 `Badge variant="destructive"` 显示「未同步」，title 为 `resolver_error`。
- `pages/tenants/detail/overview.tsx`：未同步时顶部 Alert 卡（错误原文）+「重新推送」按钮 → 调 activate → invalidate `['tenants']`、`['tenant', id]`、`['resolver-health']`。
- `pages/dashboard/index.tsx`：`sys_conn.up === false || unsynced_count > 0` 时顶部 banner，含「立即全量重推」按钮（调 `useReconcile`，展示 results 摘要）。

### 8. 测试

- 单测（tenant 包，接口注入 fake repo/fake pusher）：pushAndRecord 三态；Create 硬失败且发生 SoftDelete 回滚（断言调用序）；ReconcileAll 明细、非 active 跳过。
- handler 测试（沿用 router_test/httpptest 模式）：创建 503 分支；`/monitor/resolver` 响应形状；`/admin/reconcile` 明细。
- 现有测试全部保持通过；前端 `pnpm build` + `pnpm lint`，UI 手动验证（本地 compose 起 NATS + 后端 + 前端，删除 resolver 目录内文件验证 banner 与自愈）。

### 9. 文档

- `docs/db-schema.md`：tenants 新列。
- `backend/CLAUDE.md`：`RECONCILE_INTERVAL` env、新端点、supervisor、Service 接口化。
- 根 `CLAUDE.md` 约束 5 强化表述：创建租户必须 push 成功，失败即回滚。
- README：特性列表补「Resolver 同步状态与自愈」。

## 部署与回滚

- migration 随部署流程执行 `up`；上线后首轮 reconcile 即全量自检。
- 回滚：旧二进制 + migration `down`（三列可无损删除）。

## 风险与边界

- NATS 长期不可达：创建持续 503（预期行为）；reconcile 循环每轮失败并记录，日志保留现有 `reconcile: push ... failed` 行避免刷屏升级为周期性一行摘要。
- supervisor 重拨频率：5s 检查间隔 + 每次重拨新铸 user JWT，认证持续失败时每 5s 一次尝试，负载可忽略。
- `activate` 兼具「恢复 suspended 租户」与「重推」双语义：文档中明确。
