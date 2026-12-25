package audio

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/internal/testffmpeg"
	"Bt1QFM/internal/testminio"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"
)

// gatedAudioServer 充当网易云 CDN：返回一个真实音频文件，但在 gate 关闭前挂起每次下载，
// 让测试能在"处理进行中"这一刻观察处理锁。
type gatedAudioServer struct {
	audio     string
	gate      chan struct{}
	downloads atomic.Int32
}

func (s *gatedAudioServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.downloads.Add(1)
	select {
	case <-s.gate:
	case <-r.Context().Done(): // 测试提前失败时 srv.Close() 不会被挂起的下载卡住
		return
	}
	http.ServeFile(w, r, s.audio)
}

func newTestStreamProcessor(t *testing.T, songURL SongURLProvider) *StreamProcessor {
	t.Helper()
	ffmpegPath := testffmpeg.Require(t)
	testredis.Use(t, &cache.RedisClient)
	cfg := testminio.Use(t)
	cfg.FFmpegPath = ffmpegPath
	cfg.StaticDir = t.TempDir()
	return NewStreamProcessor(cfg, songURL)
}

func waitUntilIdle(t *testing.T, sp *StreamProcessor, key model.StreamKey) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for sp.IsProcessing(key) {
		if time.Now().After(deadline) {
			t.Fatalf("%s 两分钟内没有处理完：处理锁未释放", key.Dir())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// 点播与预热共用 StartNetease：同一首歌同时只处理一次，处理完的流不会被重新下载转码。
func TestStartNeteaseProcessesEachSongOnce(t *testing.T) {
	var urlCalls atomic.Int32
	cdn := &gatedAudioServer{gate: make(chan struct{})}
	srv := httptest.NewServer(cdn)
	defer srv.Close()

	sp := newTestStreamProcessor(t, func(context.Context, string) (string, error) {
		urlCalls.Add(1)
		return srv.URL + "/song.wav", nil
	})
	cdn.audio = testffmpeg.SineWave(t, sp.cfg.FFmpegPath, 10, ".wav")

	// 每次运行用新 ID：TEST_MINIO_ENDPOINT 可能指向一个保留了旧对象的 MinIO
	songID := fmt.Sprintf("start-netease-%d", time.Now().UnixNano())
	key := model.StreamKey{ID: songID, Netease: true}
	t.Cleanup(func() { GetProgressiveHLSManager().RemoveState(key) })

	// 上一轮失败留下的残片：新一轮独占目录，开始前应清掉
	stale := filepath.Join(sp.tempDir(key), "segment_099.ts")
	if err := os.MkdirAll(filepath.Dir(stale), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}

	if !sp.StartNetease(songID) {
		t.Fatal("首次 StartNetease 应启动处理")
	}
	if !sp.IsProcessing(key) {
		t.Fatal("StartNetease 返回后应立即处于处理中：等待方据此走渐进式播放")
	}
	if sp.StartNetease(songID) {
		t.Fatal("处理进行中再次 StartNetease 应返回 false，不能重复下载")
	}

	close(cdn.gate)
	waitUntilIdle(t, sp, key)

	if _, ok := testminio.Read(t, "streams/netease/"+songID+"/"+model.StreamPlaylistName); !ok {
		t.Fatal("处理结束后播放列表应已持久化到 MinIO")
	}
	if GetProgressiveHLSManager().GetState(key) != nil {
		t.Fatal("处理结束后渐进式状态应被移除，否则每首歌都常驻内存")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("上一轮的残片应在新一轮开始前被清掉，stat err = %v", err)
	}
	if got := cdn.downloads.Load(); got != 1 {
		t.Fatalf("下载了 %d 次，应只下载 1 次", got)
	}

	// 流已存在：再次启动（例如预热）应直接结束，不再解析地址或下载。
	// 先删掉本地 temp 目录，模拟重启后只剩 MinIO 里的持久化副本。
	if err := os.RemoveAll(sp.tempDir(key)); err != nil {
		t.Fatal(err)
	}
	if !sp.StartNetease(songID) {
		t.Fatal("处理结束后锁应已释放")
	}
	waitUntilIdle(t, sp, key)
	if got := urlCalls.Load(); got != 1 {
		t.Fatalf("解析了 %d 次下载地址：已存在的流被重新处理", got)
	}
}

// 下载中途失败时：处理锁释放（下次请求可以自愈重试），且不留下写了一半的临时文件。
func TestStartNeteaseReleasesLockAndCleansUpWhenDownloadFails(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	// 声明 1MB 却只发 10 字节就断开：临时文件已创建、写到一半时下载失败
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1048576")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("truncated!"))
	}))
	defer srv.Close()

	sp := newTestStreamProcessor(t, func(context.Context, string) (string, error) { return srv.URL + "/song.mp3", nil })
	songID := fmt.Sprintf("start-netease-fail-%d", time.Now().UnixNano())
	key := model.StreamKey{ID: songID, Netease: true}

	if !sp.StartNetease(songID) {
		t.Fatal("首次 StartNetease 应启动处理")
	}
	waitUntilIdle(t, sp, key)

	if leftovers, _ := filepath.Glob(filepath.Join(tmp, "netease_*")); len(leftovers) != 0 {
		t.Fatalf("下载失败后留下了临时文件: %v", leftovers)
	}
	if _, err := os.Stat(sp.tempDir(key)); !os.IsNotExist(err) {
		t.Fatalf("下载失败不应进入转码阶段（不应创建分片目录），stat err = %v", err)
	}
	if !sp.StartNetease(songID) {
		t.Fatal("失败后锁应已释放，允许重试")
	}
	waitUntilIdle(t, sp, key)
}

