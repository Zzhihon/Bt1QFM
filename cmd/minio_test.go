package cmd

import (
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
)

func objectsWithKeys(keys ...string) []minio.ObjectInfo {
	objects := make([]minio.ObjectInfo, len(keys))
	for i, key := range keys {
		objects[i] = minio.ObjectInfo{Key: key, Size: 1024 * 1024}
	}
	return objects
}

// 目录树里每个对象都出现在自己的目录下，目录只打印一次。原来 -r -p music/ 时 music/ 本身被跳过，
// 直接放在 music/ 下的文件一个也不打印
func TestWriteTreeShowsEveryObjectUnderItsDirectory(t *testing.T) {
	var out strings.Builder
	// music/ 与 empty/ 是目录占位对象（键以 / 结尾）：不打印成没有名字的文件，空目录不单独列出
	writeTree(&out, files(objectsWithKeys("music/b/2.mp3", "music/", "music/a.mp3", "music/b/1.mp3", "music/b.txt", "empty/")))

	want := `
目录结构:
📁 music/
  📄 a.mp3 (1.00 MB)
  📄 b.txt (1.00 MB)
  📁 b/
    📄 1.mp3 (1.00 MB)
    📄 2.mp3 (1.00 MB)
`
	if out.String() != want {
		t.Errorf("目录树:\n%s\n应为:\n%s", out.String(), want)
	}
}

// 按扩展名统计时只看文件名：目录名里的点不算扩展名；多的在前，个数相同按扩展名排，输出稳定。
// 目录占位对象 covers/ 不是文件，不算进“（无扩展名）”
func TestWriteTypeStatsCountsFileExtensions(t *testing.T) {
	var out strings.Builder
	writeTypeStats(&out, files(objectsWithKeys("streams/1/a.ts", "streams/1/b.ts", "streams/1/playlist.m3u8", "v1.2/README", "covers/", "covers/x.png")))

	want := `
文件类型统计:
.ts: 2 个文件
.m3u8: 1 个文件
.png: 1 个文件
（无扩展名）: 1 个文件
`
	if out.String() != want {
		t.Errorf("类型统计:\n%s\n应为:\n%s", out.String(), want)
	}
}
