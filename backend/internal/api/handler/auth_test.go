package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func newTestAuthHandler(t *testing.T) (*AuthHandler, string) {
	t.Helper()
	password := "s3cret-pass"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 4)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}
	return NewAuthHandler("admin", string(hash), []byte("test-secret-test-secret-test-secret-1234"), time.Hour), password
}

func postLogin(h *AuthHandler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.Login(rr, req)
	return rr
}

func TestLogin_Success(t *testing.T) {
	h, password := newTestAuthHandler(t)
	rr := postLogin(h, `{"username":"admin","password":"`+password+`"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
		AdminID   string    `json:"admin_id"`
		Role      string    `json:"role"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Token == "" {
		t.Fatal("token is empty")
	}
	if resp.AdminID != "admin" {
		t.Fatalf("admin_id: got %q, want admin", resp.AdminID)
	}
	if resp.Role != "super" {
		t.Fatalf("role: got %q, want super", resp.Role)
	}
}

func TestLogin_WrongPassword(t *testing.T) {
	h, _ := newTestAuthHandler(t)
	rr := postLogin(h, `{"username":"admin","password":"nope"}`)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", rr.Code)
	}
}

func TestLogin_WrongUsername(t *testing.T) {
	h, password := newTestAuthHandler(t)
	rr := postLogin(h, `{"username":"root","password":"`+password+`"}`)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", rr.Code)
	}
}

func TestLogin_BadJSON(t *testing.T) {
	h, _ := newTestAuthHandler(t)
	rr := postLogin(h, `not-json`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", rr.Code)
	}
}