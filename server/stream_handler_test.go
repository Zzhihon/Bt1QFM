package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/internal/testffmpeg"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"
)

// 流 HTTP 接口的契约：前端（hls.js 与 playTrack 的 HEAD 探测）依赖这里的状态码、Content-Type 与缓存头。
//
// 只用真实 ffmpeg；MinIO 不初始化（流水线照常转码，分片从临时目录读取，只是不持久化），
// Redis 指向不可达地址（缓存失败只记日志）。

type streamTestEnv struct {
	server    *httptest.Server
	processor *audio.StreamProcessor
	staticDir string
	ffmpeg    string
}

func newStreamTestEnv(t *testing.T, songURL audio.SongURLProvider) *streamTestEnv {
	return newStreamTestEnvWaiting(t, songURL, defaultPlaylistWait)
}

// newStreamTestEnvWaiting 同 newStreamTestEnv，播放列表请求至多等 playlistWait
func newStreamTestEnvWaiting(t *testing.T, songURL audio.SongURLProvider, playlistWait time.Duration) *streamTestEnv {
	t.Helper()
	ffmpegPath := testffmpeg.Require(t)
	testredis.Unreachable(t, &cache.RedisClient)
	cfg := &config.Config{FFmpegPath: ffmpegPath, StaticDir: t.TempDir()}
	processor := audio.NewStreamProcessor(cfg, songURL)
	handler := NewStreamHandler(processor)
	handler.playlistWait = playlistWait
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &streamTestEnv{server: srv, processor: processor, staticDir: cfg.StaticDir, ffmpeg: ffmpegPath}
}

