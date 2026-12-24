package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"Bt1QFM/core/auth"
	"Bt1QFM/core/room"
	"Bt1QFM/internal/testrepo"
	"Bt1QFM/model"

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
// carol 是房间成员，403 只可能来自身份不一致，而不是成员校验。
func TestRoomWebSocketRejectsImpersonation(t *testing.T) {
	a, token := newTestAuth(t)
	router := mux.NewRouter()
	repo := testrepo.NewRooms()
	repo.AddMember(context.Background(), &model.RoomMember{RoomID: "abc", UserID: 9, Mode: model.RoomModeChat})
	RegisterRoomRoutes(router, NewRoomHandler(room.NewRoomManager(repo, nil, nil, nil, nil)), a.Require)

	for _, tc := range []struct {
		name, query string
		want        int
		wantBody    string
	}{
		{"no token", "userId=9&username=carol", http.StatusUnauthorized, "Authorization header is required"},
		{"other user's id", "userId=1&username=root&token=" + token, http.StatusForbidden, "用户身份与登录态不一致"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/ws/room/abc?"+tc.query, nil)
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("status=%d body=%q, want %d %q", w.Code, w.Body.String(), tc.want, tc.wantBody)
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
