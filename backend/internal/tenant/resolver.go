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

// DeleteSigner signs the operator JWT that NATS requires to drop an account
// from the resolver. *operator.Operator implements it.
type DeleteSigner interface {
	SignDeleteRequest(accountPubKeys ...string) (string, error)
}

type Resolver struct {
	mu            sync.RWMutex
	sysConn       *nats.Conn
	signer        DeleteSigner
	timeout       time.Duration
	lastErr       string
	since         time.Time
	lastReconcile time.Time
}

func NewResolver(sysConn *nats.Conn, signer DeleteSigner) *Resolver {
	return &Resolver{sysConn: sysConn, signer: signer, timeout: 5 * time.Second}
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
	r.mu.RLock()
	signer := r.signer
	r.mu.RUnlock()
	if signer == nil {
		return fmt.Errorf("%w: no operator signer for delete request", ErrPushUnreachable)
	}
	req, err := signer.SignDeleteRequest(accountPubKey)
	if err != nil {
		return fmt.Errorf("sign delete request: %w", err)
	}
	nc := r.conn()
	if nc == nil {
		return fmt.Errorf("%w: no system account connection", ErrPushUnreachable)
	}
	cctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	resp, err := nc.RequestWithContext(cctx, "$SYS.REQ.CLAIMS.DELETE", []byte(req))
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
