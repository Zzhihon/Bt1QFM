package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"Bt1QFM/core/auth"

	"github.com/gorilla/mux"
)

func newTestAuth(t *testing.T) (authenticator, string) {
	t.Helper()
	tokens := auth.NewTokens("test-secret")
	token, err := tokens.Issue(auth.Identity{UserID: 9, Username: "carol"})
	if err != nil {
		t.Fatal(err)
	}
	return authenticator{tokens: tokens}, token
}

func echoIdentity(w http.ResponseWriter, r *http.Request) {
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	w.Header().Set("X-User", caller.Username)
	w.WriteHeader(http.StatusNoContent)
}

func TestRequire(t *testing.T) {
	a, token := newTestAuth(t)
	h := a.Require(echoIdentity)

	cases := []struct {
		name     string
		mutate   func(*http.Request)
		want     int
		wantUser string
	}{
		{"bearer header", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }, http.StatusNoContent, "carol"},
		{"missing", func(*http.Request) {}, http.StatusUnauthorized, ""},
		{"wrong scheme", func(r *http.Request) { r.Header.Set("Authorization", "Token "+token) }, http.StatusUnauthorized, ""},
		{"bad token", func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, http.StatusUnauthorized, ""},
		// query token 只在 WebSocket 握手时被接受，避免普通接口把 token 暴露在 URL/访问日志里。
		{"query token on plain http", func(r *http.Request) { r.URL.RawQuery = "token=" + token }, http.StatusUnauthorized, ""},
		{"query token on websocket upgrade", func(r *http.Request) {
			r.URL.RawQuery = "token=" + token
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
		}, http.StatusNoContent, "carol"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/x", nil)
			tc.mutate(r)
			w := httptest.NewRecorder()
			h(w, r)
			if w.Code != tc.want || w.Header().Get("X-User") != tc.wantUser {
				t.Fatalf("status=%d user=%q, want %d %q", w.Code, w.Header().Get("X-User"), tc.want, tc.wantUser)
			}
		})
	}
}

// 回归 T-SEC-01：房间 WebSocket 不能再凭 query 里的 userId 冒充他人。
func TestRoomWebSocketRejectsImpersonation(t *testing.T) {
	a, token := newTestAuth(t)
	router := mux.NewRouter()
	RegisterRoomRoutes(router, &RoomHandler{}, a.Require)

	for name, query := range map[string]string{
		"no token":        "userId=9&username=carol",
		"other user's id": "userId=1&username=root&token=" + token,
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/ws/room/abc?"+query, nil)
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
				t.Fatalf("status=%d, want 401/403", w.Code)
			}
		})
	}
}

func TestAnnouncementWritesRequireAdmin(t *testing.T) {
	tokens := auth.NewTokens("test-secret")
	a := authenticator{tokens: tokens}
	router := mux.NewRouter()
	RegisterAnnouncementRoutes(router, NewAnnouncementHandler(nil), a.Require)

	member, _ := tokens.Issue(auth.Identity{UserID: 2, Username: "member"})
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/announcements"},
		{http.MethodPut, "/api/announcements/some-id"},
		{http.MethodDelete, "/api/announcements/some-id"},
		{http.MethodGet, "/api/announcements/stats"},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Authorization", "Bearer "+member)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s by non-admin: status=%d, want 403", tc.method, tc.path, w.Code)
		}
	}
}
