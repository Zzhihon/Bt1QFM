package audio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/storage"

	"github.com/minio/minio-go/v7"
)

// processTimeout 是一次处理（下载 + 转码 + 上传）的上限：超时后 ffmpeg 被杀掉、处理锁随之释放。
const processTimeout = 10 * time.Minute

// tempRetention 是转码结束后本地分片目录的保留时间：刚转完的歌通常正在播放，StreamGet 优先读本地，
// 过期后回落到 Redis / MinIO。
const tempRetention = 15 * time.Minute

// segmentCacheTTL 是流文件在 Redis 里的缓存时间
const segmentCacheTTL = 30 * time.Minute

// segmentCacheKey 是流文件在 Redis 里的键，与对象存储路径一样按来源与 ID 区分
func segmentCacheKey(key model.StreamKey, fileName string) string {
	return "segment:" + key.ObjectKey(fileName)
}

// SongURLProvider 返回网易云歌曲的音频下载地址
type SongURLProvider func(songID string) (string, error)

// StreamProcessor 是"音源 → HLS 流"的唯一入口：本地上传、网易云点播与预热都经由它启动处理，
// 共享同一张处理中表，因此同一首歌任何时刻只会被下载、转码一次。
type StreamProcessor struct {
	pipeline *PipelineProcessor
	cfg      *config.Config
	locks    *processingLocks
	songURL  SongURLProvider
	download *http.Client
	// tempTTL 即 tempRetention；测试可缩短
	tempTTL time.Duration
}

// NewStreamProcessor 创建流处理器；songURL 用于解析网易云歌曲的下载地址
func NewStreamProcessor(cfg *config.Config, songURL SongURLProvider) *StreamProcessor {
	return &StreamProcessor{
		// worker 数默认取 CPU 核心数
		pipeline: NewPipelineProcessor(NewFFmpegProcessor(cfg.FFmpegPath), cfg, 0),
		cfg:      cfg,
		locks:    newProcessingLocks(),
		songURL:  songURL,
		download: &http.Client{Timeout: 5 * time.Minute},
		tempTTL:  tempRetention,
	}
}

// IsProcessing 报告这路流是否正在下载或转码
func (sp *StreamProcessor) IsProcessing(key model.StreamKey) bool {
	return sp.locks.isProcessing(key)
}

// StartLocal 在后台把已落盘的本地上传文件转码为 HLS，结束后（无论成败）删除 inputPath：
// 返回 nil 即表示接管了这个文件，与网易云歌曲的下载文件一样由处理任务清理。
// 这首曲目正在处理时返回错误，inputPath 仍归调用方。
//
// 转码结束时调用 done：成功时 duration 是音频时长（秒），失败时 err 非 nil。done 在处理锁释放前返回，
// 所以 IsProcessing 变为 false 时结果已经交出去了
func (sp *StreamProcessor) StartLocal(trackID int64, inputPath string, done func(duration float32, err error)) error {
	key := model.LocalStream(trackID)
	if !sp.locks.tryLock(key) {
		return fmt.Errorf("stream %s is already being processed", key.Dir())
	}
	go sp.run(key, func(ctx context.Context) error {
		defer os.Remove(inputPath)
		duration, err := sp.transcode(ctx, key, inputPath)
		done(duration, err)
		return err
	})
	return nil
}

// StartNetease 若该网易云歌曲没有在处理，则在后台下载并转码，返回 true；已在处理中返回 false。
// 流已经存在时后台任务直接结束，所以点播与预热重复调用都是安全的。
func (sp *StreamProcessor) StartNetease(songID string) bool {
	key := model.StreamKey{ID: songID, Netease: true}
	if !sp.locks.tryLock(key) {
		return false
	}
	go sp.run(key, func(ctx context.Context) error {
		return sp.processNetease(ctx, key)
	})
	return true
}

