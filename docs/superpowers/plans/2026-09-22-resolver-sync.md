# Resolver 同步防漂移 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 杜绝租户账号 JWT 与 NATS resolver 的状态漂移：创建硬失败、周期幂等重推、连接自愈、管理后台可见可手动修复。

**Architecture:** 三层防御——(1) `pushAndRecord` 统一 push 入口，失败落库 `resolver_error` 原文，创建时失败即回滚；(2) sys 连接 supervisor + 周期 reconcile 循环自愈；(3) `GET /monitor/resolver` 健康端点 + 前端徽标/警告卡/banner + 重推按钮。

**Tech Stack:** Go 1.26 / chi v5 / pgx v5 / nats.go v1.36.0 / jwt v2.7.0；前端 React 18 + Vite + TanStack Query v5 + Tailwind（纯类名，无 shadcn 组件依赖）；DB migration golang-migrate 数字前缀格式。

**Spec:** `docs/superpowers/specs/2026-09-22-resolver-sync-design.md`

## Global Constraints

- Go module：`github.com/chenxiaoli/nats-admin`；命令在 `backend/` 下执行（`go test ./...`）。
- 依赖版本以 `backend/go.mod` 为准，不新增依赖。
- JSON 字段名（后端与前端必须一致）：`resolver_synced`、`resolver_error`、`synced_at`、`unsynced_count`、`unsynced`、`sys_conn`、`last_reconcile_at`。
- 错误哨兵（已存在，勿重定义）：`tenant.ErrPushUnreachable`、`tenant.ErrPushRejected`（`internal/tenant/resolver.go`）。
- Migration 文件名：`000004_resolver_sync.up.sql` / `000004_resolver_sync.down.sql`（嵌入 `backend/internal/db/migrations/`，`//go:embed all:migrations`）。
- 提交信息用仓库现有 conventional 风格（如 `feat(tenant): ...`），每 task 一个 commit。
- Operator seed 永不入测试代码硬编码；测试内用 `nkeys.CreateOperator()` 动态生成。
- 前端源码只改 `.ts`/`.tsx`；`src/` 下同名 `.js` 是编译产物，不手改。
- 不可用本地 docker/DB：凡涉及 DB 的验证以编译 + 单测（fake）为准，compose 手工验证标记为可选。

---

### Task 1: Migration 与 Repository 层

**Files:**
- Create: `backend/internal/db/migrations/000004_resolver_sync.up.sql`
- Create: `backend/internal/db/migrations/000004_resolver_sync.down.sql`
- Modify: `backend/internal/tenant/repository.go`
- Modify: `backend/internal/tenant/service.go`（仅 `UpdateAccountJWT` 委托一处）

**Interfaces:**
- Consumes: 无（首个任务）
- Produces（后续任务依赖的确切签名，均在 package `tenant`）:
  - `type Repo interface`（见 Step 3，10 个方法）
  - `func (r *Repository) UpdateResolverState(ctx context.Context, id uuid.UUID, synced bool, errMsg *string) error`
  - `func (r *Repository) UpdateAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error`
  - `Tenant` 新字段：`ResolverSynced bool` / `ResolverError *string` / `SyncedAt *time.Time`

- [ ] **Step 1: 写 migration 文件**

`000004_resolver_sync.up.sql`：

```sql
ALTER TABLE tenants
  ADD COLUMN resolver_synced BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN resolver_error  TEXT,
  ADD COLUMN synced_at       TIMESTAMPTZ;
```

`000004_resolver_sync.down.sql`：

```sql
ALTER TABLE tenants
  DROP COLUMN resolver_synced,
  DROP COLUMN resolver_error,
  DROP COLUMN synced_at;
```

- [ ] **Step 2: 扩展 Tenant 结构体与查询**

`repository.go` 的 `Tenant` 结构体在 `Status` 字段后追加：

```go
	ResolverSynced bool       `json:"resolver_synced"`
	ResolverError  *string    `json:"resolver_error,omitempty"`
	SyncedAt       *time.Time `json:"synced_at,omitempty"`
```

`selectTenantSQL` 与 `listTenantsSQL` 的列清单，把

```sql
       max_connections, max_subscriptions, status, created_at, updated_at
```

替换为

```sql
       max_connections, max_subscriptions, status, created_at, updated_at,
       resolver_synced, resolver_error, synced_at
```

`Get` 与 `List` 的两处 `Scan(...)` 尾部，把

```go
		&t.CreatedAt, &t.UpdatedAt,
```

替换为

```go
		&t.CreatedAt, &t.UpdatedAt,
		&t.ResolverSynced, &t.ResolverError, &t.SyncedAt,
```

`insertTenantSQL` 不改（新列吃默认值 FALSE/NULL/NULL，创建后由 pushAndRecord 更新）。

- [ ] **Step 3: 新增 Repo 接口与两个方法**

`repository.go` 在 `var ErrNotFound` 之后加：

```go
// Repo is the persistence interface consumed by tenant.Service. The pgx
// implementation is *Repository; tests inject fakes.
type Repo interface {
	Create(ctx context.Context, t *Tenant) error
	Get(ctx context.Context, id uuid.UUID) (*Tenant, error)
	List(ctx context.Context) ([]*Tenant, error)
	UpdateJWTAndLimits(ctx context.Context, t *Tenant) error
	UpdateAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error
	UpdateResolverState(ctx context.Context, id uuid.UUID, synced bool, errMsg *string) error
	SetStatus(ctx context.Context, id uuid.UUID, status string) error
	SoftDelete(ctx context.Context, id uuid.UUID) error
	SaveEncryptedSeed(ctx context.Context, id uuid.UUID, enc, nonce []byte) error
	LoadEncryptedSeed(ctx context.Context, id uuid.UUID) (enc, nonce []byte, err error)
}
```

`repository.go` 末尾（`Pool()` 之前）加两个方法：

```go
const updateAccountJWTSQL = `UPDATE tenants SET account_jwt = $2, updated_at = NOW() WHERE id = $1`

func (r *Repository) UpdateAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error {
	_, err := r.pool.Exec(ctx, updateAccountJWTSQL, id, jwtStr)
	return err
}

const updateResolverStateSQL = `
UPDATE tenants SET
  resolver_synced = $2,
  resolver_error  = $3,
  synced_at       = CASE WHEN $2 THEN NOW() ELSE synced_at END,
  updated_at      = NOW()
