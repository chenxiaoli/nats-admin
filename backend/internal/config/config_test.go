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
