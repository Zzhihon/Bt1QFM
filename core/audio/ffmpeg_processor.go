package audio

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"Bt1QFM/logger"
)

// hlsAudioBitrate 是转码后 AAC 的码率：在音质与转码耗时之间取的折中。
const hlsAudioBitrate = "192k"

// FFmpegProcessor 封装 ffmpeg / ffprobe 两个外部命令。
// 所有命令都绑定 ctx：超时或取消时子进程会被杀掉，持有的处理锁才能按时释放。
type FFmpegProcessor struct {
	ffmpegPath  string
	ffprobePath string
}

// NewFFmpegProcessor creates a new FFmpegProcessor. ffprobe 取与 ffmpegPath 同一目录下的那个
func NewFFmpegProcessor(ffmpegPath string) *FFmpegProcessor {
	return &FFmpegProcessor{ffmpegPath: ffmpegPath, ffprobePath: ffprobeBeside(ffmpegPath)}
}

// ffprobeBeside 只换文件名里的 ffmpeg：ffmpeg → ffprobe，/opt/ffmpeg/bin/ffmpeg → /opt/ffmpeg/bin/ffprobe。
// 原来对整条路径替换第一处，后者变成 /opt/ffprobe/bin/ffmpeg，探测失败只记一条 Warn，之后上传的时长都是 0（T-AUD-08）
func ffprobeBeside(ffmpegPath string) string {
	dir, name := filepath.Split(ffmpegPath)
	return dir + strings.Replace(name, "ffmpeg", "ffprobe", 1)
}

// ProcessToHLS 把音频转码为 HLS（AAC 分片 + 播放列表），返回音频时长（秒）。
// 时长取不到时只记日志并返回 0：转码本身不依赖它。
func (p *FFmpegProcessor) ProcessToHLS(ctx context.Context, inputFile, outputM3U8, segmentPattern, hlsBaseURL string, segmentSeconds int) (float32, error) {
	if err := os.MkdirAll(filepath.Dir(outputM3U8), 0755); err != nil {
		return 0, fmt.Errorf("failed to create output directory for %s: %w", outputM3U8, err)
	}

	duration, err := p.GetAudioDuration(ctx, inputFile)
	if err != nil {
		logger.Warn("获取音频时长失败，继续转码", logger.String("input", inputFile), logger.ErrorField(err))
	}

	args := []string{
		"-threads", "0", // 自动使用所有可用 CPU 核心
		"-i", inputFile,
		// 只要第一路音频：内嵌封面（MP3、FLAC 常见）会被当成一路视频编码进去，分片只能在视频关键帧处切开，
		// 整首歌落进一个分片，渐进式播放要等转码结束（TestProcessToHLSIgnoresEmbeddedCoverArt）
		"-map", "0:a:0", "-vn",
		"-c:a", "aac",
		"-b:a", hlsAudioBitrate,
		"-hls_time", strconv.Itoa(segmentSeconds),
		"-hls_playlist_type", "vod",
		"-hls_list_size", "0",
		"-hls_segment_filename", segmentPattern,
		"-hls_base_url", hlsBaseURL,
		"-f", "hls",
		outputM3U8,
	}
	cmd := exec.CommandContext(ctx, p.ffmpegPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	logger.Debug("执行 ffmpeg", logger.String("cmd", p.ffmpegPath+" "+strings.Join(args, " ")))
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("ffmpeg execution failed for %s: %w\nFFmpeg Error: %s", inputFile, err, stderr.String())
	}
	return duration, nil
}

// ffprobeOutput defines the structure for ffprobe JSON output.
type ffprobeOutput struct {
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// GetAudioDuration uses ffprobe to get the duration of an audio file in seconds.
func (p *FFmpegProcessor) GetAudioDuration(ctx context.Context, inputFile string) (float32, error) {
	cmd := exec.CommandContext(ctx, p.ffprobePath,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "json",
		inputFile,
	)
	var out bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("ffprobe execution failed for %s: %w\nFFprobe Error: %s", inputFile, err, stderr.String())
	}

	var probeData ffprobeOutput
	if err := json.Unmarshal(out.Bytes(), &probeData); err != nil {
		return 0, fmt.Errorf("failed to unmarshal ffprobe output for %s: %w\nFFprobe Output: %s", inputFile, err, out.String())
	}

	if probeData.Format.Duration == "" {
		return 0, fmt.Errorf("duration not found in ffprobe output for %s\nFFprobe Output: %s", inputFile, out.String())
	}

	duration, err := strconv.ParseFloat(probeData.Format.Duration, 32)
	if err != nil {
		return 0, fmt.Errorf("failed to parse duration string \"%s\" for %s: %w", probeData.Format.Duration, inputFile, err)
	}

	return float32(duration), nil
}
