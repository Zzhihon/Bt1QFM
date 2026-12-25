package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// fakeUserPlaylists 按 limit、offset 分页应答 /user/playlist，共 total 个歌单；withMore 为 false 时响应里不带 more
func fakeUserPlaylists(t *testing.T, total int, withMore bool) (*Client, *[]string) {
	t.Helper()
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if limit == 0 {
			limit = 30 // 上游的默认值
		}
		page := []map[string]any{}
		for id := offset + 1; id <= min(offset+limit, total); id++ {
			page = append(page, map[string]any{"id": id, "name": fmt.Sprintf("歌单 %d", id)})
		}
		reply := map[string]any{"code": 200, "version": "1", "playlist": page}
		if withMore {
			reply["more"] = offset+limit < total
		}
		json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, ""), &queries
}

// 歌单超过一页（上游默认 30 个）时逐页取完、按顺序拼起来；其余字段照第一页，more 改为 false。
// 响应里不带 more 的代理按“这一页取满就再取一页”判断。原来只取第一页，第 30 个以后的歌单看不到
func TestUserPlaylistsFetchesEveryPage(t *testing.T) {
	for _, withMore := range []bool{true, false} {
		c, queries := fakeUserPlaylists(t, 65, withMore)
		raw, err := c.UserPlaylists(t.Context(), "42")
		if err != nil {
			t.Fatalf("withMore=%v: UserPlaylists: %v", withMore, err)
		}
		var got struct {
			Code     int              `json:"code"`
			Version  string           `json:"version"`
			More     *bool            `json:"more"`
			Playlist []map[string]any `json:"playlist"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Playlist) != 65 || got.Playlist[0]["id"] != 1.0 || got.Playlist[64]["id"] != 65.0 {
			t.Fatalf("withMore=%v: 应按顺序拿到全部 65 个歌单，实际 %d 个（查询 %q）", withMore, len(got.Playlist), *queries)
		}
		if got.Code != 200 || got.Version != "1" || (withMore && (got.More == nil || *got.More)) || (!withMore && got.More != nil) {
			t.Fatalf("withMore=%v: 其余字段应照第一页、more 为 false，实际 %+v", withMore, got)
		}
		if len(*queries) != 3 {
			t.Fatalf("withMore=%v: 65 个歌单应请求 3 页，实际 %q", withMore, *queries)
		}
	}
}

// ctx 结束（浏览器断开）时停止翻页并返回错误。原来请求不带 ctx，一直说还有的用户照样请求满 30 页
func TestUserPlaylistsStopsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var pages atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pages.Add(1) == 2 {
			cancel() // 取第二页时浏览器断开
			select {
			case <-r.Context().Done(): // 客户端放弃了这次请求，断开了连接
				return
			case <-time.After(5 * time.Second): // 不理会 ctx 的客户端：照常应答，看它会不会接着翻页
			}
		}
		page := make([]map[string]any, userPlaylistPageSize)
		for i := range page {
			page[i] = map[string]any{"id": i + 1}
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 200, "more": true, "playlist": page})
	}))
	t.Cleanup(srv.Close)

	_, err := NewClient(srv.URL, "").UserPlaylists(ctx, "42")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("断开后应返回 context.Canceled，实际 %v", err)
	}
	if n := pages.Load(); n != 2 {
		t.Fatalf("断开后不应再翻页：请求了 %d 页", n)
	}
}

// 没有歌单的用户照样得到空数组（前端据此显示空列表，而不是“获取歌单失败”）
func TestUserPlaylistsWithoutAnyKeepsEmptyList(t *testing.T) {
	c, _ := fakeUserPlaylists(t, 0, true)
	raw, err := c.UserPlaylists(t.Context(), "42")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil || string(got["playlist"]) != "[]" {
		t.Fatalf("应得到空的 playlist 数组，实际 %s（%v）", raw, err)
	}
}
