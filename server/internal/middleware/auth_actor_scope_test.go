package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
)

// TestAuth_StripsClientSuppliedActorScope pins the same invariant for
// X-Actor-Scope (M-1145): only the mag_ branch re-sets it from the token row's
// admin_scope, so a client-supplied "admin" must never reach a handler.
func TestAuth_StripsClientSuppliedActorScope(t *testing.T) {
	var gotActorScope string
	mw := Auth(nil, nil, nil, nil)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotActorScope = r.Header.Get("X-Actor-Scope")
		w.WriteHeader(http.StatusOK)
	}))

	token := generateToken(validClaims(), auth.JWTSecret())
	req := httptest.NewRequest("GET", "/api/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Actor-Scope", "admin")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if gotActorScope != "" {
		t.Fatalf("X-Actor-Scope must be cleared on non-admin-token paths, got %q", gotActorScope)
	}
}