WHERE id = $1
`

func (r *Repository) UpdateResolverState(ctx context.Context, id uuid.UUID, synced bool, errMsg *string) error {
	_, err := r.pool.Exec(ctx, updateResolverStateSQL, id, synced, errMsg)
	return err
}
```

加编译期断言（`NewRepository` 之后）：

```go
var _ Repo = (*Repository)(nil)
```

- [ ] **Step 4: Service.UpdateAccountJWT 改为委托**

`service.go` 中把

```go
// UpdateAccountJWT overwrites the tenants.account_jwt column.
func (s *Service) UpdateAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error {
	_, err := s.repo.Pool().Exec(ctx, `UPDATE tenants SET account_jwt=$2, updated_at=NOW() WHERE id=$1`, id, jwtStr)
	return err
}
```

替换为

```go
// UpdateAccountJWT overwrites the tenants.account_jwt column.
func (s *Service) UpdateAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error {
	return s.repo.UpdateAccountJWT(ctx, id, jwtStr)
}
```

- [ ] **Step 5: 编译验证**

Run: `cd backend && go build ./... && go vet ./internal/tenant/`
Expected: 无输出（成功）

- [ ] **Step 6: Commit**

```bash
git add backend/internal/db/migrations/000004_resolver_sync.up.sql backend/internal/db/migrations/000004_resolver_sync.down.sql backend/internal/tenant/repository.go backend/internal/tenant/service.go
git commit -m "feat(tenant): resolver sync columns, Repo interface, state writers"
```

---

### Task 2: pushAndRecord 与创建硬失败

**Files:**
- Modify: `backend/internal/tenant/service.go`
- Create: `backend/internal/tenant/service_test.go`

**Interfaces:**
- Consumes: Task 1 的 `Repo` 接口、`UpdateResolverState`
- Produces:
  - `func (s *Service) pushAndRecord(ctx context.Context, id uuid.UUID, jwtStr string) error`（私有，Task 3 的 ReconcileAll 内部使用）
  - `type Pusher interface { Push(ctx context.Context, accountJWT string) error; Delete(ctx context.Context, accountPubKey string) error }`（导出）
  - `NewService` 签名不变（参数类型 `*Repository`→`Repo`、`*Resolver`→`Pusher`，调用方 `server.go:70` 传参不变无需改动）

- [ ] **Step 1: 写失败测试（含全部 fake）**

创建 `service_test.go`：

```go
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
```

```go
// --- fake Repo ---

type fakeRepo struct {
	tenants      map[uuid.UUID]*Tenant
	seeds        map[uuid.UUID][]byte
	stateCalls   map[uuid.UUID][]fakeState
	softDeleted  []uuid.UUID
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
	err     error
	pushes  []string
	deletes []string
}

func (f *fakePusher) Push(_ context.Context, jwt string) error {
	if f.err != nil {
		return errors.Join(ErrPushRejected, f.err)
	}
	f.pushes = append(f.pushes, jwt)
	return nil
}
func (f *fakePusher) Delete(_ context.Context, pub string) error {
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
```

追加测试用例：

```go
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
```

（import 补 `"strings"`。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./internal/tenant/ -run 'TestCreate|TestActivate' -v`
Expected: 编译失败或 FAIL——`Create` 目前在 resolver==nil 时静默跳过 push，`errors.Is(err, ErrPushUnreachable)` 不成立。

- [ ] **Step 3: 实现**

`service.go`：

3a. `Service` 结构与构造改为接口：

```go
type Service struct {
	repo     Repo
	resolver Pusher
	op       *operator.Operator
	master   []byte
}

func NewService(repo Repo, res Pusher, op *operator.Operator, master []byte) *Service {
	return &Service{repo: repo, resolver: res, op: op, master: master}
}
```

3b. 新增 pushAndRecord（放在 `Create` 之前）：

```go
// pushAndRecord pushes an account JWT through the resolver and persists the
// sync outcome. Every push site must go through it — a tenant must never be
// usable while its account JWT is absent from the resolver.
func (s *Service) pushAndRecord(ctx context.Context, id uuid.UUID, jwtStr string) error {
	if s.resolver == nil {
		msg := "resolver unavailable: system account connection down"
		s.recordState(ctx, id, false, &msg)
		return fmt.Errorf("%w: %s", ErrPushUnreachable, msg)
	}
	if err := s.resolver.Push(ctx, jwtStr); err != nil {
		msg := err.Error()
		s.recordState(ctx, id, false, &msg)
		return err
	}
	return s.recordState(ctx, id, true, nil)
}

func (s *Service) recordState(ctx context.Context, id uuid.UUID, synced bool, errMsg *string) {
	if err := s.repo.UpdateResolverState(ctx, id, synced, errMsg); err != nil {
		log.Printf("warn: persist resolver state for %s: %v", id, err)
	}
}
```

3c. `Pusher` 接口（放在 `Service` 定义前）：

```go
// Pusher is the resolver-facing dependency of Service; *Resolver implements it.
type Pusher interface {
	Push(ctx context.Context, accountJWT string) error
	Delete(ctx context.Context, accountPubKey string) error
}
```

3d. `Create` 中把

```go
	if s.resolver != nil {
		if err := s.resolver.Push(ctx, operatorJWT); err != nil {
			_ = s.repo.SoftDelete(ctx, t.ID)
			return nil, fmt.Errorf("push account jwt: %w", err)
		}
	}
```

替换为

```go
	if err := s.pushAndRecord(ctx, t.ID, operatorJWT); err != nil {
		_ = s.repo.SoftDelete(ctx, t.ID)
		return nil, fmt.Errorf("push account jwt: %w", err)
	}
```

3e. `UpdateLimits` 中把

```go
	if s.resolver != nil {
		if err := s.resolver.Push(ctx, newJWT); err != nil {
			return nil, fmt.Errorf("push updated jwt (db now stale, manual reconcile required): %w", err)
		}
	}