// run 在 processTimeout 内执行 job，结束后释放处理锁
func (sp *StreamProcessor) run(key model.StreamKey, job func(ctx context.Context) error) {
	defer sp.locks.release(key)

	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()

	if err := job(ctx); err != nil {
		logger.Error("流处理失败", logger.String("stream", key.Dir()), logger.ErrorField(err))
	}
}

// processNetease 下载网易云歌曲到临时文件并转码；流已存在时什么也不做
func (sp *StreamProcessor) processNetease(ctx context.Context, key model.StreamKey) error {
	songID := key.ID
	if _, _, err := sp.StreamGet(key, model.StreamPlaylistName); err == nil {
		logger.Info("网易云歌曲的流已存在，跳过处理", logger.String("stream", key.Dir()))
		return nil
	}

	songURL, err := sp.songURL(songID)
	if err != nil {
		return fmt.Errorf("获取歌曲URL失败: %w", err)
	}
	if songURL == "" {
		return fmt.Errorf("歌曲URL为空")
	}

	inputPath, err := sp.downloadToTemp(ctx, songURL, fmt.Sprintf("netease_%s_*.mp3", songID))
	if err != nil {
		return fmt.Errorf("下载歌曲文件失败: %w", err)
	}
	defer os.Remove(inputPath)

	_, err = sp.transcode(ctx, key, inputPath)
	return err
}

