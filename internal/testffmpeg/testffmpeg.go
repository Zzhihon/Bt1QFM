// Package testffmpeg 给需要真实 ffmpeg 的测试找到 ffmpeg 并生成测试音频。只供测试使用。
package testffmpeg

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"Bt1QFM/internal/testenv"
)

// Require 返回 ffmpeg 的路径；流水线还要用 ffprobe，两者缺一个就不能测（testenv.SkipUnlessCI）。
func Require(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		testenv.SkipUnlessCI(t, "未安装 ffmpeg")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		testenv.SkipUnlessCI(t, "未安装 ffprobe")
	}
	return path
}

// SineWave 在测试的临时目录里生成一段 seconds 秒、440Hz 的双声道音频，返回文件路径。
// ext 决定格式（".wav"、".mp3"、".flac"、".aac"、".m4a"……），由 ffmpeg 按扩展名选封装与编码。
func SineWave(t *testing.T, ffmpegPath string, seconds int, ext string) string {
	t.Helper()
	input := filepath.Join(t.TempDir(), "sine"+ext)
	src := fmt.Sprintf("sine=frequency=440:duration=%d", seconds)
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-f", "lavfi", "-i", src, "-ac", "2", input).CombinedOutput(); err != nil {
		t.Fatalf("生成测试音频失败: %v\n%s", err, out)
	}
	return input
}

// SineWaveWithCover 与 SineWave 相同，另外嵌一张封面图（attached_pic）：上传的 MP3、FLAC 常带封面，
// ffmpeg 把它当成一路视频流。ext 取 ".mp3" 或 ".flac"
func SineWaveWithCover(t *testing.T, ffmpegPath string, seconds int, ext string) string {
	t.Helper()
	dir := t.TempDir()
	cover := filepath.Join(dir, "cover.png")
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-f", "lavfi", "-i", "color=c=red:s=64x64", "-frames:v", "1", cover).CombinedOutput(); err != nil {
		t.Fatalf("生成封面失败: %v\n%s", err, out)
	}
	input := filepath.Join(dir, "sine-cover"+ext)
	args := []string{"-v", "error", "-i", SineWave(t, ffmpegPath, seconds, ext), "-i", cover,
		"-map", "0:a", "-map", "1:v", "-c:a", "copy", "-c:v", "mjpeg", "-disposition:v", "attached_pic", input}
	if out, err := exec.Command(ffmpegPath, args...).CombinedOutput(); err != nil {
		t.Fatalf("嵌入封面失败: %v\n%s", err, out)
	}
	return input
}
