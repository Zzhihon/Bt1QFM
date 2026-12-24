// Package testenv 定下测试缺少外部依赖（redis-server、ffmpeg、minio 等）时怎么办。只供测试使用。
package testenv

import (
	"os"
	"testing"
)

// SkipUnlessCI 在本机缺少依赖时跳过测试。CI 中改为失败：CI 本该装齐依赖，缺了就说明依赖它的测试被悄悄关掉了。
func SkipUnlessCI(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatalf("%s：CI 中缺少依赖必须失败，否则依赖它的测试会被悄悄跳过", reason)
	}
	t.Skip(reason)
}