// 上传转码与网易云共用同一张处理中表：同一首曲目正在处理时 StartLocal 返回错误，且不影响正在进行的那一轮；
// 被拒绝时输入文件仍归调用方，不能删。
func TestStartLocalRejectsStreamAlreadyProcessing(t *testing.T) {
	sp := NewStreamProcessor(&config.Config{}, nil)
	input := filepath.Join(t.TempDir(), "upload.mp3")
	if err := os.WriteFile(input, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !sp.locks.tryLock(model.LocalStream(42)) {
		t.Fatal("空表应能占用")
	}
	if err := sp.StartLocal(42, input, func(float32, error) { t.Error("被拒绝的 StartLocal 不应调用 done") }); err == nil {
		t.Fatal("同一曲目正在处理时 StartLocal 应返回错误")
	}
	if !sp.IsProcessing(model.LocalStream(42)) {
		t.Fatal("被拒绝的 StartLocal 不应释放别人持有的锁")
	}
	if _, err := os.Stat(input); err != nil {
		t.Fatalf("被拒绝的 StartLocal 不应删除调用方的文件: %v", err)
	}
}

// StartLocal 接管输入文件：处理结束后（这里是空文件，转码失败）由处理任务删除，与网易云的下载文件一样
func TestStartLocalRemovesInputWhenDone(t *testing.T) {
	sp := NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	input := filepath.Join(t.TempDir(), "upload.mp3")
	if err := os.WriteFile(input, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var doneErr error
	if err := sp.StartLocal(1, input, func(_ float32, err error) { doneErr = err }); err != nil {
		t.Fatal(err)
	}
	waitUntilIdle(t, sp, model.LocalStream(1))
	if _, err := os.Stat(input); !os.IsNotExist(err) {
		t.Fatalf("处理结束后输入文件应已删除，stat err = %v", err)
	}
	if doneErr == nil {
		t.Fatal("空文件转码失败，done 应收到错误（处理锁释放前就已调用）")
	}
}

// 本地上传的歌，分片没写进 MinIO 时转码算失败：源文件转码后就删了，没法重新处理。
// 原来 done 收到 err=nil，曲目记为 completed，本地分片目录过了保留期就永久 404
func TestLocalTranscodeFailsWhenStreamNotPersisted(t *testing.T) {
	ffmpegPath := testffmpeg.Require(t)
	testredis.Use(t, &cache.RedisClient)
	cfg := testminio.Use(t)
	cfg.MinioBucket = "bucket-that-does-not-exist" // 真实 MinIO 拒收每个分片
	cfg.FFmpegPath, cfg.StaticDir = ffmpegPath, t.TempDir()
	sp := NewStreamProcessor(cfg, nil)
	input := testffmpeg.SineWave(t, ffmpegPath, 10, ".mp3")

	var doneErr error
	if err := sp.StartLocal(7, input, func(_ float32, err error) { doneErr = err }); err != nil {
		t.Fatal(err)
	}
	waitUntilIdle(t, sp, model.LocalStream(7))
	if doneErr == nil {
		t.Fatal("分片没写进 MinIO，done 应收到错误，曲目才会作废而不是记为 completed")
	}
}

// 本地分片目录保留期到了才清理；到期时同一首歌若正被新一轮处理，目录已归那一轮，不能删。
func TestTempCleanupSkipsStreamBeingReprocessed(t *testing.T) {
	sp := NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	sp.tempTTL = 20 * time.Millisecond
	key := model.LocalStream(7)
	dir := sp.tempDir(key)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}

	sp.locks.tryLock(key)       // 新一轮处理正在进行
	sp.scheduleTempCleanup(key) // 上一轮安排的清理
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("处理中的目录被旧一轮的清理删掉了: %v", err)
	}

	sp.locks.release(key)
	sp.scheduleTempCleanup(key) // 新一轮结束时重新安排
	waitRemoved(t, dir, "空闲后保留期已过，目录应被清理")
}