// downloadToTemp 把 url 下载到新建的临时文件并返回路径；失败时不留下文件
func (sp *StreamProcessor) downloadToTemp(ctx context.Context, url, pattern string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := sp.download.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("状态码 %d", resp.StatusCode)
	}

	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败: %w", err)
	}
	_, copyErr := io.Copy(f, resp.Body)
	if err := errors.Join(copyErr, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// transcode 把输入文件经流水线转码为 HLS（边转码边上传），返回音频时长（秒）
func (sp *StreamProcessor) transcode(ctx context.Context, key model.StreamKey, inputPath string) (float32, error) {
	fileInfo, err := os.Stat(inputPath)
	if err != nil {
		return 0, fmt.Errorf("无法访问输入文件 %s: %w", inputPath, err)
	}
	if fileInfo.Size() == 0 {
		return 0, fmt.Errorf("输入文件为空: %s", inputPath)
	}

	// 本轮独占该目录（持有处理锁）：先清掉上一轮可能残留的分片，结束后按保留期清理
	tempDir := sp.tempDir(key)
	if err := os.RemoveAll(tempDir); err != nil {
		return 0, fmt.Errorf("清理临时目录失败: %w", err)
	}
	defer sp.scheduleTempCleanup(key)

	result, err := sp.pipeline.ProcessWithPipeline(ctx, key, inputPath, tempDir)
	if err != nil {
		return 0, fmt.Errorf("流水线处理失败: %w", err)
	}
	// 处理已结束：此后的请求都直接读存储，渐进式状态没有读者了，不能让每首歌都常驻内存
	GetProgressiveHLSManager().RemoveState(key)

	logger.Info("流水线处理完成",
		logger.String("stream", key.Dir()),
		logger.Int("segmentCount", result.SegmentCount),
		logger.Float64("duration", float64(result.Duration)),
		logger.Duration("totalTime", result.TotalTime))
	return result.Duration, nil
}

// tempDir 是这路流的本地分片目录 "<StaticDir>/transcode/streams/[netease/]<id>"；StreamGet 的第一级缓存按同一路径读取。
// 旧版按裸 ID 放在 "<StaticDir>/temp/streams/<id>"，本地曲目与网易云歌曲混在一起；换了根目录，
// 部署前留下的那些目录（重启会丢掉到期清理的定时器，它们可能一直留着）就不会被当成同号的另一路流读到
func (sp *StreamProcessor) tempDir(key model.StreamKey) string {
	return filepath.Join(sp.cfg.StaticDir, "transcode", filepath.FromSlash(key.Dir()))
}

// scheduleTempCleanup 在保留期后删除本地分片目录
func (sp *StreamProcessor) scheduleTempCleanup(key model.StreamKey) {
	sp.cleanTempAfter(key, sp.tempTTL)
}

// cleanTempAfter 在 d 之后删除本地分片目录（d 不为正时立即删）。
// 到期时若同一首歌正在被新一轮处理，目录已属于那一轮，不能删；由那一轮结束时重新安排。
func (sp *StreamProcessor) cleanTempAfter(key model.StreamKey, d time.Duration) {
	time.AfterFunc(d, func() {
		sp.locks.whenIdle(key, func() {
			if err := os.RemoveAll(sp.tempDir(key)); err != nil {
				logger.Warn("清理临时目录失败", logger.String("stream", key.Dir()), logger.ErrorField(err))
				return
			}
			logger.Info("临时目录已清理", logger.String("stream", key.Dir()))
		})
	})
}

// RearmTempCleanup 在启动时为磁盘上已有的本地分片目录重新安排清理。到期清理靠进程里的定时器，重启就丢了：
// 重启前刚转完的歌的目录原来一直留在磁盘上，一直被 StreamGet 当作第一级缓存读到。
// 按目录最后写入的时刻（这一轮转码写完的时候）算还剩多久，已过保留期的立即清理，没到期的到期再清。
// 只看修改时间，不必先确认 static 是不是持久卷、有没有别的进程在用：正在写的目录修改时间是新的，
// 同一首歌在本进程里重新处理时 whenIdle 照样不删
func (sp *StreamProcessor) RearmTempCleanup() {
	keys := sp.tempStreams()
	for _, key := range keys {
		finished, err := lastWrite(sp.tempDir(key))
		if err != nil {
			logger.Warn("读取本地分片目录失败，不安排清理", logger.String("stream", key.Dir()), logger.ErrorField(err))
			continue
		}
		sp.cleanTempAfter(key, sp.tempTTL-time.Since(finished))
	}
	if len(keys) > 0 {
		logger.Info("已为启动前留下的本地分片目录重新安排清理", logger.Int("count", len(keys)))
	}
}

// tempStreams 列出磁盘上有本地分片目录的流。目录名不是数字 ID 的不算（例如网易云歌曲那一层 "netease"）
func (sp *StreamProcessor) tempStreams() []model.StreamKey {
	var keys []model.StreamKey
	for _, stream := range []func(int64) model.StreamKey{model.LocalStream, model.NeteaseStream} {
		parent := filepath.Dir(sp.tempDir(stream(0)))
		entries, err := os.ReadDir(parent)
		if err != nil && !errors.Is(err, fs.ErrNotExist) { // 不存在：还没转过这一类的歌
			logger.Warn("读取本地分片根目录失败", logger.String("dir", parent), logger.ErrorField(err))
		}
		for _, entry := range entries {
			if id, err := strconv.ParseInt(entry.Name(), 10, 64); entry.IsDir() && err == nil {
				keys = append(keys, stream(id))
			}
		}
	}
	return keys
}

// lastWrite 是目录及其中文件最新的修改时间
func lastWrite(dir string) (time.Time, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return time.Time{}, err
	}
	latest := info.ModTime()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}, err
	}
	for _, entry := range entries {
		if file, err := entry.Info(); err == nil && file.ModTime().After(latest) {
			latest = file.ModTime()
		}
	}
	return latest, nil
}

// Persisted 报告这路流的播放列表是否已存进 MinIO。persistPlaylist 保证有播放列表时全部分片都已在 MinIO，
// 所以这就是流能不能完整播放。查不了（MinIO 出错、没有初始化）时返回错误，不当作没有
func (sp *StreamProcessor) Persisted(key model.StreamKey) (bool, error) {
	client := storage.GetMinioClient()
	if client == nil {
		return false, errors.New("MinIO客户端未初始化")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := client.StatObject(ctx, sp.cfg.MinioBucket, key.ObjectKey(model.StreamPlaylistName), minio.StatObjectOptions{})
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		return false, nil
	}
	return err == nil, err
}

