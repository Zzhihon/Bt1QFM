package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"Bt1QFM/core/netease"
)

// coverUpstream 按网易云 API 代理的协议应答 /search 与 /song/dynamic/cover，
// 每次封面请求固定耗时 delay，并记录同时在途的最大请求数。
type coverUpstream struct {
	songs    int
	failID   int64
	delay    time.Duration
	inFlight atomic.Int32
	peak     atomic.Int32
}

func (u *coverUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/search":
		songs := make([]map[string]any, u.songs)
		for i := range songs {
			songs[i] = map[string]any{"id": i + 1, "name": fmt.Sprintf("song-%d", i+1)}
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 200, "result": map[string]any{"songs": songs}})
	case "/song/dynamic/cover":
		n := u.inFlight.Add(1)
		defer u.inFlight.Add(-1)
		for {
			p := u.peak.Load()
			if n <= p || u.peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(u.delay)
		id := r.URL.Query().Get("id")
		if id == fmt.Sprint(u.failID) {
			json.NewEncoder(w).Encode(map[string]any{"code": 404, "message": "no cover"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"videoPlayUrl": "video-" + id}})
	default:
		http.NotFound(w, r)
	}
}

func TestSearchFetchesDynamicCoversConcurrentlyAndKeepsOrder(t *testing.T) {
	const songs = 20
	const delay = 100 * time.Millisecond
	up := &coverUpstream{songs: songs, failID: 7, delay: delay}
	srv := httptest.NewServer(up)
	defer srv.Close()

	h := newNeteaseHandler(netease.NewClient(srv.URL, ""))
	rec := httptest.NewRecorder()
	start := time.Now()
	h.search(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/netease/search?q=x&limit=%d", songs), nil))
	elapsed := time.Since(start)

	var resp searchResponse
	if err := json.NewDecoder(strings.NewReader(rec.Body.String())).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v (body=%q)", err, rec.Body.String())
	}
	if !resp.Success || len(resp.Data) != songs {
		t.Fatalf("success=%v len=%d, want success with %d items", resp.Success, len(resp.Data), songs)
	}
	for i, item := range resp.Data {
		wantID := int64(i + 1)
		if item.ID != wantID {
			t.Fatalf("item %d has id %d: result order changed", i, item.ID)
		}
		want := fmt.Sprintf("video-%d", wantID)
		if wantID == up.failID {
			want = ""
		}
		if item.VideoURL != want {
			t.Errorf("item %d videoUrl = %q, want %q", wantID, item.VideoURL, want)
		}
	}

	if peak := up.peak.Load(); peak < 2 || peak > dynamicCoverConcurrency {
		t.Errorf("peak in-flight cover requests = %d, want 2..%d", peak, dynamicCoverConcurrency)
	}
	// 串行需要 songs*delay = 2s；上限 8 并发时约 3 轮 = 300ms。
	if serial := songs * delay; elapsed >= serial/2 {
		t.Errorf("search took %v, serial fetch would take %v: covers are not fetched concurrently", elapsed, serial)
	}
}

// fakeNetease 按路径返回固定 JSON，并记录每个路径收到的 Cookie 请求头与查询串
type fakeNetease struct {
	bodies  map[string]string
	mu      sync.Mutex
	cookies map[string]string
	queries map[string]string
}

func newFakeNetease(t *testing.T, bodies map[string]string) (*fakeNetease, *netease.Client) {
	t.Helper()
	f := &fakeNetease{bodies: bodies, cookies: map[string]string{}, queries: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.cookies[r.URL.Path] = r.Header.Get("Cookie")
		f.queries[r.URL.Path] = r.URL.RawQuery
		f.mu.Unlock()
		body, ok := f.bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return f, netease.NewClient(srv.URL, "MUSIC_U=site-account")
}

func (f *fakeNetease) cookie(path string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cookies[path]
	return c, ok
}

func serve(handler http.HandlerFunc, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%v（status=%d body=%q）", err, rec.Code, rec.Body.String())
	}
	return body
}