// 重启丢了到期清理的定时器：启动时按目录最后写入的时刻重新安排。一小时前写完的立即清理，刚写完的到期再清；
// 名字不是数字 ID 的目录不是流目录，不动。原来重启前留下的目录一直不清理
func TestRearmTempCleanupAfterRestart(t *testing.T) {
	sp := NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	sp.tempTTL = 300 * time.Millisecond
	stale, fresh := sp.tempDir(model.LocalStream(5)), sp.tempDir(model.NeteaseStream(7))
	other := filepath.Join(filepath.Dir(stale), "not-a-stream")
	for _, dir := range []string{stale, fresh, other} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "playlist.m3u8"), []byte("#EXTM3U\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	hourAgo := time.Now().Add(-time.Hour)
	for _, path := range []string{filepath.Join(stale, "playlist.m3u8"), stale} {
		if err := os.Chtimes(path, hourAgo, hourAgo); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	sp.RearmTempCleanup()

	waitRemoved(t, stale, "一小时前写完的目录应立即清理")
	if _, err := os.Stat(fresh); err != nil && time.Since(start) < sp.tempTTL {
		t.Fatalf("刚写完的目录不到保留期就被清理了: %v", err)
	}
	waitRemoved(t, fresh, "刚写完的目录到了保留期应清理")
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("不是流目录的不应动: %v", err)
	}
}

