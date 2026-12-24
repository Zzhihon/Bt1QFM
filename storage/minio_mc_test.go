package storage_test

import (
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

	if err := client.DeleteDirectory("streams/1"); err != nil {
		t.Fatal(err)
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
	if err := client.DeleteDirectory(""); err == nil {
		t.Error("空目录名应被拒绝，而不是删整个桶")
	}
}
