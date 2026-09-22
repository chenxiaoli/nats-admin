package middleware

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
)

// matchAPIKey returns the name of the configured key equal to presented.
// Digesting both sides before ConstantTimeCompare keeps the comparison
// constant-time regardless of key length and avoids leaking which
// configured entry matched.
func matchAPIKey(keys map[string]string, presented string) (string, bool) {
	h := sha256.Sum256([]byte(presented))
	for name, k := range keys {
		kh := sha256.Sum256([]byte(k))
		if subtle.ConstantTimeCompare(h[:], kh[:]) == 1 {
			return name, true
		}
	}
	return "", false
}

// RequireAdminOrAPIKey authenticates machine callers via X-API-Key and
// everything else via the admin session JWT (RequireAdmin). X-API-Key takes
// precedence when both headers are present; its context identity becomes the
// key name, so actions can be attributed to the calling service.
func RequireAdminOrAPIKey(secret []byte, keys map[string]string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		jwtmw := RequireAdmin(secret)(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			presented := r.Header.Get("X-API-Key")
			if presented == "" {
				jwtmw.ServeHTTP(w, r)
				return
			}
			name, ok := matchAPIKey(keys, presented)
			if !ok {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			ctx := context.WithValue(r.Context(), adminIDKey, name)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
