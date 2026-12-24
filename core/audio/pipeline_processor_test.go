package audio

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/internal/testffmpeg"
	"Bt1QFM/internal/testminio"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"

	"github.com/fsnotify/fsnotify"
)

// 真实 ffmpeg + 真实 MinIO 跑完整流水线：30 秒正弦波 → 4 秒分片，8 个 worker 并发。
// 锁定：每个分片都被登记且连续；全部分片与最终播放列表都持久化到 MinIO，播放列表引用的分片都存在且字节完整。
func TestPipelinePersistsCompleteStream(t *testing.T) {
	ffmpegPath := testffmpeg.Require(t)
	testredis.Use(t, &cache.RedisClient)
	cfg := testminio.Use(t)

	key := model.StreamKey{ID: "pipeline-test", Netease: true}
	t.Cleanup(func() { GetProgressiveHLSManager().RemoveState(key) })

	p := NewPipelineProcessor(NewFFmpegProcessor(ffmpegPath), cfg, 8)
	tempDir := filepath.Join(t.TempDir(), "out")
	result, err := p.ProcessWithPipeline(context.Background(), key, testffmpeg.SineWave(t, ffmpegPath, 30, ".wav"), tempDir)
	if err != nil {
		t.Fatalf("ProcessWithPipeline: %v", err)
	}

	files, _ := filepath.Glob(filepath.Join(tempDir, "segment_*.ts"))
	if len(files) < 7 {
		t.Fatalf("30 秒音频应切出约 8 个分片，实际 %d 个", len(files))
	}
	if result.SegmentCount != len(files) {
		t.Fatalf("投递分片数 %d != 磁盘分片数 %d：有分片被丢弃", result.SegmentCount, len(files))
	}

	state := GetProgressiveHLSManager().GetState(key)
	if state == nil || !strings.HasSuffix(state.GenerateM3U8(), "#EXT-X-ENDLIST\n") {
		t.Fatal("流水线结束后状态应为已完成（播放列表以 ENDLIST 结尾）")
	}
	if got := state.GetCompletedSegmentCount(); got != len(files) {
		t.Fatalf("连续可播放分片 %d != 磁盘分片数 %d", got, len(files))
	}

	playlist, ok := testminio.Read(t, "streams/netease/pipeline-test/"+model.StreamPlaylistName)
	if !ok {
		t.Fatal("最终播放列表未持久化到 MinIO")
	}
	listed := 0
	for _, line := range strings.Split(string(playlist), "\n") {
		if !strings.HasSuffix(line, ".ts") {
			continue
		}
		listed++
		name := filepath.Base(line)
		stored, ok := testminio.Read(t, "streams/netease/pipeline-test/"+name)
		if !ok {
			t.Fatalf("播放列表引用的 %s 不在 MinIO 中", name)
		}
		onDisk, err := os.ReadFile(filepath.Join(tempDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if len(stored) != len(onDisk) {
			t.Fatalf("%s 在 MinIO 中 %d 字节，磁盘上 %d 字节：上传了写到一半的分片", name, len(stored), len(onDisk))
		}
	}
	if listed != len(files) {
		t.Fatalf("持久化的播放列表列出 %d 个分片，磁盘上有 %d 个", listed, len(files))
	}
}

// 有分片没进 MinIO 时不能保存播放列表（指向缺失分片的播放列表只会播放失败），并且要报错：
// 本地曲目的源文件转码后就删了，这次处理不能算成功。
func TestPersistPlaylistRefusesIncompleteStream(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	cfg := testminio.Use(t)

	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, model.StreamPlaylistName), []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	newRun := func(streamID string) *pipelineRun {
		key := model.StreamKey{ID: streamID}
		hls := NewProgressiveHLSManager().CreateState(key, hlsSegmentSeconds)
		hls.AddSegment(0, hlsSegmentSeconds)
		return &pipelineRun{p: &PipelineProcessor{cfg: cfg}, key: key, tempDir: tempDir, hls: hls, enqueued: 1}
	}

	failedRun := newRun("incomplete")
	failedRun.failed = 1
	if err := failedRun.persistPlaylist(context.Background()); err == nil {
		t.Fatal("有分片失败时应返回错误")
	}
	if _, ok := testminio.Read(t, "streams/incomplete/"+model.StreamPlaylistName); ok {
		t.Fatal("有分片失败时不应保存播放列表")
	}

	if err := newRun("complete").persistPlaylist(context.Background()); err != nil {
		t.Fatalf("分片齐全时应保存成功: %v", err)
	}
	if _, ok := testminio.Read(t, "streams/complete/"+model.StreamPlaylistName); !ok {
		t.Fatal("分片齐全时应保存播放列表")
	}
}

// 回归：通道满时曾"跳过稍后重试"，但分片已被标记为已投递，于是永久丢失，播放列表断在那里。
func TestEnqueueBlocksInsteadOfDroppingWhenWorkersAreBusy(t *testing.T) {
	run := &pipelineRun{key: model.StreamKey{ID: "s"}, tasks: make(chan *SegmentTask)} // 无缓冲：模拟 worker 全忙

	received := make(chan string, 1)
	go func() {
		time.Sleep(50 * time.Millisecond)
		received <- (<-run.tasks).SegmentName
	}()

	if !run.enqueue(context.Background(), "/tmp/x/segment_003.ts") {
		t.Fatal("enqueue 不应失败")
	}
	select {
	case got := <-received:
		if got != "segment_003.ts" {
			t.Fatalf("worker 收到 %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("enqueue 在 worker 忙时丢弃了分片：worker 一直没收到任务")
	}
	if !run.enqueue(context.Background(), "/tmp/x/segment_003.ts") || run.enqueued != 1 {
		t.Fatalf("同一分片只应投递一次，enqueued = %d", run.enqueued)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if run.enqueue(ctx, "/tmp/x/segment_004.ts") {
		t.Fatal("ctx 取消且无 worker 接收时应返回 false")
	}
}

// 分片 N 只在 N+1 出现后才投递：ffmpeg 先关闭 N 再创建 N+1，这是 N 写完的唯一确定信号。
func TestWatcherEnqueuesSegmentOnlyAfterNextOneAppears(t *testing.T) {
	dir := t.TempDir()
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.Add(dir); err != nil {
		t.Fatal(err)
	}
	run := &pipelineRun{key: model.StreamKey{ID: "s"}, tempDir: dir, tasks: make(chan *SegmentTask, 10)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		run.watchSegments(ctx, watcher)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		watcher.Close()
		<-done
	})

	create := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("partial"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	expectNothing := func(why string) {
		select {
		case task := <-run.tasks:
			t.Fatalf("%s，却投递了 %s", why, task.SegmentName)
		case <-time.After(300 * time.Millisecond):
		}
	}

	create(segmentFileName(0))
	expectNothing("分片 0 可能还在写入")

	create(segmentFileName(1))
	select {
	case task := <-run.tasks:
		if task.SegmentName != segmentFileName(0) {
			t.Fatalf("应投递分片 0，实际 %s", task.SegmentName)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("分片 1 出现后分片 0 应被投递")
	}
	expectNothing("分片 1 可能还在写入")
}
