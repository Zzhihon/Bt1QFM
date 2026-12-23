package netease

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

	h := NewNeteaseHandler(srv.URL, nil)
	rec := httptest.NewRecorder()
	start := time.Now()
	h.HandleSearch(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/netease/search?q=x&limit=%d", songs), nil))
	elapsed := time.Since(start)

	var resp SearchResponse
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
