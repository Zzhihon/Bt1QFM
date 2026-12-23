package netease

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// GetSongURL 在播放关键路径上（StreamProcessor 下载前调用）：只能发一次上游请求，
// 不能顺带请求歌曲详情或写库——进程没有数据库时（CLI）也必须能用。
func TestGetSongURLIsASingleSideEffectFreeLookup(t *testing.T) {
	var urlCalls, otherCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/song/url/v1":
			urlCalls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{{"id": 186016, "url": "http://cdn.example/186016.flac"}}})
		case "/song/detail":
			otherCalls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": []map[string]any{{"id": 186016, "name": "晴天"}}})
		default:
			otherCalls.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient()
	c.SetBaseURL(srv.URL)
	got, err := c.GetSongURL("186016")
	if err != nil {
		t.Fatalf("GetSongURL: %v", err)
	}
	if got != "http://cdn.example/186016.flac" {
		t.Fatalf("GetSongURL = %q", got)
	}
	if urlCalls.Load() != 1 || otherCalls.Load() != 0 {
		t.Fatalf("上游请求：url %d 次、其他 %d 次；应只请求一次 /song/url/v1", urlCalls.Load(), otherCalls.Load())
	}
}

// 列宽按字符计（utf8mb4 VARCHAR(255)）：按字节截断会切开中文，写库时 MySQL 报 "Incorrect string value"。
func TestTruncateCharsKeepsValidUTF8(t *testing.T) {
	long := strings.Repeat("晴", 300)
	got := truncateChars(long)
	if !utf8.ValidString(got) {
		t.Fatal("截断结果不是合法 UTF-8")
	}
	if n := utf8.RuneCountInString(got); n != maxColumnChars {
		t.Fatalf("截断后 %d 个字符，应为列宽 %d", n, maxColumnChars)
	}
	if short := strings.Repeat("晴", maxColumnChars); truncateChars(short) != short {
		t.Fatal("未超出列宽的字符串不应被截断（255 个汉字超过 255 字节但没超过 255 个字符）")
	}
}
