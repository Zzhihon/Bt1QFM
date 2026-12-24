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
