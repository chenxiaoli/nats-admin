package config

import "testing"

func TestParseAPIKeys_Valid(t *testing.T) {
	got, err := parseAPIKeys("billing-svc:abc123, agent-runner:def456")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 keys, got %d: %v", len(got), got)
	}
	if got["billing-svc"] != "abc123" || got["agent-runner"] != "def456" {
		t.Fatalf("bad parse: %v", got)
	}
}

func TestParseAPIKeys_Empty(t *testing.T) {
	got, err := parseAPIKeys("")
	if err != nil {
		t.Fatalf("empty string must not error: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("want empty map, got %v", got)
	}
	if got, err := parseAPIKeys("   "); err != nil || len(got) != 0 {
		t.Fatalf("whitespace-only must yield empty map, got %v (%v)", got, err)
	}
}

func TestParseAPIKeys_Malformed(t *testing.T) {
	for _, raw := range []string{
		"no-colon-here",
		":missing-name",
		"missing-key:",
		"good:key1,bad-entry",
	} {
		if _, err := parseAPIKeys(raw); err == nil {
			t.Fatalf("parseAPIKeys(%q) should error", raw)
		}
	}
}

func TestParseAPIKeys_DuplicateName(t *testing.T) {
	if _, err := parseAPIKeys("svc:key1,svc:key2"); err == nil {
		t.Fatal("duplicate names must error, last-one-wins hides misconfiguration")
	}
}

func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgresql://u:p@localhost:5432/db")
	t.Setenv("NATS_URL", "nats://localhost:4222")
	t.Setenv("OPERATOR_SEED", "SOAKOSKW2PLBITHRAGTEDVDJA6MW2IQX54HHU7BICBIZZU62Z55P6DQKJM")
	t.Setenv("SYSTEM_ACCOUNT_SEED", "SAAI3PUWNBASKPCPC7FCCWACFZYRCKU3IVLG6XA6K7X66ZZNLDVDUMSI7A")
	t.Setenv("MASTER_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("JWT_SECRET", "78cd96eb7bd6f9082cf939f54e28cb959c5218a316870a85770c70ca58a13b57")
	t.Setenv("ADMIN_USERNAME", "admin")
	t.Setenv("ADMIN_PASSWORD", "changeme")
}

func TestLoad_AutoMigrateDefaultsOn(t *testing.T) {
	setRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.AutoMigrate {
		t.Fatal("AUTO_MIGRATE must default to true so a new binary never serves against an old schema")
	}
}

func TestLoad_AutoMigrateDisabled(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AUTO_MIGRATE", "false")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.AutoMigrate {
		t.Fatal("expected AUTO_MIGRATE=false to disable startup migration")
	}
}
