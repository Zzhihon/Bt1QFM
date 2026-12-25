package netease

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"Bt1QFM/model"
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

	c := NewClient(srv.URL, "")
	got, err := c.GetSongURL(t.Context(), "186016")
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

// 只给了试听片段（freeTrialInfo 不为 null）时不当整首返回：原来照样下载、转码并持久化，这首歌之后一直只放约 30 秒。
// freeTrialInfo 为 null 是完整的歌
func TestGetSongURLRejectsTrialClip(t *testing.T) {
	trial := map[string]any{"start": 0, "end": 30000}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		song := map[string]any{"id": r.URL.Query().Get("id"), "url": "http://cdn.example/clip.mp3", "freeTrialInfo": nil}
		if r.URL.Query().Get("id") == "1" {
			song["freeTrialInfo"] = trial
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": []map[string]any{song}})
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "")

	if got, err := c.GetSongURL(t.Context(), "1"); !errors.Is(err, errTrialOnly) {
		t.Fatalf("只有试听片段时应返回 errTrialOnly，实际 %q、%v", got, err)
	}
	if got, err := c.GetSongURL(t.Context(), "2"); err != nil || got != "http://cdn.example/clip.mp3" {
		t.Fatalf("freeTrialInfo 为 null 时应返回地址，实际 %q、%v", got, err)
	}
}

// 房间 /netease 搜歌与 AI 推荐共用的搜歌：上游只请求两次（搜索一次、批量详情一次），不再逐首查封面。
// 详情里有封面就用详情的；详情里没有这首、没有封面，或详情查询失败（HTTP 出错、业务码不是 200），都沿用搜索结果的封面。
func TestSearchSongCardsLooksUpCoversInOneBatch(t *testing.T) {
	var searches, details atomic.Int32
	var searchLimit, detailIDs, detailMode atomic.Value // detailMode: "ok"、"http-error"、"code-400"
	detailMode.Store("ok")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			searches.Add(1)
			searchLimit.Store(r.URL.Query().Get("limit"))
			songs := []map[string]any{
				{"id": 1, "name": "一", "artists": []map[string]any{{"id": 9, "name": "甲"}, {"id": 8, "name": "乙"}}, "album": map[string]any{"name": "专辑一", "picUrl": "search-1"}, "duration": 1000},
				{"id": 2, "name": "二", "artists": []map[string]any{{"id": 9, "name": "甲"}}, "album": map[string]any{"name": "专辑二", "picUrl": "search-2"}, "duration": 2000},
				{"id": 3, "name": "三", "artists": []map[string]any{{"id": 7, "name": "丙"}}, "album": map[string]any{"name": "专辑三", "picUrl": "search-3"}, "duration": 3000},
			}
			if r.URL.Query().Get("keywords") == "没有这首" {
				songs = nil
			}
			json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"songCount": len(songs), "songs": songs}})
		case "/song/detail":
			details.Add(1)
			detailIDs.Store(r.URL.Query().Get("ids"))
			switch detailMode.Load() {
			case "http-error":
				http.Error(w, "upstream down", http.StatusBadGateway)
			case "code-400":
				json.NewEncoder(w).Encode(map[string]any{"code": 400})
			default: // 顺序与请求不同；歌曲 2 没有封面，歌曲 3 不在结果里
				json.NewEncoder(w).Encode(map[string]any{"code": 200, "songs": []map[string]any{
					{"id": 2, "name": "二", "al": map[string]any{"name": "专辑二", "picUrl": ""}},
					{"id": 1, "name": "一", "al": map[string]any{"name": "专辑一", "picUrl": "detail-1"}},
				}})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "")

	cards, err := c.SearchSongCards(t.Context(), "晴天", 3)
	if err != nil {
		t.Fatal(err)
	}
	if searches.Load() != 1 || details.Load() != 1 || searchLimit.Load() != "3" || detailIDs.Load() != "1,2,3" {
		t.Fatalf("上游请求：搜索 %d 次（limit=%v）、详情 %d 次（ids=%v）；应各一次，搜索带 limit=3，详情一次查齐 1,2,3",
			searches.Load(), searchLimit.Load(), details.Load(), detailIDs.Load())
	}
	want := []model.SongCard{
		{ID: "1", Name: "一", Artists: []string{"甲", "乙"}, Album: "专辑一", Duration: 1000, CoverURL: "detail-1", HLSURL: "/streams/netease/1/playlist.m3u8", Source: "netease"},
		{ID: "2", Name: "二", Artists: []string{"甲"}, Album: "专辑二", Duration: 2000, CoverURL: "search-2", HLSURL: "/streams/netease/2/playlist.m3u8", Source: "netease"},
		{ID: "3", Name: "三", Artists: []string{"丙"}, Album: "专辑三", Duration: 3000, CoverURL: "search-3", HLSURL: "/streams/netease/3/playlist.m3u8", Source: "netease"},
	}
	if !reflect.DeepEqual(cards, want) {
		t.Fatalf("歌曲卡片\n got %+v\nwant %+v", cards, want)
	}

	for _, mode := range []string{"http-error", "code-400"} {
		detailMode.Store(mode)
		cards, err := c.SearchSongCards(t.Context(), "晴天", 3)
		if err != nil {
			t.Fatalf("详情查询失败（%s）不应让搜索失败: %v", mode, err)
		}
		if len(cards) != len(want) {
			t.Fatalf("详情查询失败（%s）时仍应返回 %d 张卡片，实际 %d 张", mode, len(want), len(cards))
		}
		for _, card := range cards {
			if card.CoverURL != "search-"+card.ID {
				t.Fatalf("详情查询失败（%s）时歌曲 %s 的封面应沿用搜索结果，实际 %q", mode, card.ID, card.CoverURL)
			}
		}
	}

	before := details.Load()
	cards, err = c.SearchSongCards(t.Context(), "没有这首", 3)
	if err != nil || cards != nil {
		t.Fatalf("没搜到时应返回 nil, nil，实际 %v, %v", cards, err)
	}
	if details.Load() != before {
		t.Fatal("没搜到时不应再查详情")
	}
}