// StreamGet 获取这路流的文件，依次查 temp -> Redis -> MinIO
func (sp *StreamProcessor) StreamGet(key model.StreamKey, fileName string) ([]byte, string, error) {
	logger.Debug("获取流分片",
		logger.String("stream", key.Dir()),
		logger.String("fileName", fileName))

	// 第一级：从temp目录获取（最快，优先级最高）
	tempPath := filepath.Join(sp.tempDir(key), fileName)
	if data, contentType, err := sp.getFromTemp(tempPath, fileName); err == nil {
		logger.Debug("从temp获取成功，立即返回",
			logger.String("stream", key.Dir()),
			logger.String("fileName", fileName))
		return data, contentType, nil
	}

	logger.Debug("temp目录未找到文件，尝试从缓存获取",
		logger.String("stream", key.Dir()),
		logger.String("fileName", fileName),
		logger.String("tempPath", tempPath))

	// 第二级：从Redis缓存获取
	cacheKey := segmentCacheKey(key, fileName)
	if data, err := cache.GetSegmentCache(cacheKey); err == nil && len(data) > 0 {
		logger.Debug("从Redis缓存获取成功",
			logger.String("stream", key.Dir()),
			logger.String("fileName", fileName))
		contentType := streamContentType(fileName)
		return data, contentType, nil
	}

	// Redis未命中或获取失败，继续尝试从MinIO获取
	logger.Debug("Redis缓存未命中，尝试从MinIO获取",
		logger.String("stream", key.Dir()),
		logger.String("fileName", fileName))

	// 第三级：从MinIO获取
	minioPath := key.ObjectKey(fileName)

	if data, contentType, err := sp.getFromMinIO(minioPath, fileName); err == nil {
		logger.Debug("从MinIO获取成功",
			logger.String("stream", key.Dir()),
			logger.String("fileName", fileName))

		// 异步回填到Redis缓存（仅在Redis可用时）
		go func() {
			if setErr := cache.SetSegmentCache(cacheKey, data, segmentCacheTTL); setErr != nil {
				logger.Warn("异步回填Redis缓存失败",
					logger.String("stream", key.Dir()),
					logger.String("fileName", fileName),
					logger.ErrorField(setErr))
			} else {
				logger.Debug("异步回填Redis缓存成功",
					logger.String("stream", key.Dir()),
					logger.String("fileName", fileName))
			}
		}()

		return data, contentType, nil
	}

	logger.Warn("所有存储层都未找到分片文件",
		logger.String("stream", key.Dir()),
		logger.String("fileName", fileName))

	return nil, "", fmt.Errorf("未找到分片文件: %s", fileName)
}

// getFromTemp 从temp目录获取文件
func (sp *StreamProcessor) getFromTemp(filePath, fileName string) ([]byte, string, error) {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return nil, "", err
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, "", err
	}

	contentType := streamContentType(fileName)
	return data, contentType, nil
}

// getFromMinIO 从MinIO获取文件
func (sp *StreamProcessor) getFromMinIO(objectPath, fileName string) ([]byte, string, error) {
	client := storage.GetMinioClient()
	if client == nil {
		return nil, "", fmt.Errorf("MinIO客户端未初始化")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	object, err := client.GetObject(ctx, sp.cfg.MinioBucket, objectPath, minio.GetObjectOptions{})
	if err != nil {
		return nil, "", err
	}
	defer object.Close()

	var buf bytes.Buffer
	if _, err := io.Copy(&buf, object); err != nil {
		return nil, "", err
	}

	contentType := streamContentType(fileName)
	return buf.Bytes(), contentType, nil
}

// streamContentType 返回 HLS 流文件的 Content-Type
func streamContentType(fileName string) string {
	if strings.HasSuffix(fileName, ".m3u8") {
		return "application/vnd.apple.mpegurl"
	} else if strings.HasSuffix(fileName, ".ts") {
		return "video/MP2T"
	}
	return "application/octet-stream"
}