```

替换为

```go
	if err := s.pushAndRecord(ctx, id, newJWT); err != nil {
		return nil, fmt.Errorf("push updated jwt (db now stale, manual reconcile required): %w", err)
	}
```

3f. `Activate` 中把

```go
	if s.resolver != nil {
		if err := s.resolver.Push(ctx, t.AccountJWT); err != nil {
			return err
		}
	}
```

替换为

```go
	if err := s.pushAndRecord(ctx, id, t.AccountJWT); err != nil {
		return err
	}
```

3g. `PushAccountJWT` 整体替换为：

```go
// PushAccountJWT pushes the given JWT string to the NATS resolver and
// records the sync outcome for the tenant.
func (s *Service) PushAccountJWT(ctx context.Context, id uuid.UUID, jwtStr string) error {
	return s.pushAndRecord(ctx, id, jwtStr)
}
```

（`Suspend`/`Delete` 里的 `s.resolver.Delete` 调用改判空：`if s.resolver != nil { ... }` 保留——删除路径无状态可记，保持现状即可。）

- [ ] **Step 4: 跑测试确认通过**

Run: `cd backend && go test ./internal/tenant/ -v`
Expected: 全部 PASS

- [ ] **Step 5: 全量回归**

Run: `cd backend && go build ./... && go test ./... -count=1`
Expected: PASS（credential 包引用 `PushAccountJWT` 签名未变）

- [ ] **Step 6: Commit**

```bash
git add backend/internal/tenant/service.go backend/internal/tenant/service_test.go
git commit -m "feat(tenant): pushAndRecord — hard-fail creates, persist sync state"
```

---

### Task 3: ReconcileAll 明细与 503

**Files:**
- Modify: `backend/internal/tenant/service.go`
- Modify: `backend/internal/api/handler/tenants.go`
- Create: `backend/internal/api/handler/tenants_test.go`

**Interfaces:**
- Consumes: Task 2 的 `pushAndRecord`、`Repo`、`Pusher`
- Produces:
  - `type ReconcileResult struct { TenantID uuid.UUID; Name string; AccountPublicKey string; OK bool; Error string }`（JSON 标签：`tenant_id`/`name`/`account_public_key`/`ok`/`error,omitempty`）
  - `func (s *Service) ReconcileAll(ctx context.Context) ([]ReconcileResult, error)`（error 仅在 List 失败时非 nil）

- [ ] **Step 1: 写失败测试**

`service_test.go` 追加：

```go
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
```

（fakeRepo.Create 会分配 ID 并写入 map，测试直接使用返回后的 `a.ID`/`b.ID`——Create 签名按值收 `*Tenant` 指针，内部赋值 ID 对调用方可见。）

`tenants_test.go` 新建（handler 层，fake 需重复实现 `tenant.Repo`/`tenant.Pusher`——保持包内自洽）：

```go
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
func (f *hfRepo) UpdateResolverState(_ context.Context, _ uuid.UUID, _ bool, _ *string) error {
	f.stateCalls++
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

func newHandlerSvc(t *testing.T, pusher tenant.Pusher) *tenant.Service {
	t.Helper()
	okp, _ := nkeys.CreateOperator()
	seed, _ := okp.Seed()
	t.Setenv("OPERATOR_SEED", string(seed))
	op, _ := operator.LoadFromEnv()
	return tenant.NewService(&hfRepo{tenants: map[uuid.UUID]*tenant.Tenant{}}, pusher, op, make([]byte, 32))
}

func TestCreate_Returns503WhenResolverUnreachable(t *testing.T) {
	svc := newHandlerSvc(t, nil)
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
	svc := newHandlerSvc(t, &hfPusher{err: errors.New("bad operator")})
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
```

（`svc.Create` 走 fakeRepo/fakePusher 全链路成功，租户为 active。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./internal/tenant/ ./internal/api/handler/ -run 'Reconcile|Create_' -v`
Expected: FAIL（ReconcileAll 签名不匹配编译错；Create 503 断言失败）

- [ ] **Step 3: 实现 ReconcileAll**

`service.go` 中把现有 `ReconcileAll` 整体替换为：

```go
// ReconcileResult is the per-tenant outcome of a reconcile pass.
type ReconcileResult struct {
	TenantID         uuid.UUID `json:"tenant_id"`
	Name             string    `json:"name"`
	AccountPublicKey string    `json:"account_public_key"`
	OK               bool      `json:"ok"`
	Error            string    `json:"error,omitempty"`
}

// ReconcileAll pushes every active tenant's account JWT to the resolver,
// persisting per-tenant sync state. Idempotent: $SYS.REQ.CLAIMS.UPDATE
// overwrites the existing entry. Used at startup and periodically so a
// wiped resolver is repopulated from the DB without manual intervention.
func (s *Service) ReconcileAll(ctx context.Context) ([]ReconcileResult, error) {
	tenants, err := s.repo.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	var results []ReconcileResult
	for _, t := range tenants {
		if t.Status != "active" {
			continue
		}
		r := ReconcileResult{
			TenantID:         t.ID,
			Name:             t.Name,
			AccountPublicKey: t.AccountPublicKey,
			OK:               true,
		}
		if err := s.pushAndRecord(ctx, t.ID, t.AccountJWT); err != nil {
			r.OK = false
			r.Error = err.Error()
		}
		results = append(results, r)
	}
	return results, nil
}
```

- [ ] **Step 4: 实现 handler 503 与明细**

`tenants.go` 的 `Create` 错误分支替换为：

```go
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, tenant.ErrPushUnreachable) || errors.Is(err, tenant.ErrPushRejected) {
			status = http.StatusServiceUnavailable
		}
		http.Error(w, err.Error(), status)
		return
	}
```

`Reconcile` 替换为：

```go
func (h *TenantsHandler) Reconcile(w http.ResponseWriter, r *http.Request) {
	results, err := h.svc.ReconcileAll(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	pushed, failed := 0, 0
	for _, res := range results {
		if res.OK {
			pushed++
		} else {
			failed++
		}
	}
	writeJSON(w, map[string]any{"pushed": pushed, "failed": failed, "results": results})
}
```

- [ ] **Step 5: 修 server.go 调用点（签名变更）**

`cmd/nats-admin/server.go:74` 现有：

```go
		if pushed, failed, err := tenantSvc.ReconcileAll(ctx); err != nil {
```

替换为（临时保持启动时执行一次，Task 5 会重构为循环）：

```go
		if results, err := tenantSvc.ReconcileAll(ctx); err != nil {
			log.Printf("warn: reconcile failed: %v", err)
		} else {
			failed := 0
			for _, r := range results {
				if !r.OK {
					failed++
					log.Printf("reconcile: push %s (%s) failed: %s", r.Name, r.AccountPublicKey, r.Error)
				}
			}
			log.Printf("reconcile: pushed %d tenant jwt(s) (%d failed)", len(results)-failed, failed)
		}
```

- [ ] **Step 6: 跑测试与回归**

Run: `cd backend && go test ./... -count=1 && go build ./...`
Expected: 全部 PASS

- [ ] **Step 7: Commit**

```bash
git add backend/internal/tenant/service.go backend/internal/tenant/service_test.go backend/internal/api/handler/tenants.go backend/internal/api/handler/tenants_test.go backend/cmd/nats-admin/server.go
git commit -m "feat(api): reconcile detail results, 503 on resolver-unreachable creates"
```

---

### Task 4: Resolver 连接韧性与状态

**Files:**
- Modify: `backend/internal/tenant/resolver.go`
- Modify: `backend/internal/monitor/sysaccount.go`
- Create: `backend/internal/tenant/resolver_test.go`

**Interfaces:**
- Consumes: 无新依赖
- Produces（Task 5 依赖）:
  - `type ResolverStatus struct { Up bool; LastError string; Since time.Time; LastReconcileAt time.Time }`（JSON：`up`/`last_error,omitempty`/`since`/`last_reconcile_at,omitempty`）
  - `func (r *Resolver) SetConn(nc *nats.Conn)`
  - `func (r *Resolver) SetLastError(msg string)`
  - `func (r *Resolver) SetLastReconcileAt(ts time.Time)`
  - `func (r *Resolver) Status() ResolverStatus`
  - `func (m *Monitor) SetConn(nc *nats.Conn)` / `func (m *Monitor) Restart(ctx context.Context) error`（monitor 包）

- [ ] **Step 1: 写失败测试**

`resolver_test.go`：

```go
package tenant

import (
	"testing"
	"time"
)

func TestResolver_StatusDownWhenNoConn(t *testing.T) {
	r := NewResolver(nil)
	st := r.Status()
	if st.Up {
		t.Fatal("expected down with nil conn")
	}
}

func TestResolver_SetLastErrorSurfaced(t *testing.T) {
	r := NewResolver(nil)
	r.SetLastError("dial tcp: refused")
	st := r.Status()
	if st.Up || st.LastError != "dial tcp: refused" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.Since.IsZero() {
		t.Fatal("Since must be stamped on error")
	}
}

func TestResolver_LastReconcileAtRoundTrip(t *testing.T) {
	r := NewResolver(nil)
	ts := time.Now().UTC().Truncate(time.Second)
	r.SetLastReconcileAt(ts)
	if got := r.Status().LastReconcileAt; !got.Equal(ts) {
		t.Fatalf("expected %v, got %v", ts, got)
	}
}

func TestResolver_PushNilConnUnreachable(t *testing.T) {
	r := NewResolver(nil)
	if err := r.Push(t.Context(), "jwt"); err == nil {
		t.Fatal("expected error on nil conn")
	}
}
```

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./internal/tenant/ -run Resolver -v`
Expected: FAIL——`SetLastError`/`Status`/`SetLastReconcileAt` 未定义（编译错）

- [ ] **Step 3: 实现**

`resolver.go` 整体重写为：

```go
package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

var (
	ErrPushRejected    = errors.New("resolver rejected claim push")
	ErrPushUnreachable = errors.New("resolver unreachable")
)

type ResolverStatus struct {
	Up              bool      `json:"up"`
	LastError       string    `json:"last_error,omitempty"`
	Since           time.Time `json:"since"`
	LastReconcileAt time.Time `json:"last_reconcile_at,omitempty"`
}

type Resolver struct {
	mu             sync.RWMutex
	sysConn        *nats.Conn
	timeout        time.Duration
	lastErr        string
	since          time.Time
	lastReconcile  time.Time
}

func NewResolver(sysConn *nats.Conn) *Resolver {
	return &Resolver{sysConn: sysConn, timeout: 5 * time.Second}
}

func (r *Resolver) conn() *nats.Conn {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sysConn
}

// SetConn swaps the underlying connection (used by the supervisor after a
// redial) and clears the sticky error.
func (r *Resolver) SetConn(nc *nats.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sysConn = nc
	r.lastErr = ""
	r.since = time.Now().UTC()
}

func (r *Resolver) SetLastError(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastErr = msg
	r.since = time.Now().UTC()
}

func (r *Resolver) SetLastReconcileAt(ts time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastReconcile = ts
}

func (r *Resolver) Status() ResolverStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return ResolverStatus{
		Up:              r.sysConn != nil && r.sysConn.IsConnected(),
		LastError:       r.lastErr,
		Since:           r.since,
		LastReconcileAt: r.lastReconcile,
	}
}

func (r *Resolver) Push(ctx context.Context, accountJWT string) error {
	nc := r.conn()
	if nc == nil {
		return fmt.Errorf("%w: no system account connection", ErrPushUnreachable)
	}
	cctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	resp, err := nc.RequestWithContext(cctx, "$SYS.REQ.CLAIMS.UPDATE", []byte(accountJWT))
	if err != nil {
		r.SetLastError(err.Error())
		return fmt.Errorf("%w: %v", ErrPushUnreachable, err)
	}
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return fmt.Errorf("decode resolver reply: %w", err)
	}
	if out.Error != "" {
		r.SetLastError(out.Error)
		return fmt.Errorf("%w: %s", ErrPushRejected, out.Error)
	}
	return nil
}

