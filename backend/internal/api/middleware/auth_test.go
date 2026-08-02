package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "test-secret-test-secret-test-secret-1234"

func mintToken(t *testing.T, exp time.Time, sub string) string {
	t.Helper()
	if sub == "" {
		sub = "admin"
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":  sub,
		"role": "admin",
		"exp":  exp.Unix(),
		"iat":  time.Now().Unix(),
	})
	signed, err := tok.SignedString([]byte(testSecret))
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func protectedHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func runMiddleware(req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	mw := RequireAdmin([]byte(testSecret))(http.HandlerFunc(protectedHandler))
	mw.ServeHTTP(rr, req)
	return rr
}

func TestRequireAdmin_MissingHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("expected no WWW-Authenticate, got %q", got)
	}
}

func TestRequireAdmin_MalformedHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer not-a-jwt")
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("expected no WWW-Authenticate, got %q", got)
	}
}

func TestRequireAdmin_ExpiredToken(t *testing.T) {
	tok := mintToken(t, time.Now().Add(-1*time.Hour), "")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "SessionExpired" {
		t.Fatalf("WWW-Authenticate: got %q, want SessionExpired", got)
	}
}

func TestRequireAdmin_BadSignature(t *testing.T) {
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": "admin",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	signed, _ := tok.SignedString([]byte("wrong-secret-wrong-secret-wrong-secret-123"))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+signed)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("expected no WWW-Authenticate, got %q", got)
	}
}

func TestRequireAdmin_WrongSub(t *testing.T) {
	tok := mintToken(t, time.Now().Add(time.Hour), "not-admin")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", rr.Code)
	}
}

func TestRequireAdmin_ValidToken(t *testing.T) {
	tok := mintToken(t, time.Now().Add(time.Hour), "")
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+tok)

	capturedAdmin := ""
	captureHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAdmin = AdminID(r.Context())
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	rr := httptest.NewRecorder()
	mw := RequireAdmin([]byte(testSecret))(captureHandler)
	mw.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200", rr.Code)
	}
	if body := rr.Body.String(); body != "ok" {
		t.Fatalf("body: got %q", body)
	}
	if capturedAdmin != "admin" {
		t.Fatalf("AdminID(ctx): got %q, want %q", capturedAdmin, "admin")
	}
}

func TestRequireAdmin_ExpiredTokenWithBadSignature(t *testing.T) {
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": "admin",
		"exp": time.Now().Add(-1 * time.Hour).Unix(),
	})
	signed, err := tok.SignedString([]byte("wrong-secret-wrong-secret-wrong-secret-123"))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+signed)
	rr := runMiddleware(req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", rr.Code)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "" {
		t.Fatalf("expected empty WWW-Authenticate, got %q", got)
	}
}
