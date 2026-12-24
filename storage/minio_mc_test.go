package storage_test

import (
	"slices"
	"strings"
	"testing"

	"Bt1QFM/internal/testminio"
	"Bt1QFM/storage"
)

// 删除目录 streams/1 只删它下面的对象，不碰 streams/10、streams/123：原来按原样当前缀，三个目录一起删掉
func TestDeleteDirectoryKeepsSiblingsWithSamePrefix(t *testing.T) {
	cfg := testminio.Use(t)
	for _, key := range []string{"streams/1/playlist.m3u8", "streams/1/segment_000.ts", "streams/10/playlist.m3u8", "streams/123/playlist.m3u8"} {
		testminio.Put(t, key, []byte("x"), "application/octet-stream")
	}
	client, err := storage.NewMinioClient(cfg.MinioEndpoint, cfg.MinioAccessKey, cfg.MinioSecretKey, cfg.MinioBucket, cfg.MinioUseSSL)
	if err != nil {
		t.Fatal(err)
	}

	deleted, err := client.DeleteDirectory("streams/1")
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Errorf("删除 streams/1 应删 2 个对象，返回 %d", deleted)
	}
	for key, kept := range map[string]bool{
		"streams/1/playlist.m3u8":   false,
		"streams/1/segment_000.ts":  false,
		"streams/10/playlist.m3u8":  true,
		"streams/123/playlist.m3u8": true,
	} {
		if _, ok := testminio.Read(t, key); ok != kept {
			t.Errorf("%s 在删除 streams/1 后存在 = %v，应为 %v", key, ok, kept)
		}
	}
	if _, err := client.DeleteDirectory(""); err == nil {
		t.Error("空目录名应被拒绝，而不是删整个桶")
	}
}

// Objects 列出前缀下的全部对象，子目录里的也在内。原来命令行列文件不递归、也不看 -p，只列得到桶顶层。
// 键都放在以测试名开头的目录下：TEST_MINIO_ENDPOINT 指向共用的 MinIO 时，别的测试留下的对象不影响结果
func TestObjectsListsNestedObjectsUnderPrefix(t *testing.T) {
	cfg := testminio.Use(t)
	root := t.Name() + "/"
	for _, key := range []string{"streams/1/playlist.m3u8", "streams/1/hls/segment_000.ts", "streams/10/playlist.m3u8", "covers/a.png"} {
		testminio.Put(t, root+key, []byte("x"), "application/octet-stream")
	}
	client, err := storage.NewMinioClient(cfg.MinioEndpoint, cfg.MinioAccessKey, cfg.MinioSecretKey, cfg.MinioBucket, cfg.MinioUseSSL)
	if err != nil {
		t.Fatal(err)
	}

	for prefix, want := range map[string][]string{
		"streams/1/": {"streams/1/hls/segment_000.ts", "streams/1/playlist.m3u8"},
		"":           {"covers/a.png", "streams/1/hls/segment_000.ts", "streams/1/playlist.m3u8", "streams/10/playlist.m3u8"},
	} {
		objects, err := client.Objects(root + prefix)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, object := range objects {
			keys = append(keys, strings.TrimPrefix(object.Key, root))
		}
		if !slices.Equal(keys, want) {
			t.Errorf("Objects(%q) = %v，应为 %v", root+prefix, keys, want)
		}
	}
}