// waitIdle 等这路流的处理结束，免得它在临时目录被清理之后还在写
func (e *streamTestEnv) waitIdle(t *testing.T, key model.StreamKey) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for e.processor.IsProcessing(key) {
		if time.Now().After(deadline) {
			t.Fatalf("%s 的处理 10 秒内没有结束", key.Dir())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *streamTestEnv) get(t *testing.T, path string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Get(e.server.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func uniqueID(prefix string) string {
	return fmt.Sprintf("%s%d", prefix, time.Now().UnixNano())
}

// 流 ID 与文件名会被拼进本地路径：试图跳出流目录的请求被拒绝，不依赖路由层的路径清理。
func TestStreamPathTraversalIsRejected(t *testing.T) {
	env := newStreamTestEnv(t, nil)
	secret := filepath.Join(env.staticDir, "transcode", "secret.txt") // 紧挨着本地分片目录
	if err := os.MkdirAll(filepath.Dir(secret), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("do-not-serve"), 0644); err != nil {
		t.Fatal(err)
	}

	// 原始路径直接发出：Go 的 HTTP 客户端不会清理 ".."
	resp, body := env.get(t, "/streams/../secret.txt")
	if resp.StatusCode != http.StatusBadRequest || strings.Contains(string(body), "do-not-serve") {
		t.Fatalf("GET /streams/../secret.txt = %d %q，want 400 且不泄露文件", resp.StatusCode, body)
	}
}

// 流文件按扩展名给 Content-Type，允许跨域。分片长期缓存；播放列表每次重新获取：
// 这里读到的是本地临时目录里的播放列表，转码中途失败时留下的也是这样一份（没有结尾），
// 原来按一年缓存，浏览器之后不再请求它，临时目录清理后的重新处理触发不了
func TestStoredStreamFileHeaders(t *testing.T) {
	env := newStreamTestEnv(t, nil)
	id := uniqueID("7")
	dir := filepath.Join(env.staticDir, "transcode", filepath.FromSlash(model.StreamKey{ID: id}.Dir())) // 本地分片目录，StreamGet 先读这里
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	files := map[string]struct{ contentType, cacheControl string }{
		"playlist.m3u8":  {"application/vnd.apple.mpegurl", "no-cache, no-store, must-revalidate"},
		"segment_000.ts": {"video/MP2T", "public, max-age=31536000"},
	}
	for name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("content of "+name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	for name, want := range files {
		resp, body := env.get(t, "/streams/"+id+"/"+name)
		if resp.StatusCode != http.StatusOK || string(body) != "content of "+name {
			t.Fatalf("GET %s = %d %q", name, resp.StatusCode, body)
		}
		for header, want := range map[string]string{
			"Content-Type":                want.contentType,
			"Access-Control-Allow-Origin": "*",
			"Cache-Control":               want.cacheControl,
		} {
			if got := resp.Header.Get(header); got != want {
				t.Errorf("GET %s %s = %q, want %q", name, header, got, want)
			}
		}
	}
}

// 本地上传的歌曲没有可重新拉取的上游：流不存在就是 404，不触发处理。
func TestMissingLocalStreamIsNotFound(t *testing.T) {
	env := newStreamTestEnv(t, func(context.Context, string) (string, error) {
		t.Error("本地流不应向网易云要播放地址")
		return "", errors.New("unexpected")
	})
	if resp, _ := env.get(t, "/streams/"+uniqueID("8")+"/playlist.m3u8"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

// 网易云歌曲第一次被请求时按需下载转码：同时到达的请求共用一次处理，都拿到可播放的播放列表，分片随即可取。
func TestNeteaseStreamIsProcessedOnDemandOnce(t *testing.T) {
	var downloads atomic.Int32
	var audioFile string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		http.ServeFile(w, r, audioFile)
	}))
	defer upstream.Close()

	env := newStreamTestEnv(t, func(context.Context, string) (string, error) { return upstream.URL + "/song.wav", nil })
	audioFile = testffmpeg.SineWave(t, env.ffmpeg, 12, ".wav")
	id := uniqueID("9")
	t.Cleanup(func() { audio.GetProgressiveHLSManager().RemoveState(model.StreamKey{ID: id, Netease: true}) })

	const concurrent = 3
	var wg sync.WaitGroup
	results := make([]string, concurrent)
	for i := range concurrent {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(env.server.URL + "/streams/netease/" + id + "/playlist.m3u8")
			if err != nil {
				results[i] = err.Error()
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			results[i] = fmt.Sprintf("%d %s %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}()
	}
	wg.Wait()

	for i, r := range results {
		if !strings.HasPrefix(r, "200 application/vnd.apple.mpegurl #EXTM3U") || !strings.Contains(r, "segment_000.ts") {
			t.Fatalf("第 %d 个请求：%.200s", i, r)
		}
	}
	if n := downloads.Load(); n != 1 {
		t.Fatalf("上游下载 %d 次，want 1", n)
	}

	resp, body := env.get(t, "/streams/netease/"+id+"/segment_000.ts")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "video/MP2T" || len(body) == 0 || body[0] != 0x47 {
		t.Fatalf("GET segment_000.ts = %d %q，%d 字节（want 200 video/MP2T，以 TS 同步字节 0x47 开头）", resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
	}
}

// 拿不到上游播放地址时，处理立即结束，请求随即 404（不等满渐进式等待）。
func TestNeteaseStreamFailsFastWhenUpstreamUnavailable(t *testing.T) {
	env := newStreamTestEnv(t, func(context.Context, string) (string, error) { return "", errors.New("版权限制") })
	id := uniqueID("10")
	t.Cleanup(func() { audio.GetProgressiveHLSManager().RemoveState(model.StreamKey{ID: id, Netease: true}) })

	start := time.Now()
	resp, _ := env.get(t, "/streams/netease/"+id+"/playlist.m3u8")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("耗时 %v：处理失败后应立即返回", elapsed)
	}
}

// 等满 playlistWait 仍不能开播（这里上游下载一直卡着）时回 503 并带 Retry-After，前端的 HEAD 探测据此判定失败并可重试。
// 原来等 15 秒后回 202 加一段文字：探测把 2xx 当成功，hls.js 随后拿到的不是 M3U8。
func TestPlaylistOfStreamNotYetPlayableIsUnavailable(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		http.Error(w, "gone", http.StatusInternalServerError)
	}))
	defer upstream.Close()
	releaseUpstream := sync.OnceFunc(func() { close(release) })
	defer releaseUpstream() // 先于 upstream.Close 执行，否则 Close 会一直等这个卡住的请求

	env := newStreamTestEnvWaiting(t, func(context.Context, string) (string, error) { return upstream.URL + "/song.wav", nil }, 300*time.Millisecond)
	id := uniqueID("11")
	key := model.StreamKey{ID: id, Netease: true}
	t.Cleanup(func() { audio.GetProgressiveHLSManager().RemoveState(key) })

	for _, attempt := range []string{"触发处理的请求", "处理进行中的请求"} {
		start := time.Now()
		resp, body := env.get(t, "/streams/netease/"+id+"/playlist.m3u8")
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
			t.Fatalf("%s：%d Retry-After=%q %q，want 503 且带 Retry-After", attempt, resp.StatusCode, resp.Header.Get("Retry-After"), body)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("%s：耗时 %v，应在 playlistWait（300ms）后返回", attempt, elapsed)
		}
	}

	releaseUpstream()
	env.waitIdle(t, key)
}