func (r *Resolver) Delete(ctx context.Context, accountPubKey string) error {
	nc := r.conn()
	if nc == nil {
		return fmt.Errorf("%w: no system account connection", ErrPushUnreachable)
	}
	cctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	resp, err := nc.RequestWithContext(cctx, "$SYS.REQ.CLAIMS.DELETE", []byte(accountPubKey))
	if err != nil {
		r.SetLastError(err.Error())
		return fmt.Errorf("%w: %v", ErrPushUnreachable, err)
	}
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(resp.Data, &out); err != nil {
		return fmt.Errorf("decode resolver reply: %w", err)
	}
	if out.Error != "" {
		r.SetLastError(out.Error)
		return fmt.Errorf("%w: %s", ErrPushRejected, out.Error)
	}
	return nil
}
```

`sysaccount.go`（monitor 包）追加两个方法：

```go
func (m *Monitor) SetConn(nc *nats.Conn) {
	m.mu.Lock()
	m.conn = nc
	m.mu.Unlock()
}

// Restart resubscribes on the current conn after a supervisor redial.
func (m *Monitor) Restart(ctx context.Context) error {
	m.Stop()
	return m.Start(ctx)
}
```

同时把 `Stop()` 改为幂等：

```go
func (m *Monitor) Stop() {
	for _, s := range m.subs {
		_ = s.Unsubscribe()
	}
	m.subs = nil
}
```

- [ ] **Step 4: 跑测试确认通过**

Run: `cd backend && go test ./internal/tenant/ -run Resolver -v && go build ./...`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add backend/internal/tenant/resolver.go backend/internal/tenant/resolver_test.go backend/internal/monitor/sysaccount.go
git commit -m "feat(tenant): resolver conn swap, status tracking, monitor restart"
```