// 按任意 uid、昵称或歌单 id 查询的接口不能带站点账号的 cookie：带上后任何人都能借它看到该账号的私密歌单。
// 取播放地址必须带（会员音质），并声明 PC 客户端。
func TestNeteaseRequestsUseTheRightIdentity(t *testing.T) {
	f, client := newFakeNetease(t, map[string]string{
		"/search":             `{"code":200,"result":{"songs":[{"id":1,"name":"a"}]}}`,
		"/song/dynamic/cover": `{"code":200,"data":{"videoPlayUrl":""}}`,
		"/song/detail":        `{"code":200,"songs":[{"id":1,"name":"a"}]}`,
		"/song/url/v1":        `{"code":200,"data":[{"id":1,"url":"http://cdn.example/1.flac"}]}`,
		"/lyric/new":          `{"code":200,"lrc":{"version":1,"lyric":"[00:00.00]a"}}`,
		"/user/playlist":      `{"code":200,"playlist":[]}`,
		"/get/userids":        `{"code":200,"nicknames":{"x":1}}`,
		"/playlist/detail":    `{"code":200,"playlist":{"id":9}}`,
		"/playlist/track/all": `{"code":200,"songs":[]}`,
	})
	h := newNeteaseHandler(client)
	for _, target := range []struct {
		handler http.HandlerFunc
		url     string
	}{
		{h.search, "/api/netease/search?q=a"},
		{h.songDetail, "/api/netease/song/detail?ids=1"},
		{h.lyric, "/api/netease/lyric/new?id=1"},
		{h.userPlaylists, "/api/netease/user/playlist?uid=1"},
		{h.userIDs, "/api/netease/get/userids?nicknames=x"},
		{h.playlistDetail, "/api/netease/playlist/detail?id=9"},
	} {
		if rec := serve(target.handler, target.url); rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d body=%q", target.url, rec.Code, rec.Body.String())
		}
	}
	if _, err := client.GetSongURL("1"); err != nil {
		t.Fatalf("GetSongURL: %v", err)
	}

	for _, path := range []string{"/user/playlist", "/get/userids", "/playlist/detail", "/playlist/track/all", "/lyric/new"} {
		if c, ok := f.cookie(path); !ok || c != "" {
			t.Errorf("%s: requested=%v Cookie=%q, want an anonymous request", path, ok, c)
		}
	}
	for _, path := range []string{"/search", "/song/dynamic/cover", "/song/detail", "/song/url/v1"} {
		if c, ok := f.cookie(path); !ok || !strings.Contains(c, "MUSIC_U=site-account") {
			t.Errorf("%s: requested=%v Cookie=%q, want the site account cookie", path, ok, c)
		}
	}
	if c, _ := f.cookie("/song/url/v1"); !strings.Contains(c, "os=pc") {
		t.Errorf("/song/url/v1 Cookie=%q, want os=pc", c)
	}
}

// 歌单详情：信息取自 /playlist/detail（其中的 tracks 只是一部分），歌曲取自 /playlist/track/all；
// 只转发约定的字段，代理没给的字段为 null。
func TestPlaylistDetailReturnsAllTracks(t *testing.T) {
	_, client := newFakeNetease(t, map[string]string{
		"/playlist/detail": `{"code":200,"playlist":{"id":9,"name":"深夜","coverImgUrl":"http://p/9.jpg","trackCount":3,
			"creator":{"nickname":"bt"},"subscribers":[{"userId":1}],"tracks":[{"id":1}]}}`,
		"/playlist/track/all": `{"code":200,"songs":[{"id":1,"name":"a"},{"id":2,"name":"b"},{"id":3,"name":"c"}]}`,
	})
	rec := serve(newNeteaseHandler(client).playlistDetail, "/api/netease/playlist/detail?id=9")
	body := decodeJSON(t, rec)
	playlist := body["data"].(map[string]any)["playlist"].(map[string]any)

	if body["success"] != true || playlist["name"] != "深夜" || playlist["id"] != 9.0 {
		t.Fatalf("body = %v", body)
	}
	if tracks := playlist["tracks"].([]any); len(tracks) != 3 || tracks[2].(map[string]any)["name"] != "c" {
		t.Fatalf("tracks = %v, want the 3 songs from /playlist/track/all", tracks)
	}
	if v, ok := playlist["description"]; !ok || v != nil {
		t.Errorf("description = %v (present=%v), want null", v, ok)
	}
	if _, ok := playlist["subscribers"]; ok {
		t.Errorf("subscribers is forwarded, want only the agreed fields")
	}
	if creator := playlist["creator"].(map[string]any); creator["nickname"] != "bt" {
		t.Errorf("creator = %v", creator)
	}
}

