package monitor

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

type ServerStats struct {
	Name          string `json:"name"`
	ID            string `json:"id"`
	Connections   int    `json:"connections"`
	Subscriptions int    `json:"subscriptions"`
	InMsgs        int64  `json:"in_msgs"`
	OutMsgs       int64  `json:"out_msgs"`
	InBytes       int64  `json:"in_bytes"`
	OutBytes      int64  `json:"out_bytes"`
	Uptime        string `json:"uptime"`
}

type AccountStats struct {
	AccountID   string `json:"account_id"`
	Connections int    `json:"connections"`
	TotalConns  int    `json:"total_conns"`
	InMsgs      int64  `json:"in_msgs"`
	OutMsgs     int64  `json:"out_msgs"`
	InBytes     int64  `json:"in_bytes"`
	OutBytes    int64  `json:"out_bytes"`
}

// statzEnvelope is the shared schema of $SYS.SERVER.<sid>.STATSZ pushes and
// replies to $SYS.REQ.SERVER.PING (verified against NATS 2.10.24).
type statzEnvelope struct {
	Server struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	} `json:"server"`
	Statsz struct {
		Connections   int `json:"connections"`
		Subscriptions int `json:"subscriptions"`
		Received      struct {
			Msgs  int64 `json:"msgs"`
			Bytes int64 `json:"bytes"`
		} `json:"received"`
		Sent struct {
			Msgs  int64 `json:"msgs"`
			Bytes int64 `json:"bytes"`
		} `json:"sent"`
		Start time.Time `json:"start"`
	} `json:"statsz"`
}

func parseStatz(data []byte) (ServerStats, bool) {
	var raw statzEnvelope
	if err := json.Unmarshal(data, &raw); err != nil {
		return ServerStats{}, false
	}
	if raw.Server.ID == "" || raw.Server.Name == "" {
		return ServerStats{}, false
	}
	return ServerStats{
		Name:          raw.Server.Name,
		ID:            raw.Server.ID,
		Connections:   raw.Statsz.Connections,
		Subscriptions: raw.Statsz.Subscriptions,
		InMsgs:        raw.Statsz.Received.Msgs,
		OutMsgs:       raw.Statsz.Sent.Msgs,
		InBytes:       raw.Statsz.Received.Bytes,
		OutBytes:      raw.Statsz.Sent.Bytes,
		Uptime:        time.Since(raw.Statsz.Start).Truncate(time.Second).String(),
	}, true
}

// reconcileServers merges a PING sweep result into the cached list: entries
// still present in the sweep keep their cached (fresher) stats, entries absent
// from the sweep are dropped — this evicts servers that restarted under a new
// per-boot ID — and sweep entries not yet cached are appended. An empty sweep
// means the sweep itself failed, not that no servers exist; the cache is kept.
func reconcileServers(current, sweep []ServerStats) []ServerStats {
	if len(sweep) == 0 {
		return current
	}
	swept := make(map[string]bool, len(sweep))
	for _, s := range sweep {
		swept[s.ID] = true
	}
	out := make([]ServerStats, 0, len(sweep))
	for _, c := range current {
		if swept[c.ID] {
			out = append(out, c)
		}
	}
	known := make(map[string]bool, len(out))
	for _, c := range out {
		known[c.ID] = true
	}
	for _, s := range sweep {
		if !known[s.ID] {
			out = append(out, s)
		}
	}
	return out
}

type Monitor struct {
	mu          sync.RWMutex
	servers     []ServerStats
	accounts    map[string]AccountStats
	conn        *nats.Conn
	subs        []*nats.Subscription
	sweepCancel context.CancelFunc
}

func NewMonitor(sysConn *nats.Conn) *Monitor {
	return &Monitor{conn: sysConn, accounts: make(map[string]AccountStats)}
}

func (m *Monitor) Start(ctx context.Context) error {
	// Hold m.mu across setup: SetConn (supervisor redial) and Stop can run
	// concurrently with Start, and both touch m.conn / m.subs. nats.Conn
	// Subscribe only enqueues locally (no network round-trip), so holding
	// the lock here does not block on the network.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn == nil {
		return nil
	}

	// Subscribe to server stats. NATS 2.10 publishes these to
	// $SYS.SERVER.<sid>.STATSZ (note the trailing Z) on a server interval
	// (default 1m). Earlier doc that called the suffix "STATZ" was wrong.
	sub1, err := m.conn.Subscribe("$SYS.SERVER.*.STATSZ", func(msg *nats.Msg) {
		s, ok := parseStatz(msg.Data)
		if !ok {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		found := false
		for i, sv := range m.servers {
			if sv.ID == s.ID {
				m.servers[i] = s
				found = true
				break
			}
		}
		if !found {
			m.servers = append(m.servers, s)
		}
	})
	if err != nil {
		return err
	}

	// Subscribe to per-account connection events. NATS publishes these to
	// $SYS.SERVER.ACCOUNT.<pubkey>.CONNS (not "STATZ") at the account-stat
	// interval (default ~10s). Each payload is a single account's snapshot.
	sub2, err := m.conn.Subscribe("$SYS.SERVER.ACCOUNT.*.CONNS", func(msg *nats.Msg) {
		var raw struct {
			Acc        string `json:"acc"`
			Conns      int    `json:"conns"`
			TotalConns int    `json:"total_conns"`
		}
		if err := json.Unmarshal(msg.Data, &raw); err != nil {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.accounts[raw.Acc] = AccountStats{
			AccountID:   raw.Acc,
			Connections: raw.Conns,
			TotalConns:  raw.TotalConns,
		}
	})
	if err != nil {
		sub1.Unsubscribe()
		return err
	}

	m.subs = []*nats.Subscription{sub1, sub2}

	// Periodic sweep evicts servers that restarted under a new per-boot ID
	// (STATSZ pushes only append, so without a sweep they linger forever).
	if m.sweepCancel != nil {
		m.sweepCancel()
	}
	sctx, cancel := context.WithCancel(ctx)
	m.sweepCancel = cancel
	go m.sweepLoop(sctx)

	return nil
}

func (m *Monitor) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.subs {
		_ = s.Unsubscribe()
	}
	m.subs = nil
	if m.sweepCancel != nil {
		m.sweepCancel()
		m.sweepCancel = nil
	}
}