---

### Task 5: /monitor/resolver 端点

**Files:**
- Modify: `backend/internal/api/handler/jetstream.go`（MonitorHandler 所在文件）
- Modify: `backend/internal/api/router.go`
- Modify: `backend/cmd/nats-admin/server.go`（构造处）
- Create: `backend/internal/api/handler/resolver_health_test.go`

**Interfaces:**
- Consumes: Task 1 `Tenant.ResolverSynced/ResolverError`、Task 4 `Resolver.Status()`、Task 3 `ReconcileAll`（不直接用）
- Produces:
  - `NewMonitorHandler(mon *monitor.Monitor, hub *monitor.Hub, tenants *tenant.Service, res *tenant.Resolver) *MonitorHandler`
  - `GET /api/v1/monitor/resolver` 响应：

```json
{"sys_conn": {"up": false, "last_error": "...", "since": "...", "last_reconcile_at": "..."},
 "last_reconcile_at": "...", "unsynced_count": 1,
 "unsynced": [{"tenant_id": "...", "name": "...", "account_public_key": "...", "resolver_error": "...", "updated_at": "..."}]}
```

- [ ] **Step 1: 写失败测试**

先调整 Task 3 已有的测试基建（`tenants_test.go`）：

1. `newHandlerSvc` 改为返回 `(svc, repo)` 二元组：

```go
func newHandlerSvc(t *testing.T, pusher tenant.Pusher) (*tenant.Service, *hfRepo) {
	t.Helper()
	okp, _ := nkeys.CreateOperator()
	seed, _ := okp.Seed()
	t.Setenv("OPERATOR_SEED", string(seed))
	op, _ := operator.LoadFromEnv()
	repo := &hfRepo{tenants: map[uuid.UUID]*tenant.Tenant{}}
	return tenant.NewService(repo, pusher, op, make([]byte, 32)), repo
}
```

并把 `tenants_test.go` 既有三处调用同步改为 `svc, _ := newHandlerSvc(t, ...)`。

2. `hfRepo.UpdateResolverState` 改为同时回填 tenant 字段（否则健康端点读不到状态）：

```go
func (f *hfRepo) UpdateResolverState(_ context.Context, id uuid.UUID, synced bool, errMsg *string) error {
	f.stateCalls++
	if t, ok := f.tenants[id]; ok {
		t.ResolverSynced = synced
		t.ResolverError = errMsg
	}
	return nil
}
```

新建 `resolver_health_test.go`：

```go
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

	h := NewMonitorHandler(nil, nil, svc, tenant.NewResolver(nil)) // nil conn → sys_conn.down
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
```

（`NewMonitorHandler(nil, nil, ...)` 中 `ResolverHealth` 不触碰 `mon`/`hub`，nil 安全。）

- [ ] **Step 2: 跑测试确认失败**

Run: `cd backend && go test ./internal/api/handler/ -run ResolverHealth -v`
Expected: 编译失败——`NewMonitorHandler` 参数数量不符 / `ResolverHealth` 未定义

- [ ] **Step 3: 实现**

`jetstream.go` 中 MonitorHandler 部分替换为：

```go
type MonitorHandler struct {
	mon     *monitor.Monitor
	hub     *monitor.Hub
	tenants *tenant.Service
	res     *tenant.Resolver
}

func NewMonitorHandler(mon *monitor.Monitor, hub *monitor.Hub, tenants *tenant.Service, res *tenant.Resolver) *MonitorHandler {
	return &MonitorHandler{mon: mon, hub: hub, tenants: tenants, res: res}
}
```

（确认 `jetstream.go` 已 import `tenant` 与 `uuid`、`time`；缺则补。）

新增 `ResolverHealth`（同文件）：

```go
func (h *MonitorHandler) ResolverHealth(w http.ResponseWriter, r *http.Request) {
	st := h.res.Status()
	ts, err := h.tenants.List(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	type unsyncedTenant struct {
		TenantID         uuid.UUID `json:"tenant_id"`
		Name             string    `json:"name"`
		AccountPublicKey string    `json:"account_public_key"`
		ResolverError    string    `json:"resolver_error,omitempty"`
		UpdatedAt        time.Time `json:"updated_at"`
	}
	var unsynced []unsyncedTenant
	for _, t := range ts {
		if t.Status != "active" || t.ResolverSynced {
			continue
		}
		u := unsyncedTenant{
			TenantID:         t.ID,
			Name:             t.Name,
			AccountPublicKey: t.AccountPublicKey,
			UpdatedAt:        t.UpdatedAt,
		}
		if t.ResolverError != nil {
			u.ResolverError = *t.ResolverError
		}
		unsynced = append(unsynced, u)
	}
	writeJSON(w, map[string]any{
		"sys_conn":         st,
		"last_reconcile_at": st.LastReconcileAt,
		"unsynced_count":   len(unsynced),
		"unsynced":         unsynced,
	})
}
```