func TestPlaylistDetailFailsWithoutPlaylistInfo(t *testing.T) {
	_, client := newFakeNetease(t, map[string]string{
		"/playlist/detail":    `{"code":404,"msg":"歌单不存在"}`,
		"/playlist/track/all": `{"code":200,"songs":[]}`,
	})
	if rec := serve(newNeteaseHandler(client).playlistDetail, "/api/netease/playlist/detail?id=9"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

// 歌曲列表的形状不对（不是数组）时按空歌单返回，与原来一致
func TestPlaylistDetailToleratesOddTrackShapes(t *testing.T) {
	_, client := newFakeNetease(t, map[string]string{
		"/playlist/detail":    `{"code":200,"playlist":{"id":9,"tracks":{"unexpected":true}}}`,
		"/playlist/track/all": `{"code":200,"songs":{"unexpected":true}}`,
	})
	rec := serve(newNeteaseHandler(client).playlistDetail, "/api/netease/playlist/detail?id=9")
	body := decodeJSON(t, rec)
	playlist := body["data"].(map[string]any)["playlist"].(map[string]any)
	if rec.Code != http.StatusOK || !reflect.DeepEqual(playlist["tracks"], []any{}) {
		t.Fatalf("status=%d tracks=%v, want 200 with empty tracks", rec.Code, playlist["tracks"])
	}
}

// 用户歌单与昵称查询把代理的响应体原样放进 data，前端按代理的字段读取
func TestUserQueriesForwardTheUpstreamBody(t *testing.T) {
	const playlists = `{"code":200,"more":false,"playlist":[{"id":1,"name":"我喜欢的音乐","trackCount":1200}]}`
	_, client := newFakeNetease(t, map[string]string{"/user/playlist": playlists})
	body := decodeJSON(t, serve(newNeteaseHandler(client).userPlaylists, "/api/netease/user/playlist?uid=1"))

	var want any
	json.Unmarshal([]byte(playlists), &want)
	if body["success"] != true || !reflect.DeepEqual(body["data"], want) {
		t.Fatalf("body = %v, want success with data %v", body, want)
	}
}

func TestSongDetailContract(t *testing.T) {
	_, client := newFakeNetease(t, map[string]string{
		"/song/detail": `{"code":200,"songs":[{"id":186016,"name":"晴天","ar":[{"id":6452,"name":"周杰伦"}],"al":{"id":1,"name":"叶惠美","picUrl":"http://p/1.jpg"},"dt":269000}]}`,
	})
	body := decodeJSON(t, serve(newNeteaseHandler(client).songDetail, "/api/netease/song/detail?ids=186016"))
	data := body["data"].(map[string]any)
	if body["success"] != true || data["name"] != "晴天" || data["dt"] != 269000.0 || data["coverUrl"] != "http://p/1.jpg" {
		t.Fatalf("body = %v", body)
	}
	if al := data["al"].(map[string]any); al["picUrl"] != "http://p/1.jpg" {
		t.Fatalf("al = %v", al)
	}

	_, empty := newFakeNetease(t, map[string]string{"/song/detail": `{"code":200,"songs":[]}`})
	rec := serve(newNeteaseHandler(empty).songDetail, "/api/netease/song/detail?ids=1")
	if body := decodeJSON(t, rec); rec.Code != http.StatusOK || body["success"] != false || body["data"] != nil {
		t.Fatalf("not found: status=%d body=%v, want 200 {success:false,data:null}", rec.Code, body)
	}

	down := netease.NewClient("http://127.0.0.1:1", "")
	if rec := serve(newNeteaseHandler(down).songDetail, "/api/netease/song/detail?ids=1"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("upstream down: status = %d, want 500", rec.Code)
	}
}

// 批量详情：一次上游请求带上全部 ID，data 是数组（每首带 coverUrl），查不到的歌不在其中
func TestSongDetailsContract(t *testing.T) {
	fake, client := newFakeNetease(t, map[string]string{
		"/song/detail": `{"code":200,"songs":[{"id":1,"name":"a","al":{"picUrl":"http://p/1.jpg"}},{"id":3,"name":"c","al":{"picUrl":"http://p/3.jpg"}}]}`,
	})
	h := newNeteaseHandler(client)
	body := decodeJSON(t, serve(h.songDetails, "/api/netease/song/details?ids=1,2,3"))
	data, ok := body["data"].([]any)
	if body["success"] != true || !ok || len(data) != 2 {
		t.Fatalf("body = %v", body)
	}
	if first := data[0].(map[string]any); first["name"] != "a" || first["coverUrl"] != "http://p/1.jpg" {
		t.Fatalf("data[0] = %v", first)
	}
	fake.mu.Lock()
	query := fake.queries["/song/detail"]
	fake.mu.Unlock()
	if query != "ids=1%2C2%2C3" {
		t.Fatalf("upstream query = %q, want all ids in one request", query)
	}
	if c, _ := fake.cookie("/song/detail"); !strings.Contains(c, "MUSIC_U=site-account") {
		t.Fatalf("song/detail Cookie=%q, want the site account cookie", c)
	}

	_, empty := newFakeNetease(t, map[string]string{"/song/detail": `{"code":200,"songs":[]}`})
	if body := decodeJSON(t, serve(newNeteaseHandler(empty).songDetails, "/api/netease/song/details?ids=9")); body["success"] != true || len(body["data"].([]any)) != 0 {
		t.Fatalf("none found: body = %v, want success with an empty array", body)
	}

	_, refused := newFakeNetease(t, map[string]string{"/song/detail": `{"code":-460,"msg":"Cheating"}`})
	if rec := serve(newNeteaseHandler(refused).songDetails, "/api/netease/song/details?ids=1"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("upstream refused: status = %d, want 500", rec.Code)
	}

	tooMany := strings.TrimSuffix(strings.Repeat("1,", maxSongDetailIDs+1), ",")
	for _, ids := range []string{"", "1,abc", "1,,2", "0", "-1", tooMany} {
		if rec := serve(h.songDetails, "/api/netease/song/details?ids="+ids); rec.Code != http.StatusBadRequest {
			t.Errorf("ids=%.20q: status = %d, want 400", ids, rec.Code)
		}
	}
}

// 歌词失败时仍返回网易云的歌词结构（code 500、歌词为空），前端按无歌词显示
func TestLyricFailureKeepsTheLyricShape(t *testing.T) {
	_, client := newFakeNetease(t, map[string]string{"/lyric/new": `{"code":-460,"msg":"Cheating"}`})
	rec := serve(newNeteaseHandler(client).lyric, "/api/netease/lyric/new?id=1")
	body := decodeJSON(t, rec)
	if rec.Code != http.StatusInternalServerError || body["code"] != 500.0 {
		t.Fatalf("status=%d body=%v", rec.Code, body)
	}
	if lrc := body["lrc"].(map[string]any); lrc["lyric"] != "" {
		t.Fatalf("lrc = %v, want empty lyric", lrc)
	}
	if rec := serve(newNeteaseHandler(client).lyric, "/api/netease/lyric/new?id=abc"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid id: status = %d, want 400", rec.Code)
	}
}
