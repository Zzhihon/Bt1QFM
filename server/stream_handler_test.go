package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

// 流 HTTP 接口的契约：前端（hls.js 与 playTrack 的 HEAD 探测）依赖这里的状态码、Content-Type 与缓存头。
//
// 只用真实 ffmpeg；MinIO 不初始化（流水线照常转码，分片从临时目录读取，只是不持久化），
// Redis 指向不可达地址（缓存失败只记日志）。下面三个辅助函数与 core/audio 测试里的同名函数相同：
// 测试辅助无法跨包共享——放进非测试代码会被 make go-dead 判为不可达。

func requireFFmpeg(t *testing.T) string {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("CI 中缺少 %s：流接口测试会被悄悄关掉", bin)
			}
			t.Skipf("未安装 %s", bin)
		}
	}
	path, _ := exec.LookPath("ffmpeg")
	return path
}

func useUnreachableRedis(t *testing.T) {
	t.Helper()
	prev := cache.RedisClient
	cache.RedisClient = redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() {
		cache.RedisClient.Close()
		cache.RedisClient = prev
	})
}

func sineWave(t *testing.T, ffmpegPath string, seconds int) string {
	t.Helper()
	input := filepath.Join(t.TempDir(), "sine.wav")
	src := fmt.Sprintf("sine=frequency=440:duration=%d", seconds)
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-f", "lavfi", "-i", src, "-ac", "2", input).CombinedOutput(); err != nil {
		t.Fatalf("生成测试音频失败: %v\n%s", err, out)
	}
	return input
}

type streamTestEnv struct {
	server    *httptest.Server
	staticDir string
	ffmpeg    string
}

func newStreamTestEnv(t *testing.T, songURL audio.SongURLProvider) *streamTestEnv {
	t.Helper()
	ffmpegPath := requireFFmpeg(t)
	useUnreachableRedis(t)
	cfg := &config.Config{FFmpegPath: ffmpegPath, StaticDir: t.TempDir()}
	srv := httptest.NewServer(NewStreamHandler(audio.NewStreamProcessor(cfg, songURL)))
	t.Cleanup(srv.Close)
	return &streamTestEnv{server: srv, staticDir: cfg.StaticDir, ffmpeg: ffmpegPath}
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

// 已完成的流文件按扩展名给 Content-Type，允许跨域，内容不会再变所以长期缓存。
func TestStoredStreamFilesAreServedImmutable(t *testing.T) {
	env := newStreamTestEnv(t, nil)
	id := uniqueID("7")
	dir := filepath.Join(env.staticDir, "transcode", filepath.FromSlash(model.StreamKey{ID: id}.Dir())) // 本地分片目录，StreamGet 先读这里
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"playlist.m3u8":  "application/vnd.apple.mpegurl",
		"segment_000.ts": "video/MP2T",
	}
	for name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("content of "+name), 0644); err != nil {
			t.Fatal(err)
		}
	}

	for name, contentType := range files {
		resp, body := env.get(t, "/streams/"+id+"/"+name)
		if resp.StatusCode != http.StatusOK || string(body) != "content of "+name {
			t.Fatalf("GET %s = %d %q", name, resp.StatusCode, body)
		}
		for header, want := range map[string]string{
			"Content-Type":                contentType,
			"Access-Control-Allow-Origin": "*",
			"Cache-Control":               "public, max-age=31536000",
		} {
			if got := resp.Header.Get(header); got != want {
				t.Errorf("GET %s %s = %q, want %q", name, header, got, want)
			}
		}
	}
}

// 本地上传的歌曲没有可重新拉取的上游：流不存在就是 404，不触发处理。
func TestMissingLocalStreamIsNotFound(t *testing.T) {
	env := newStreamTestEnv(t, func(string) (string, error) {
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

	env := newStreamTestEnv(t, func(string) (string, error) { return upstream.URL + "/song.wav", nil })
	audioFile = sineWave(t, env.ffmpeg, 12)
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

// 拿不到上游播放地址时，处理立即结束，请求随即 404（不等满 30 秒的渐进式等待）。
func TestNeteaseStreamFailsFastWhenUpstreamUnavailable(t *testing.T) {
	env := newStreamTestEnv(t, func(string) (string, error) { return "", errors.New("版权限制") })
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