`router.go` 在 `r.Get("/monitor/server", ...)` 一行后加：

```go
				r.Get("/monitor/resolver", d.Mon.ResolverHealth)
```

`server.go` 构造处（现 `Mon: handler.NewMonitorHandler(mon, monHub)`）改为：

```go
			Mon: handler.NewMonitorHandler(mon, monHub, tenantSvc, res),
```

- [ ] **Step 4: 跑测试确认通过**

Run: `cd backend && go test ./internal/api/handler/ -v && go build ./...`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add backend/internal/api/handler/jetstream.go backend/internal/api/handler/resolver_health_test.go backend/internal/api/handler/tenants_test.go backend/internal/api/router.go backend/cmd/nats-admin/server.go
git commit -m "feat(api): GET /monitor/resolver — sys conn status and unsynced tenants"
```

---

### Task 6: supervisor 与周期 reconcile

**Files:**
- Modify: `backend/cmd/nats-admin/server.go`
- Modify: `backend/internal/config/config.go`

**Interfaces:**
- Consumes: Task 4 的 `SetConn`/`SetLastError`/`SetLastReconcileAt`、monitor 的 `SetConn`/`Restart`
- Produces: 运行时行为（无新导出 API）；env `RECONCILE_INTERVAL`（默认 `2m`）

- [ ] **Step 1: config 增加 ReconcileInterval**

`config.go` 的 `Config` 结构加字段 `ReconcileInterval time.Duration`；`setDefaults` 加：

```go
	v.SetDefault("RECONCILE_INTERVAL", "2m")
```

`Load` 返回结构中加：

```go
		ReconcileInterval:      v.GetDuration("RECONCILE_INTERVAL"),
```

且在返回前防御：

```go
	if expiry == 0 {
		expiry = 24 * time.Hour
	}
	reconcileEvery := v.GetDuration("RECONCILE_INTERVAL")
	if reconcileEvery <= 0 {
		reconcileEvery = 2 * time.Minute
	}
```

（返回值用 `reconcileEvery`。）

- [ ] **Step 2: 连接选项加固**

`server.go` 的 `connectSystemAccount` 末尾 return 替换为（同时删除未使用的 `op *operator.Operator` 参数，函数体本就未用它）：

```go
func connectSystemAccount(cfg *config.Config) (*nats.Conn, error) {
	// ...（铸 user JWT 部分原样保留）...
	return nats.Connect(cfg.NATSURL,
		nats.UserJWTAndSeed(sysUserJWT, string(uSeed)),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
		nats.RetryOnFailedConnect(true),
		nats.Timeout(5*time.Second),
	)
}
```

调用处 `connectSystemAccount(cfg, op)` → `connectSystemAccount(cfg)`。

- [ ] **Step 3: supervisor 与 reconcile 循环**

`server.go` 新增两个函数：

```go
// superviseSysConn redials the system account connection when it is
// permanently closed (e.g. auth rejected after an operator change) and
// re-attaches the resolver and monitor to the new conn.
func superviseSysConn(ctx context.Context, cfg *config.Config, res *tenant.Resolver, mon *monitor.Monitor, conn *nats.Conn) {
	for {
		select {
		case <-ctx.Done():
			if conn != nil {
				conn.Close()
			}
			return
		case <-time.After(5 * time.Second):
		}
		if conn != nil && !conn.IsClosed() {
			continue
		}
		nc, err := connectSystemAccount(cfg)
		if err != nil {
			res.SetLastError(err.Error())
			continue
		}
		conn = nc
		res.SetConn(nc)
		mon.SetConn(nc)
		if err := mon.Restart(ctx); err != nil {
			log.Printf("warn: monitor restart after redial: %v", err)
		}
		log.Printf("system account connection re-established")
	}
}

// runReconcile pushes all active tenant JWTs immediately, then on every
// tick. Full re-push (not delta) on purpose: the resolver dir is the
// server's truth and can lose files without the DB knowing.
func runReconcile(ctx context.Context, svc *tenant.Service, res *tenant.Resolver, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	run := func() {
		results, err := svc.ReconcileAll(ctx)
		if err != nil {
			log.Printf("warn: reconcile failed: %v", err)
			return
		}
		failed := 0
		for _, r := range results {
			if !r.OK {
				failed++
				log.Printf("reconcile: push %s (%s) failed: %s", r.Name, r.AccountPublicKey, r.Error)
			}
		}
		res.SetLastReconcileAt(time.Now().UTC())
		log.Printf("reconcile: pushed %d tenant jwt(s) (%d failed)", len(results)-failed, failed)
	}
	run()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}
```

- [ ] **Step 4: 重构 server.go 启动序列**

把现有（Task 3 改过的）这段：

```go
	var sysConn *nats.Conn
	var res *tenant.Resolver
	sysConn, err = connectSystemAccount(cfg, op)
	if err != nil {
		log.Printf("warn: system account connection failed: %v (resolver/monitor unavailable)", err)
	} else {
		res = tenant.NewResolver(sysConn)
		if err := pushSystemAccountJWT(ctx, cfg, op, res); err != nil {
			log.Printf("warn: push system account jwt to cluster: %v", err)
		}
	}

	tenantSvc := tenant.NewService(tenant.NewRepository(pool), res, op, cfg.MasterKey)
	credSvc := credential.NewService(credential.NewPgRepository(pool), tenantSvc, op, cfg.MasterKey)

	if res != nil {
		if results, err := tenantSvc.ReconcileAll(ctx); err != nil {
			...启动日志...
		} else {
			...
		}
	}
