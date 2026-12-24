package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"Bt1QFM/internal/testminio"
)

func getStatic(h *StaticHandler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// 不存在的对象回 404，而且不带一年的缓存：MinIO 的 GetObject 不发请求，对象不存在要到第一次读才知道，
// 原来照样回 200、空内容，还让浏览器把这个空响应缓存一年
func TestStaticMissingObjectIsNotFoundAndNotCached(t *testing.T) {
	h := NewStaticHandler(testminio.Use(t))

	rec := getStatic(h, "/static/covers/missing.png")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在的对象应回 404，实际 %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "" {
		t.Fatalf("404 不应带缓存头，实际 %q", cc)
	}
}

// 存在的对象按上传时记下的 Content-Type 返回（原来封面一律 image/jpeg），可以长期缓存（封面每次上传一个新名字）
func TestStaticObjectIsServedWithStoredContentType(t *testing.T) {
	cfg := testminio.Use(t)
	path := uploadCover(t, NewAPIHandler(nil, nil, nil, nil, cfg), "e2e", "e2e", []byte("png bytes"))

	rec := getStatic(NewStaticHandler(cfg), path)
	if rec.Code != http.StatusOK || rec.Body.String() != "png bytes" {
		t.Fatalf("应回 200 与封面内容，实际 %d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type 应为上传时的 image/png，实际 %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000" {
		t.Fatalf("封面应长期缓存，实际 %q", cc)
	}
}
