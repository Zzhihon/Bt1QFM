package audio

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/storage"

	"github.com/fsnotify/fsnotify"
	"github.com/minio/minio-go/v7"
)

// PipelineProcessor 流水线处理器
// 核心思想：边转码边推送，不等全部完成
// 架构：FFmpeg 输出分片 → fsnotify 监听 → WorkerPool 并行处理 → Redis/MinIO
type PipelineProcessor struct {
	ffmpeg      *FFmpegProcessor
	cfg         *config.Config
	workerCount int
}

// 分片时长与文件命名：ffmpeg 参数、渐进式播放列表、存储键共用。
const (
	hlsSegmentSeconds = 4
	hlsSegmentPattern = "segment_%03d.ts"
)

func segmentFileName(index int) string {
	return fmt.Sprintf(hlsSegmentPattern, index)
}

// SegmentTask 分片处理任务
type SegmentTask struct {
	SegmentPath string
	SegmentName string
}

// PipelineResult 流水线处理结果
type PipelineResult struct {
	Duration       float32
	SegmentCount   int
	FirstSegmentAt time.Time // 首个分片可用时间
	TotalTime      time.Duration
}

// NewPipelineProcessor 创建流水线处理器
func NewPipelineProcessor(ffmpeg *FFmpegProcessor, cfg *config.Config, workers int) *PipelineProcessor {
	if workers <= 0 {
		workers = runtime.NumCPU()
		if workers > 8 {
			workers = 8 // 限制最大并发，避免资源耗尽
		}
	}
	return &PipelineProcessor{
		ffmpeg:      ffmpeg,
		cfg:         cfg,
		workerCount: workers,
	}
}

// pipelineRun 是一次流水线处理的全部运行时状态。
type pipelineRun struct {
	p       *PipelineProcessor
	key     model.StreamKey
	tempDir string
	hls     *ProgressiveHLSState

	tasks     chan *SegmentTask
	processed sync.Map // 已投递的分片文件名

	enqueued int32 // 已投递分片数
	failed   int32 // 读取或写入 MinIO 失败的分片数

	firstOnce      sync.Once
	firstSegmentAt time.Time
}

// ProcessWithPipeline 流水线处理：边转码边上传
// 相比传统方式，首个分片可用时间从 ~30s 降低到 ~2-4s
// 支持渐进式播放：边转码边播放
func (p *PipelineProcessor) ProcessWithPipeline(ctx context.Context, key model.StreamKey, inputPath, tempDir string) (*PipelineResult, error) {
	startTime := time.Now()

	logger.Info("开始流水线处理（渐进式HLS模式）",
		logger.String("stream", key.Dir()),
		logger.String("inputPath", inputPath),
		logger.Int("workerCount", p.workerCount))

	if _, err := os.Stat(inputPath); err != nil {
		return nil, fmt.Errorf("输入文件不存在: %w", err)
	}
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		return nil, fmt.Errorf("创建临时目录失败: %w", err)
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("创建文件监听器失败: %w", err)
	}
	if err := watcher.Add(tempDir); err != nil {
		watcher.Close()
		return nil, fmt.Errorf("监听目录失败: %w", err)
	}

	run := &pipelineRun{
		p:       p,
		key:     key,
		tempDir: tempDir,
		hls:     GetProgressiveHLSManager().CreateState(key, hlsSegmentSeconds),
		tasks:   make(chan *SegmentTask, 100),
	}

	var workers sync.WaitGroup
	for i := 0; i < p.workerCount; i++ {
		workers.Add(1)
		go func(workerID int) {
			defer workers.Done()
			run.worker(ctx, workerID)
		}(i)
	}

	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		run.watchSegments(ctx, watcher)
	}()

	outputM3U8 := filepath.Join(tempDir, model.StreamPlaylistName)
	segmentPattern := filepath.Join(tempDir, hlsSegmentPattern)
	duration, ffmpegErr := p.ffmpeg.ProcessToHLS(ctx, inputPath, outputM3U8, segmentPattern, key.BaseURL(), hlsSegmentSeconds)

	// ffmpeg 已退出：所有分片都已关闭。停止监听，再用一次目录扫描投递其余分片（含最后一个）
	watcher.Close()
	<-watcherDone
	run.enqueueRemaining(ctx)

	close(run.tasks)
	workers.Wait()

	if ffmpegErr != nil {
		GetProgressiveHLSManager().RemoveState(key)
		return nil, fmt.Errorf("FFmpeg 处理失败: %w", ffmpegErr)
	}
	if err := ctx.Err(); err != nil {
		// worker 提前退出，分片不完整
		GetProgressiveHLSManager().RemoveState(key)
		return nil, fmt.Errorf("流水线被取消: %w", err)
	}

	if err := run.persistPlaylist(ctx); err != nil {
		GetProgressiveHLSManager().RemoveState(key)
		return nil, err
	}
	run.hls.MarkComplete(float64(duration))

	result := &PipelineResult{
		Duration:       duration,
		SegmentCount:   int(atomic.LoadInt32(&run.enqueued)),
		FirstSegmentAt: run.firstSegmentAt,
		TotalTime:      time.Since(startTime),
	}

	logger.Info("流水线处理完成（渐进式HLS）",
		logger.String("stream", key.Dir()),
		logger.Int("segmentCount", result.SegmentCount),
		logger.Float64("duration", float64(result.Duration)),
		logger.Duration("totalTime", result.TotalTime))

	return result, nil
}