```

替换为：

```go
	sysConn, err := connectSystemAccount(cfg)
	if err != nil {
		log.Printf("warn: system account connection failed: %v (supervisor will retry)", err)
		sysConn = nil
	}
	res := tenant.NewResolver(sysConn)
	if sysConn != nil {
		if err := pushSystemAccountJWT(ctx, cfg, op, res); err != nil {
			log.Printf("warn: push system account jwt to cluster: %v", err)
		}
	}

	tenantSvc := tenant.NewService(tenant.NewRepository(pool), res, op, cfg.MasterKey)
	credSvc := credential.NewService(credential.NewPgRepository(pool), tenantSvc, op, cfg.MasterKey)
```

在 `mon.Start(ctx)` 代码块之后（`adminHash` 之前）加：

```go
	go superviseSysConn(ctx, cfg, res, mon, sysConn)
	go runReconcile(ctx, tenantSvc, res, cfg.ReconcileInterval)
```

（`defer mon.Stop()` 与既有顺序保持不变；`monitor.NewMonitor(sysConn)` 在 nil conn 时 `Start` 直接返回 nil，supervisor 重拨后 `Restart` 生效。）

- [ ] **Step 5: 编译与全量回归**

Run: `cd backend && go build ./... && go vet ./... && go test ./... -race -count=1`
Expected: 全部 PASS

- [ ] **Step 6: Commit**

```bash
git add backend/cmd/nats-admin/server.go backend/internal/config/config.go
git commit -m "feat(server): sys conn supervisor and periodic full reconcile"
```

---

### Task 7: 前端类型与 hooks

**Files:**
- Modify: `frontend/src/api/tenants.ts`
- Modify: `frontend/src/api/monitor.ts`
- Modify: `frontend/src/api/credentials.ts`

**Interfaces:**
- Consumes: Task 5 的 `/monitor/resolver` 响应形状
- Produces（Task 8 依赖）:
  - `Tenant` 新字段：`resolver_synced: boolean; resolver_error: string | null; synced_at: string | null`
  - `useResolverHealth(): UseQueryResult<ResolverHealth>`
  - `useReconcile(): UseMutationResult<{pushed: number; failed: number}, ...>`
  - `useActivateTenant` onSuccess 追加 invalidate `['tenant', id]` 与 `['monitor', 'resolver']`

- [ ] **Step 1: tenants.ts 类型扩展**

`Tenant` interface 的 `updated_at: string;` 后加：

```ts
  resolver_synced: boolean;
  resolver_error: string | null;
  synced_at: string | null;
```

- [ ] **Step 2: monitor.ts 加健康 hook**

文件末尾追加：

```ts
export interface ResolverSysConn {
  up: boolean;
  last_error?: string;
  since: string;
  last_reconcile_at?: string;
}

export interface UnsyncedTenant {
  tenant_id: string;
  name: string;
  account_public_key: string;
  resolver_error?: string;
  updated_at: string;
}

export interface ResolverHealth {
  sys_conn: ResolverSysConn;
  last_reconcile_at?: string;
  unsynced_count: number;
  unsynced: UnsyncedTenant[] | null;
}

export const useResolverHealth = () =>
  useQuery({
    queryKey: ['monitor', 'resolver'],
    queryFn: async () => (await client.get<ResolverHealth>('/monitor/resolver')).data,
    refetchInterval: 30000,
  });

export const useReconcile = () => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async () =>
      (await client.post<{ pushed: number; failed: number }>('/admin/reconcile')).data,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['tenants'] });
      qc.invalidateQueries({ queryKey: ['monitor', 'resolver'] });
    },
  });
};
```

（import 行改：`import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';`）

- [ ] **Step 3: credentials.ts 的 useActivateTenant 增强**

替换为：

```ts
export const useActivateTenant = () => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => {
      await client.post(`/tenants/${id}/activate`);
    },
    onSuccess: (_data, id) => {
      qc.invalidateQueries({ queryKey: ['tenants'] });
      qc.invalidateQueries({ queryKey: ['tenant', id] });
      qc.invalidateQueries({ queryKey: ['monitor', 'resolver'] });
    },
  });
};
```

- [ ] **Step 4: 类型检查与构建**

Run: `cd frontend && pnpm build`
Expected: 构建成功无 TS 错误

- [ ] **Step 5: Commit**

```bash
git add frontend/src/api/tenants.ts frontend/src/api/monitor.ts frontend/src/api/credentials.ts
git commit -m "feat(frontend): resolver health hooks and tenant sync fields"
```

---

### Task 8: 前端告警 UI 与手动重推

**Files:**
- Modify: `frontend/src/pages/tenants/list.tsx`
- Modify: `frontend/src/pages/tenants/detail/overview.tsx`
- Modify: `frontend/src/pages/dashboard/index.tsx`

**Interfaces:**
- Consumes: Task 7 全部产物
- Produces: UI（无代码接口）

- [ ] **Step 1: list.tsx 状态列加徽标**

把

```tsx
              <td className="p-2">{t.status}</td>
```

替换为

```tsx
              <td className="p-2">
                {t.status}
                {t.status === 'active' && !t.resolver_synced && (
                  <span
                    title={t.resolver_error ?? ''}
                    className="ml-2 rounded bg-red-100 px-1.5 py-0.5 text-xs text-red-700"
                  >
                    未同步
                  </span>
                )}
              </td>
```

- [ ] **Step 2: overview.tsx 加警告卡与重推**

2a. `handleActivate` 之后加：

```tsx
  const handleResync = () => activateTenant.mutate(tenantId);
```

2b. `return (` 的 `<div className="space-y-6">` 第一个子元素位置（信息卡之前）插入：

```tsx
      {t.status === 'active' && !t.resolver_synced && (
        <div className="rounded-lg border border-red-300 bg-red-50 p-4 text-sm text-red-700">
          <div className="font-semibold">Resolver 未同步——该租户下签发的凭证当前无法连接 NATS</div>
          <div className="mt-1 break-all font-mono text-xs">{t.resolver_error ?? '未知原因'}</div>
          <button
            onClick={handleResync}
            disabled={activateTenant.isPending}
            className="mt-2 rounded-md bg-red-600 px-3 py-1.5 text-xs text-white disabled:opacity-50"
          >
            {activateTenant.isPending ? '推送中…' : '重新推送'}
          </button>
        </div>
      )}
```

