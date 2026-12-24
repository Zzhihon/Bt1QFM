package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testredis"

	"github.com/gorilla/mux"
)

// PUT /api/playlist 有两种：?shuffle=true 打乱；?trackId=|neteaseId= 加 &position= 把一首歌移到该位置（拖拽排序）。
// 它们要路由到处理函数，而不是落到兜底的静态文件服务；其余 PUT 为 400
func TestPlaylistPutIsRouted(t *testing.T) {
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
	for _, query := range []string{"", "?trackId=1", "?position=0", "?trackId=x&position=0", "?trackId=1&position=-1", "?trackId=1&position=x"} {
		if w := put(query); w.Code != http.StatusBadRequest {
			t.Fatalf("PUT %q 应为 400，实际 %d：%s", query, w.Code, w.Body.String())
		}
	}

	if w := put("?neteaseId=1&position=0"); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("PUT ?neteaseId=1&position=0 应由排序的处理函数应答 200 JSON，实际 %d %q：%s", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	items, err := cache.GetPlaylist(ctx, userID)
	if err != nil || len(items) != 2 || items[0].Title != "b" {
		t.Fatalf("把网易云歌曲 1 移到最前后应为 [b a]，实际 %v（%v）", items, err)
	}
	if w := put("?trackId=9&position=0"); w.Code != http.StatusInternalServerError {
		t.Fatalf("移动不在列表里的歌应失败，实际 %d：%s", w.Code, w.Body.String())
	}
}

// Redis 连不上时，播放列表的接口只回固定文案：错误原文带着 Redis 的地址（生产上是内网地址），
// 原来 8 个处理函数用 fmt.Sprintf("...: %v", err) 把它写进响应。这里测其中只依赖 Redis 的 5 个；
// 其余几处与曲目接口里同样的写法由 archtest 的 TestServerDoesNotEchoErrors 拦住
func TestPlaylistFailureDoesNotLeakTheRedisAddress(t *testing.T) {
	testredis.Unreachable(t, &cache.RedisClient)
	tokens := auth.NewTokens("test-secret")
	token, err := tokens.Issue(auth.Identity{UserID: 7, Username: "dave"})
	if err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	RegisterPlaylistRoutes(router, &APIHandler{}, authenticator{tokens: tokens}.Require)

	for _, req := range []struct{ method, target, body string }{
		{http.MethodGet, "/api/playlist", ""},
		{http.MethodPut, "/api/playlist?shuffle=true", ""},
		{http.MethodPut, "/api/playlist?neteaseId=1&position=0", ""},
		{http.MethodDelete, "/api/playlist?neteaseId=1", ""},
		{http.MethodDelete, "/api/playlist?clear=true", ""},
	} {
		r := httptest.NewRequest(req.method, req.target, strings.NewReader(req.body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if body := w.Body.String(); strings.Contains(body, "127.0.0.1:1") || strings.Contains(body, "dial") {
			t.Errorf("%s %s 的响应带出了 Redis 错误原文：%d %s", req.method, req.target, w.Code, body)
		}
	}
}