// sweepLoop runs an initial sweep, then one every sweepInterval. The ctx is
// cancelled by Stop/Start, so a supervisor redial never leaves two loops.
func (m *Monitor) sweepLoop(ctx context.Context) {
	m.sweepServers(ctx)
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.sweepServers(ctx)
		}
	}
}

const (
	sweepInterval = 30 * time.Second
	sweepQuiet    = 500 * time.Millisecond
	sweepDeadline = 3 * time.Second
)

// sweepServers asks every server to identify itself and reconciles the cache
// against the replies. RequestWithContext would see only ONE responder even
// in a cluster, so collect replies on a dedicated inbox instead.
func (m *Monitor) sweepServers(ctx context.Context) {
	nc := m.currentConn()
	if nc == nil || !nc.IsConnected() {
		return
	}
	inbox := nats.NewInbox()
	sub, err := nc.SubscribeSync(inbox)
	if err != nil {
		return
	}
	defer sub.Unsubscribe()
	if err := nc.PublishRequest("$SYS.REQ.SERVER.PING", inbox, nil); err != nil {
		return
	}
	_ = nc.Flush()

	deadline := time.Now().Add(sweepDeadline)
	var sweep []ServerStats
	for time.Now().Before(deadline) {
		msg, err := sub.NextMsg(sweepQuiet)
		if err != nil {
			break // quiet window elapsed: all replies collected
		}
		if s, ok := parseStatz(msg.Data); ok {
			sweep = append(sweep, s)
		}
	}
	if len(sweep) == 0 {
		return
	}
	m.mu.Lock()
	m.servers = reconcileServers(m.servers, sweep)
	m.mu.Unlock()
}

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

func (m *Monitor) Servers() []ServerStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ServerStats, len(m.servers))
	copy(out, m.servers)
	return out
}

func (m *Monitor) Accounts() []AccountStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AccountStats, 0, len(m.accounts))
	for _, a := range m.accounts {
		out = append(out, a)
	}
	return out
}

func (m *Monitor) Account(pubKey string) *AccountStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.accounts[pubKey]
	if !ok {
		return nil
	}
	return &a
}

// currentConn snapshots the sys connection; reading m.conn directly races
// with SetConn on supervisor redials.
func (m *Monitor) currentConn() *nats.Conn {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.conn
}

func (m *Monitor) RequestServerStats(ctx context.Context) ([]ServerStats, error) {
	if m.currentConn() == nil {
		return nil, nil
	}
	m.sweepServers(ctx)
	return m.Servers(), nil
}

// parseAccountStatzReply decodes a reply to $SYS.REQ.ACCOUNT.<pub>.STATZ:
// stats are nested under data.account_statz[], one entry per account.
func parseAccountStatzReply(data []byte, pubKey string) (AccountStats, bool) {
	var raw struct {
		Data struct {
			AccountStatz []struct {
				Acc        string `json:"acc"`
				Conns      int    `json:"conns"`
				TotalConns int    `json:"total_conns"`
				Sent       struct {
					Msgs  int64 `json:"msgs"`
					Bytes int64 `json:"bytes"`
				} `json:"sent"`
				Received struct {
					Msgs  int64 `json:"msgs"`
					Bytes int64 `json:"bytes"`
				} `json:"received"`
			} `json:"account_statz"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return AccountStats{}, false
	}
	for _, a := range raw.Data.AccountStatz {
		if a.Acc == pubKey {
			return AccountStats{
				AccountID:   a.Acc,
				Connections: a.Conns,
				TotalConns:  a.TotalConns,
				InMsgs:      a.Received.Msgs,
				OutMsgs:     a.Sent.Msgs,
				InBytes:     a.Received.Bytes,
				OutBytes:    a.Sent.Bytes,
			}, true
		}
	}
	return AccountStats{}, false
}

func (m *Monitor) RequestAccountStats(ctx context.Context, pubKey string) (*AccountStats, error) {
	nc := m.currentConn()
	if nc == nil {
		return nil, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	subj := "$SYS.REQ.ACCOUNT." + pubKey + ".STATZ"
	resp, err := nc.RequestWithContext(cctx, subj, nil)
	if err != nil {
		return m.Account(pubKey), nil
	}
	stats, ok := parseAccountStatzReply(resp.Data, pubKey)
	if !ok {
		return m.Account(pubKey), nil
	}
	m.mu.Lock()
	m.accounts[pubKey] = stats
	m.mu.Unlock()
	return &stats, nil
}
