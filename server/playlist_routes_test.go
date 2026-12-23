package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testredis"

	"github.com/gorilla/mux"
)

// 播放器的"打乱"发 PUT /api/playlist?shuffle=true：它要路由到处理函数，而不是落到兜底的静态文件服务
func TestPlaylistShuffleIsRouted(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	tokens := auth.NewTokens("test-secret")
	userID := time.Now().UnixNano()
	token, err := tokens.Issue(auth.Identity{UserID: userID, Username: "dave"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cache.RedisClient.Del(ctx, cache.GetPlaylistKey(userID)) })
	for _, item := range []cache.PlaylistItem{{TrackID: 1, Title: "a"}, {NeteaseID: 1, Title: "b"}} {
		if err := cache.AddTrackToPlaylist(ctx, userID, item); err != nil {
			t.Fatal(err)
		}
	}

	// 与 server.go 一样，最后是兜底的 PathPrefix("/")
	router := mux.NewRouter()
	RegisterPlaylistRoutes(router, &APIHandler{}, authenticator{tokens: tokens}.Require)
	router.PathPrefix("/").Handler(http.NotFoundHandler())

	put := func(query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "/api/playlist"+query, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}

	if w := put("?shuffle=true"); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("PUT ?shuffle=true 应由打乱的处理函数应答 200 JSON，实际 %d %q：%s", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	if w := put(""); w.Code != http.StatusBadRequest {
		t.Fatalf("不带 shuffle=true 的 PUT 应为 400，实际 %d：%s", w.Code, w.Body.String())
	}
	items, err := cache.GetPlaylist(ctx, userID)
	if err != nil || len(items) != 2 {
		t.Fatalf("打乱后应仍是两首歌，实际 %v（%v）", items, err)
	}
}
