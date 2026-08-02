package handler

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	adminSub  = "admin"
	adminRole = "super"
)

type AuthHandler struct {
	adminUsername     string
	adminPasswordHash []byte
	jwtSecret         []byte
	expiry            time.Duration
}

// NewAuthHandler authenticates against an env-configured single admin.
// passwordHash must already be a bcrypt cost-12 hash; the server hashes
// the plaintext at startup and passes the result here.
func NewAuthHandler(username, passwordHash string, jwtSecret []byte, expiry time.Duration) *AuthHandler {
	return &AuthHandler{
		adminUsername:     username,
		adminPasswordHash: []byte(passwordHash),
		jwtSecret:         jwtSecret,
		expiry:            expiry,
	}
}

type loginReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type loginResp struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	AdminID   string    `json:"admin_id"`
	Role      string    `json:"role"`
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Username != h.adminUsername {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	if bcrypt.CompareHashAndPassword(h.adminPasswordHash, []byte(req.Password)) != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	exp := time.Now().Add(h.expiry)
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":  adminSub,
		"role": adminRole,
		"exp":  exp.Unix(),
		"iat":  time.Now().Unix(),
	})
	signed, err := tok.SignedString(h.jwtSecret)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, loginResp{Token: signed, ExpiresAt: exp, AdminID: adminSub, Role: adminRole})
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}