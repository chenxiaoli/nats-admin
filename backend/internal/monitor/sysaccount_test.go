package monitor

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReconcileServersDropsZombieAfterServerRestart(t *testing.T) {
	oldBoot := ServerStats{ID: "OLDID", Name: "nats-1", Connections: 5}
	newBoot := ServerStats{ID: "NEWID", Name: "nats-1", Connections: 2}
	sweepReply := ServerStats{ID: "NEWID", Name: "nats-1"} // sweep reply parsed before next STATSZ push

	got := reconcileServers([]ServerStats{oldBoot, newBoot}, []ServerStats{sweepReply})
	if len(got) != 1 {
		t.Fatalf("want zombie evicted, got %d entries: %+v", len(got), got)
	}
	if got[0].ID != "NEWID" {
		t.Fatalf("want NEWID kept, got %s", got[0].ID)
	}
	if got[0].Connections != 2 {
		t.Fatalf("want cached stats preserved (conns=2), got %d", got[0].Connections)
	}
}

func TestReconcileServersAppendsNewServer(t *testing.T) {
	existing := ServerStats{ID: "A", Name: "nats-1", Connections: 1}
	fresh := ServerStats{ID: "B", Name: "nats-2", Connections: 9}

	got := reconcileServers([]ServerStats{existing}, []ServerStats{existing, fresh})
	if len(got) != 2 {
		t.Fatalf("want 2 servers, got %d: %+v", len(got), got)
	}
	if got[1].ID != "B" || got[1].Connections != 9 {
		t.Fatalf("want B appended with its sweep stats, got %+v", got[1])
	}
}

func TestReconcileServersEmptySweepKeepsCache(t *testing.T) {
	// A failed sweep (conn swap, timeout) must not be interpreted as
	// "no servers exist" and wipe the cache.
	current := []ServerStats{{ID: "A", Name: "nats-1", Connections: 1}}

	got := reconcileServers(current, nil)
	if len(got) != 1 || got[0].ID != "A" {
		t.Fatalf("empty sweep must be a no-op, got %+v", got)
	}
}

// Raw payload captured from a live NATS 2.10.24 reply to $SYS.REQ.SERVER.PING
// (identical envelope to $SYS.SERVER.<sid>.STATSZ pushes).
const statzPayload = `{"server":{"name":"nats-admin-dev","host":"0.0.0.0","id":"NCWNE6CPA4TQO3W36OGF2ZIXSOINQEPJRNIBHMR3I5MY7IHIL4EVQYKJ","ver":"2.10.24","jetstream":true,"flags":3,"seq":187,"time":"2026-09-22T20:46:45.431988115Z"},"statsz":{"start":"2026-09-22T20:33:45.215209784Z","mem":17276928,"cores":32,"cpu":0,"connections":3,"total_connections":3,"active_accounts":2,"subscriptions":76,"sent":{"msgs":132,"bytes":84665},"received":{"msgs":11,"bytes":5924},"slow_consumers":0,"active_servers":1,"jetstream":{"config":{"max_memory":1000000000,"max_storage":10000000000,"sync_interval":120000000000,"compress_ok":true},"stats":{"memory":0,"storage":0,"reserved_memory":0,"reserved_storage":0,"accounts":0,"ha_assets":0,"api":{"total":0,"errors":0}}}}}`

func TestParseStatz(t *testing.T) {
	s, ok := parseStatz([]byte(statzPayload))
	if !ok {
		t.Fatal("parseStatz rejected a real PING reply payload")
	}
	if s.ID != "NCWNE6CPA4TQO3W36OGF2ZIXSOINQEPJRNIBHMR3I5MY7IHIL4EVQYKJ" {
		t.Fatalf("ID: got %q", s.ID)
	}
	if s.Name != "nats-admin-dev" {
		t.Fatalf("Name: got %q", s.Name)
	}
	if s.Connections != 3 || s.Subscriptions != 76 {
		t.Fatalf("conns/subs: got %d/%d", s.Connections, s.Subscriptions)
	}
	if s.InMsgs != 11 || s.OutMsgs != 132 || s.InBytes != 5924 || s.OutBytes != 84665 {
		t.Fatalf("traffic: got in=%d/%d out=%d/%d", s.InMsgs, s.InBytes, s.OutMsgs, s.OutBytes)
	}
	if _, err := time.ParseDuration(s.Uptime); err != nil {
		t.Fatalf("Uptime not a duration: %q (%v)", s.Uptime, err)
	}
}

func TestParseStatzRejectsGarbage(t *testing.T) {
	if _, ok := parseStatz([]byte("not json")); ok {
		t.Fatal("parseStatz accepted garbage")
	}
	var empty struct{}
	if b, err := json.Marshal(empty); err == nil {
		if _, ok := parseStatz(b); ok {
			t.Fatal("parseStatz accepted a schema-less object")
		}
	}
}

// Raw payload captured from a live NATS 2.10.24 reply to
// $SYS.REQ.ACCOUNT.<pubkey>.STATZ — stats live under data.account_statz[].
const accountStatzPayload = `{"server":{"name":"nats-admin-dev","id":"NCWNE6CPA4TQO3W36OGF2ZIXSOINQEPJRNIBHMR3I5MY7IHIL4EVQYKJ"},"data":{"server_id":"NCWNE6CPA4TQO3W36OGF2ZIXSOINQEPJRNIBHMR3I5MY7IHIL4EVQYKJ","now":"2026-09-22T20:46:45.933213335Z","account_statz":[{"acc":"AAMAGGPRY2GHH3Q3M35PE74HHI3UQLLN4GZM5MXW62SMGIIJGWCJ5DGR","conns":2,"leafnodes":0,"total_conns":2,"num_subscriptions":66,"sent":{"msgs":131,"bytes":85023},"received":{"msgs":10,"bytes":5920},"slow_consumers":0}]}}`

func TestParseAccountStatzReply(t *testing.T) {
	const pub = "AAMAGGPRY2GHH3Q3M35PE74HHI3UQLLN4GZM5MXW62SMGIIJGWCJ5DGR"
	a, ok := parseAccountStatzReply([]byte(accountStatzPayload), pub)
	if !ok {
		t.Fatal("parseAccountStatzReply rejected a real STATZ reply")
	}
	if a.AccountID != pub {
		t.Fatalf("AccountID: got %q", a.AccountID)
	}
	if a.Connections != 2 || a.TotalConns != 2 {
		t.Fatalf("conns: got %d/%d", a.Connections, a.TotalConns)
	}
	if a.InMsgs != 10 || a.OutMsgs != 131 || a.InBytes != 5920 || a.OutBytes != 85023 {
		t.Fatalf("traffic: got in=%d/%d out=%d/%d", a.InMsgs, a.InBytes, a.OutMsgs, a.OutBytes)
	}

	if _, ok := parseAccountStatzReply([]byte(accountStatzPayload), "AOTHER"); ok {
		t.Fatal("reply for a different account must not match")
	}
}
