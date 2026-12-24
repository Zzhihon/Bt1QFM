package audio

import (
	"context"
	"os"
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