2c. `fields` 数组追加一项（`['更新时间', ...]` 之后）：

```tsx
    ['Resolver 同步', t.resolver_synced ? '已同步' : '未同步'],
```

- [ ] **Step 3: dashboard/index.tsx 加 banner**

3a. import 与数据：

```tsx
import { useResolverHealth, useReconcile } from '@/api/monitor';
```

组件内：

```tsx
  const { data: health } = useResolverHealth();
  const reconcile = useReconcile();
```

3b. `<h1>` 之后、统计卡 grid 之前插入：

```tsx
      {health && (health.unsynced_count > 0 || !health.sys_conn.up) && (
        <div className="rounded-lg border border-red-300 bg-red-50 p-4 text-sm text-red-700">
          <div className="font-semibold">
            {!health.sys_conn.up
              ? 'NATS System 连接断开'
              : `${health.unsynced_count} 个租户 Resolver 未同步`}
          </div>
          {!health.sys_conn.up && health.sys_conn.last_error && (
            <div className="mt-1 break-all font-mono text-xs">{health.sys_conn.last_error}</div>
          )}
          {health.unsynced?.slice(0, 3).map((u) => (
            <div key={u.tenant_id} className="mt-1">
              {u.name}：<span className="break-all font-mono text-xs">{u.resolver_error}</span>
            </div>
          ))}
          <button
            onClick={() => reconcile.mutate()}
            disabled={reconcile.isPending}
            className="mt-2 rounded-md bg-red-600 px-3 py-1.5 text-xs text-white disabled:opacity-50"
          >
            {reconcile.isPending ? '重推中…' : '立即全量重推'}
          </button>
        </div>
      )}
```

- [ ] **Step 4: 构建**

Run: `cd frontend && pnpm build && pnpm lint`
Expected: 成功

- [ ] **Step 5: Commit**

```bash
git add frontend/src/pages/tenants/list.tsx frontend/src/pages/tenants/detail/overview.tsx frontend/src/pages/dashboard/index.tsx
git commit -m "feat(frontend): resolver drift badges, warning cards, re-push actions"
```

---

### Task 9: 文档更新与最终验证

**Files:**
- Modify: `docs/db-schema.md`
- Modify: `backend/CLAUDE.md`
- Modify: `CLAUDE.md`（根）
- Modify: `README.md`

**Interfaces:**
- Consumes: 前 8 个任务的全部行为
- Produces: 文档

- [ ] **Step 1: db-schema.md**

`tenants` 表定义的 `updated_at` 行后加：

```sql
  resolver_synced       BOOLEAN     DEFAULT FALSE,     -- 账号 JWT 是否已进 resolver
  resolver_error        TEXT,                           -- 最近一次 push 失败原因（成功时清空）
  synced_at             TIMESTAMPTZ,                    -- 最近一次成功 push 时间
```

「设计约定」列表追加一条：

```
- resolver_synced 由 pushAndRecord 统一维护；active 且未同步的租户会在后台 banner 与列表徽标中告警
```

- [ ] **Step 2: backend/CLAUDE.md**

2a. 「环境变量」代码块 `JWT_EXPIRY=24h` 行后加：

```env
RECONCILE_INTERVAL=2m               # 周期全量重推 active 租户的间隔
```

2b. 「API 路由」块 `POST /api/v1/admin/reconcile` 行后加：

```
GET    /api/v1/monitor/resolver                    # sys 连接状态 + 未同步租户明细
```

2c. 文件结构 `internal/tenant/` 注释行改为：

```
│   │   ├── service.go         Account 生命周期业务逻辑（pushAndRecord 统一 push + 状态落库）
```

并追加一段（「连接池」小节之前）：

```markdown
## Resolver 同步与自愈

- 所有 push 走 `tenant.Service.pushAndRecord`：成功置 `resolver_synced=true`，失败把服务端拒绝原文写入 `resolver_error`
- 创建租户在 resolver 不可达/push 被拒时硬失败（HTTP 503）并回滚，杜绝「DB 有、resolver 无」的漂移
- `superviseSysConn`：sys 连接永久断开后重拨并重挂 resolver/monitor
- `runReconcile`：启动即推 + 每 `RECONCILE_INTERVAL` 全量幂等重推 active 租户
```

- [ ] **Step 3: 根 CLAUDE.md 约束 5**

把

```
5. Resolver push 失败必须回滚 DB（或补偿删除），不允许状态漂移
```

替换为

```
5. Resolver push 失败必须回滚 DB（或补偿删除），不允许状态漂移；创建租户必须 push 成功才算创建成功，所有 push 走 pushAndRecord 统一记录同步状态
```

- [ ] **Step 4: README.md**

Features 列表「Resolver Reconciliation」条目替换为：

```markdown
- **Resolver Reconciliation** — Every account-JWT push records per-tenant sync state (`resolver_synced` / `resolver_error`). Creates hard-fail when the resolver is unreachable, a supervisor re-dials the system-account connection, and all active tenants are re-pushed idempotently at startup and on a configurable interval (`RECONCILE_INTERVAL`, default 2m). The dashboard surfaces drift with per-tenant and global re-push actions.
```

- [ ] **Step 5: 最终验证**

Run: `cd backend && go test ./... -race -count=1 && go vet ./... && go build ./...`
Run: `cd frontend && pnpm build && pnpm lint`
Expected: 全部通过

- [ ] **Step 6: Commit**

```bash
git add docs/db-schema.md backend/CLAUDE.md CLAUDE.md README.md
git commit -m "docs: resolver sync semantics, env, endpoints, constraints"
```

---

## 可选手工验证（有 docker 环境时）

```bash
docker compose up -d nats postgres
go run ./cmd/nats-admin migrate up "$DATABASE_URL"
go run ./cmd/nats-admin server
# 1. 停掉 nats 容器 → POST /tenants 应 503 且报 resolver unavailable
# 2. 起 nats → 等 supervisor 重拨（≤5s）→ 再建租户应成功
# 3. 删除 resolver 目录内某租户 .jwt → 等 RECONCILE_INTERVAL → 文件应恢复、
#    期间 dashboard banner 显示未同步
```
