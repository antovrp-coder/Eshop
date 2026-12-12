package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAuthContextExtractJWT(t *testing.T) {
	const secret = "test-signing-secret"

	echoHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uid, _ := r.Context().Value(UserIDKey).(string)
		role, _ := r.Context().Value(UserRoleKey).(string)
		w.Header().Set("X-Test-UID", uid)
		w.Header().Set("X-Test-Role", role)
		w.WriteHeader(http.StatusOK)
	})
	wrapped := AuthContextExtract(secret)(echoHandler)

	// 1. Valid signed token
	tok, err := IssueToken(secret, "usr_42", "ADMIN", time.Hour)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("X-Test-UID") != "usr_42" || rec.Header().Get("X-Test-Role") != "ADMIN" {
		t.Fatalf("unexpected claims: uid=%q role=%q", rec.Header().Get("X-Test-UID"), rec.Header().Get("X-Test-Role"))
	}

	// 2. Arbitrary dotted string must be rejected with 401
	reqBad := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	reqBad.Header.Set("Authorization", "Bearer fake.token.value")
	recBad := httptest.NewRecorder()
	wrapped.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for forged token, got %d", recBad.Code)
	}

	// 3. Expired token must be rejected with 401
	expiredTok, err := IssueToken(secret, "usr_42", "CUSTOMER", -time.Minute)
	if err != nil {
		t.Fatalf("issue expired token: %v", err)
	}
	reqExp := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	reqExp.Header.Set("Authorization", "Bearer "+expiredTok)
	recExp := httptest.NewRecorder()
	wrapped.ServeHTTP(recExp, reqExp)
	if recExp.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired token, got %d", recExp.Code)
	}

	// 4. Anonymous request passes through without user context
	reqAnon := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	recAnon := httptest.NewRecorder()
	wrapped.ServeHTTP(recAnon, reqAnon)
	if recAnon.Code != http.StatusOK || recAnon.Header().Get("X-Test-UID") != "" {
		t.Fatalf("anonymous request failed: status=%d uid=%q", recAnon.Code, recAnon.Header().Get("X-Test-UID"))
	}
}

func TestRecoveryAndRequestID(t *testing.T) {
	panicking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})
	h := Chain(RequestID(), Recovery())(panicking)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if rec.Header().Get("X-Request-ID") == "" {
		t.Fatal("expected X-Request-ID header to be set")
	}
}