// watchSegments 投递 ffmpeg 已经写完的分片。
//
// ffmpeg 的 HLS 封装器先关闭分片 N、再创建分片 N+1，所以"N+1 出现"是 N 写完的确定信号；
// 最后一个分片由 ffmpeg 退出后的 enqueueRemaining 投递。
// 不能按"一段时间没有写入"来猜：转码一卡顿，写到一半的分片就会被当成完整的上传并永久保存。
func (r *pipelineRun) watchSegments(ctx context.Context, watcher *fsnotify.Watcher) {
	next := 0 // 下一个待投递的分片索引
	for {
		select {
		case <-ctx.Done():
			return

		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			if event.Op&fsnotify.Create == 0 {
				continue
			}
			created := parseSegmentIndex(filepath.Base(event.Name))
			for ; next < created; next++ {
				if !r.enqueue(ctx, filepath.Join(r.tempDir, segmentFileName(next))) {
					return
				}
			}

		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			logger.Warn("文件监听错误", logger.ErrorField(err))
		}
	}
}

// enqueueRemaining 投递监听器可能遗漏的分片（ffmpeg 退出后的最终扫描）
func (r *pipelineRun) enqueueRemaining(ctx context.Context) {
	files, err := filepath.Glob(filepath.Join(r.tempDir, "segment_*.ts"))
	if err != nil {
		return
	}
	for _, filePath := range files {
		if !r.enqueue(ctx, filePath) {
			return
		}
	}
}

// enqueue 投递一个尚未投递过的分片；ctx 取消时返回 false。
// 必须阻塞投递：分片先被标记为已投递，"通道满就跳过"会让它永久丢失，播放列表从此断在这里。
func (r *pipelineRun) enqueue(ctx context.Context, filePath string) bool {
	segmentName := filepath.Base(filePath)
	if _, loaded := r.processed.LoadOrStore(segmentName, true); loaded {
		return true
	}

	task := &SegmentTask{SegmentPath: filePath, SegmentName: segmentName}
	select {
	case r.tasks <- task:
		atomic.AddInt32(&r.enqueued, 1)
		return true
	case <-ctx.Done():
		return false
	}
}