// waitRemoved 等 path 被删掉，2 秒内没删掉就失败
func waitRemoved(t *testing.T, path, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 本地曲目 N 与网易云歌曲 N 是两路流（T-REL-14）：处理锁、渐进式状态、临时目录、Redis 键都按来源与 ID 区分。
// 旧实现只用裸 ID：本地曲目 N 转码期间网易云歌曲 N 也算"正在处理"；
// 本地曲目转完后，网易云歌曲 N 的播放列表从共用的临时目录读到本地曲目的。
func TestLocalAndNeteaseStreamsWithSameIDStaySeparate(t *testing.T) {
	cdn := &gatedAudioServer{gate: make(chan struct{})}
	close(cdn.gate)
	srv := httptest.NewServer(cdn)
	defer srv.Close()
	sp := newTestStreamProcessor(t, func(context.Context, string) (string, error) { return srv.URL + "/song.wav", nil })
	cdn.audio = testffmpeg.SineWave(t, sp.cfg.FFmpegPath, 6, ".wav")

	trackID := time.Now().UnixNano() // TEST_MINIO_ENDPOINT 可能指向一个保留了旧对象的 MinIO
	local, netease := model.LocalStream(trackID), model.NeteaseStream(trackID)
	upload := testffmpeg.SineWave(t, sp.cfg.FFmpegPath, 6, ".wav") // StartLocal 处理完会删掉输入文件
	var duration float32
	var doneErr error
	if err := sp.StartLocal(trackID, upload, func(d float32, err error) { duration, doneErr = d, err }); err != nil {
		t.Fatal(err)
	}
	if sp.IsProcessing(netease) {
		t.Fatal("本地曲目转码期间，同号的网易云歌曲不应算正在处理")
	}
	waitUntilIdle(t, sp, local)
	// 转码结束时交出时长：上传的曲目据此写回 tracks.duration（原来一律是 0）
	if doneErr != nil || duration < 5.5 || duration > 6.5 {
		t.Fatalf("6 秒的音频转完应交出约 6 秒的时长，实际 %v（%v）", duration, doneErr)
	}

	if data, _, err := sp.StreamGet(netease, model.StreamPlaylistName); err == nil {
		t.Fatalf("网易云歌曲还没处理过，不应读到播放列表：\n%s", data)
	}
	if !sp.StartNetease(netease.ID) {
		t.Fatal("同号的本地曲目已转完，网易云歌曲应能开始处理")
	}
	waitUntilIdle(t, sp, netease)

	// 删掉本地分片目录，先从 Redis 读，再删掉 Redis 里的播放列表从 MinIO 读：这两级同样要按来源区分
	streams := []model.StreamKey{local, netease}
	for _, key := range streams {
		if err := os.RemoveAll(sp.tempDir(key)); err != nil {
			t.Fatal(err)
		}
	}
	cachedPlaylist := func(key model.StreamKey) []byte {
		t.Helper()
		data, err := cache.GetSegmentCache(segmentCacheKey(key, model.StreamPlaylistName))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	readOwnPlaylists := func(level string) {
		t.Helper()
		for _, key := range streams {
			data, _, err := sp.StreamGet(key, model.StreamPlaylistName)
			if err != nil {
				t.Fatalf("从 %s 读 %s 的播放列表: %v", level, key.PlaylistURL(), err)
			}
			if !strings.Contains(string(data), key.BaseURL()+"segment_") {
				t.Fatalf("从 %s 读到的 %s 播放列表应引用它自己的分片：\n%s", level, key.PlaylistURL(), data)
			}
		}
	}
	for _, key := range streams {
		if len(cachedPlaylist(key)) == 0 {
			t.Fatalf("%s 的播放列表应已写进 Redis", key.PlaylistURL())
		}
	}
	readOwnPlaylists("Redis")

	for _, key := range streams {
		if err := cache.RedisClient.Del(context.Background(), segmentCacheKey(key, model.StreamPlaylistName)).Err(); err != nil {
			t.Fatal(err)
		}
	}
	readOwnPlaylists("MinIO")
	// 从 MinIO 读到后会异步回填 Redis。等回填写完再结束，免得后台的写入落在测试换回 Redis 客户端之后
	deadline := time.Now().Add(5 * time.Second)
	for _, key := range streams {
		for len(cachedPlaylist(key)) == 0 {
			if time.Now().After(deadline) {
				t.Fatalf("从 MinIO 读到 %s 的播放列表后应回填 Redis", key.PlaylistURL())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// Redis 连不上时照样从 MinIO 读（不报错、不把 Redis 的错误当成找不到）
func TestStreamGetFallsBackToMinIOWhenRedisIsDown(t *testing.T) {
	cfg := testminio.Use(t)
	cfg.StaticDir = t.TempDir()
	sp := NewStreamProcessor(cfg, nil)
	key := model.LocalStream(time.Now().UnixNano()) // TEST_MINIO_ENDPOINT 可能指向一个保留了旧对象的 MinIO
	testminio.Put(t, key.ObjectKey("segment_000.ts"), []byte("ts"), "video/MP2T")

	testredis.Unreachable(t, &cache.RedisClient)
	if data, _, err := sp.StreamGet(key, "segment_000.ts"); err != nil || string(data) != "ts" {
		t.Fatalf("Redis 连不上时应从 MinIO 读到 ts，实际 %q（%v）", data, err)
	}
}
