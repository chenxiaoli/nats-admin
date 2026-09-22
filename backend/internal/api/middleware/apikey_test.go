package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

var testKeys = map[string]string{
	"billing-svc":  "key-billing-0123456789abcdef",
	"agent-runner": "key-agent-fedcba9876543210",
}

func runAPIKeyMiddleware(keys map[string]string, req *http.Request) (*httptest.ResponseRecorder, string) {
	captured := ""
	capture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = AdminID(r.Context())
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	rr := httptest.NewRecorder()
	mw := RequireAdminOrAPIKey([]byte(testSecret), keys)(capture)
	mw.ServeHTTP(rr, req)
	return rr, captured
}

func TestAPIKey_Valid(t *testing.T) {
	for name, key := range testKeys {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("X-API-Key", key)
		rr, id := runAPIKeyMiddleware(testKeys, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("key %q: status %d, want 200", name, rr.Code)
		}
		if id != name {
			t.Fatalf("key %q: AdminID %q, want the key name", name, id)
		}
	}
}

func TestAPIKey_WrongKey(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-API-Key", "totally-wrong-key")
	rr, _ := runAPIKeyMiddleware(testKeys, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rr.Code)
	}
}

func TestAPIKey_NotConfigured(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-API-Key", "key-billing-0123456789abcdef")
	rr, _ := runAPIKeyMiddleware(nil, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("with no keys configured a presented key must 401, got %d", rr.Code)
	}
}

func TestAPIKey_FallbackToJWT(t *testing.T) {
	tok := mintToken(t, time.Now().Add(time.Hour), "")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rr, id := runAPIKeyMiddleware(testKeys, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 (JWT path must keep working)", rr.Code)
	}
	if id != "admin" {
		t.Fatalf("AdminID %q, want admin", id)
	}
}

func TestAPIKey_NoCredentials(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	rr, _ := runAPIKeyMiddleware(testKeys, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rr.Code)
	}
}

func TestAPIKey_HeaderTakesPrecedenceOverAuthorization(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-API-Key", "key-agent-fedcba9876543210")
	req.Header.Set("Authorization", "Bearer garbage")
	rr, id := runAPIKeyMiddleware(testKeys, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 (valid key must win over bad Authorization)", rr.Code)
	}
	if id != "agent-runner" {
		t.Fatalf("AdminID %q, want agent-runner", id)
	}
}

func TestMatchAPIKey_ByName(t *testing.T) {
	if name, ok := matchAPIKey(testKeys, "key-billing-0123456789abcdef"); !ok || name != "billing-svc" {
		t.Fatalf("got %q,%v", name, ok)
	}
	if _, ok := matchAPIKey(testKeys, "key-billing-0123456789abcdeg"); ok {
		t.Fatal("near-miss key must not match")
	}
}