// worker 读取分片、登记到渐进式 HLS 状态，并写入 Redis 与 MinIO
func (r *pipelineRun) worker(ctx context.Context, workerID int) {
	for task := range r.tasks {
		if ctx.Err() != nil {
			return
		}

		r.firstOnce.Do(func() {
			r.firstSegmentAt = time.Now()
			logger.Info("首个分片已可用（渐进式播放可开始）",
				logger.String("stream", r.key.Dir()),
				logger.String("segment", task.SegmentName))
		})

		data, err := os.ReadFile(task.SegmentPath)
		if err != nil {
			atomic.AddInt32(&r.failed, 1)
			logger.Warn("读取分片失败",
				logger.Int("worker", workerID),
				logger.String("segment", task.SegmentName),
				logger.ErrorField(err))
			continue
		}

		// 分片已在 temp 目录可读（StreamGet 优先读 temp），先登记再上传
		segmentIndex := parseSegmentIndex(task.SegmentName)
		if segmentIndex >= 0 {
			r.hls.AddSegment(segmentIndex, hlsSegmentSeconds)
		}

		if !r.p.storeStreamFile(ctx, r.key, task.SegmentName, data) {
			atomic.AddInt32(&r.failed, 1)
		}

		logger.Debug("分片处理完成（渐进式HLS）",
			logger.Int("worker", workerID),
			logger.String("segment", task.SegmentName),
			logger.Int("segmentIndex", segmentIndex),
			logger.Int("size", len(data)))
	}
}

// persistPlaylist 保存 ffmpeg 生成的最终播放列表（精确时长）；没能保存时返回错误，这次处理算失败。
//
// 不变式：MinIO 中存在播放列表 ⇒ 全部分片都已在 MinIO。有任何分片缺失时宁可不保存：
// 指向缺失分片的播放列表只会播放失败。保存不了的流在本地分片目录过了保留期后就放不出来：
// 网易云歌曲在播放列表 404 时会重新处理；本地曲目的源文件转码后就删了，只能由调用方作废这首曲目。
// 原来这里只记一条日志，本地曲目照样记为 completed，15 分钟后永久 404
func (r *pipelineRun) persistPlaylist(ctx context.Context) error {
	failed := atomic.LoadInt32(&r.failed)
	enqueued := int(atomic.LoadInt32(&r.enqueued))
	if contiguous := r.hls.GetCompletedSegmentCount(); failed > 0 || contiguous != enqueued || enqueued == 0 {
		return fmt.Errorf("分片不完整（投递 %d 个，连续 %d 个，失败 %d 个），没有保存播放列表", enqueued, contiguous, failed)
	}

	data, err := os.ReadFile(filepath.Join(r.tempDir, model.StreamPlaylistName))
	if err != nil {
		return fmt.Errorf("读取最终播放列表失败: %w", err)
	}
	if !r.p.storeStreamFile(ctx, r.key, model.StreamPlaylistName, data) {
		return fmt.Errorf("最终播放列表没有写进 MinIO")
	}
	return nil
}

// parseSegmentIndex 从分片文件名解析索引
// segment_000.ts -> 0, segment_001.ts -> 1
func parseSegmentIndex(segmentName string) int {
	name := strings.TrimPrefix(segmentName, "segment_")
	name = strings.TrimSuffix(name, ".ts")

	idx, err := strconv.Atoi(name)
	if err != nil {
		return -1
	}
	return idx
}

// storeStreamFile 并行写入 Redis 缓存与 MinIO；返回 MinIO（持久存储）是否写入成功。
// Redis 只是缓存，失败只记日志。
func (p *PipelineProcessor) storeStreamFile(ctx context.Context, key model.StreamKey, fileName string, data []byte) bool {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := cache.SetSegmentCache(segmentCacheKey(key, fileName), data, segmentCacheTTL); err != nil {
			logger.Warn("分片写入Redis失败",
				logger.String("segment", fileName),
				logger.ErrorField(err))
		}
	}()

	stored := p.uploadToMinIO(ctx, key.ObjectKey(fileName), fileName, data)
	wg.Wait()
	return stored
}

// uploadToMinIO 把流文件 fileName 上传到对象存储的 objectKey；受处理 ctx 约束，处理超时后不再上传
func (p *PipelineProcessor) uploadToMinIO(ctx context.Context, objectKey, fileName string, data []byte) bool {
	client := storage.GetMinioClient()
	if client == nil {
		return false
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	opts := minio.PutObjectOptions{
		ContentType:      streamContentType(fileName),
		DisableMultipart: true,
	}
	if _, err := client.PutObject(ctx, p.cfg.MinioBucket, objectKey, bytes.NewReader(data), int64(len(data)), opts); err != nil {
		logger.Warn("分片上传MinIO失败",
			logger.String("segment", fileName),
			logger.ErrorField(err))
		return false
	}
	return true
}
