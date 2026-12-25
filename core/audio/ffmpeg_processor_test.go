package audio

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"Bt1QFM/internal/testffmpeg"
)

// 回归：带内嵌封面的音频。ffmpeg 默认把封面也当成一路视频编码进 HLS，分片只能在视频关键帧处切开：
// 整首歌落在一个分片里（播放列表写 #EXT-X-TARGETDURATION:0、#EXTINF:0.000011），渐进式播放要等转码结束才能开播
func TestProcessToHLSIgnoresEmbeddedCoverArt(t *testing.T) {
	ffmpegPath := testffmpeg.Require(t)
	for _, ext := range []string{".mp3", ".flac"} {
		t.Run(ext, func(t *testing.T) {
			out := t.TempDir()
			playlist := filepath.Join(out, "playlist.m3u8")
			input := testffmpeg.SineWaveWithCover(t, ffmpegPath, 20, ext)
			if _, err := NewFFmpegProcessor(ffmpegPath).ProcessToHLS(context.Background(), input, playlist, filepath.Join(out, "segment_%03d.ts"), "/streams/1/", 4); err != nil {
				t.Fatal(err)
			}
			segments, _ := filepath.Glob(filepath.Join(out, "segment_*.ts"))
			raw, err := os.ReadFile(playlist)
			if err != nil {
				t.Fatal(err)
			}
			if len(segments) < 5 || !strings.Contains(string(raw), "#EXT-X-TARGETDURATION:4") {
				t.Fatalf("20 秒音频按 4 秒切应有 5 个以上分片，实际 %d 个；播放列表：\n%s", len(segments), raw)
			}
		})
	}
}

// 配置的是 /某目录/ffmpeg/bin/ffmpeg 这样目录名里也带 ffmpeg 的路径时，时长仍由同一目录下的 ffprobe 取得。
// 原来对整条路径替换第一处 ffmpeg，得到 /某目录/ffprobe/bin/ffmpeg，探测失败，上传的时长都是 0（T-AUD-08）
func TestDurationProbeSitsBesideTheConfiguredBinary(t *testing.T) {
	ffmpegPath := testffmpeg.Require(t)
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "ffmpeg", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"ffmpeg": ffmpegPath, "ffprobe": ffprobePath} {
		if err := os.Symlink(target, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}

	input := testffmpeg.SineWave(t, ffmpegPath, 3, ".wav")
	duration, err := NewFFmpegProcessor(filepath.Join(bin, "ffmpeg")).GetAudioDuration(context.Background(), input)
	if err != nil {
		t.Fatalf("应调用 %s 取时长：%v", filepath.Join(bin, "ffprobe"), err)
	}
	if duration < 2.9 || duration > 3.1 {
		t.Errorf("3 秒的音频时长应约为 3，实际 %v", duration)
	}
}
