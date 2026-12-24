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

// 存在的封面按存储的图片类型返回，不许浏览器另行猜测类型，可以长期缓存（封面每次上传一个新名字）
func TestStaticCoverIsServedWithStoredImageType(t *testing.T) {
	cfg := testminio.Use(t)
	path := uploadCover(t, NewAPIHandler(nil, nil, nil, nil, cfg), pngImage("png bytes"))

	rec := getStatic(NewStaticHandler(cfg), path)
	if rec.Code != http.StatusOK || rec.Body.String() != string(pngImage("png bytes")) {
		t.Fatalf("应回 200 与封面内容，实际 %d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type 应为 image/png，实际 %q", ct)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("应带 X-Content-Type-Options: nosniff，实际 %q", nosniff)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000" {
		t.Fatalf("封面应长期缓存，实际 %q", cc)
	}
}

// 存储里已有的、按客户端自填类型记下的 SVG 封面（按内容判断之前上传的）按 application/octet-stream 返回，浏览器不会渲染、不会执行其中的脚本
func TestStaticNeverServesStoredSVGAsSVG(t *testing.T) {
	cfg := testminio.Use(t)
	testminio.Put(t, "covers/old.png", svgWithScript, "image/svg+xml")

	rec := getStatic(NewStaticHandler(cfg), "/static/covers/old.png")
	if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("存储的 image/svg+xml 应按 application/octet-stream 返回，实际 %q", ct)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("应带 X-Content-Type-Options: nosniff，实际 %q", nosniff)
	}
}

// /static 只提供封面：桶里的流分片、音频原文件即使存在也回 404，拼上 .. 也绕不过去。
// 原来按路径照样返回，私有曲目不用登录就能经 /static/streams/<id>/ 下载
func TestStaticServesOnlyCovers(t *testing.T) {
	cfg := testminio.Use(t)
	testminio.Put(t, "streams/7/playlist.m3u8", []byte("#EXTM3U\n"), "application/vnd.apple.mpegurl")
	testminio.Put(t, "audio/private.mp3", []byte("ID3 private"), "audio/mpeg")
	h := NewStaticHandler(cfg)

	for _, path := range []string{"/static/streams/7/playlist.m3u8", "/static/audio/private.mp3", "/static/covers/../streams/7/playlist.m3u8"} {
		if rec := getStatic(h, path); rec.Code != http.StatusNotFound {
			t.Fatalf("%s 不是封面，应回 404，实际 %d %q", path, rec.Code, rec.Body)
		}
	}
}
