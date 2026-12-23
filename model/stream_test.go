package model

import "testing"

// 这些路径已写进前端、数据库与 MinIO 对象键：格式本身就是契约，这里逐字锁定。
func TestStreamKeyPaths(t *testing.T) {
	cases := []struct {
		key                         StreamKey
		base, playlist, segmentPath string
	}{
		{NeteaseStream(186016), "/streams/netease/186016/", "/streams/netease/186016/playlist.m3u8", "streams/netease/186016/segment_000.ts"},
		{LocalStream(7), "/streams/7/", "/streams/7/playlist.m3u8", "streams/7/segment_000.ts"},
	}
	for _, c := range cases {
		if got := c.key.BaseURL(); got != c.base {
			t.Errorf("%+v BaseURL = %q, want %q", c.key, got, c.base)
		}
		if got := c.key.PlaylistURL(); got != c.playlist {
			t.Errorf("%+v PlaylistURL = %q, want %q", c.key, got, c.playlist)
		}
		if got := c.key.ObjectKey("segment_000.ts"); got != c.segmentPath {
			t.Errorf("%+v ObjectKey = %q, want %q", c.key, got, c.segmentPath)
		}
	}
}

// ParseStreamPath 是 URL 构造的逆运算：构造出的每个文件 URL 都能解析回原来的流与文件名。
func TestParseStreamPathRoundTrip(t *testing.T) {
	for _, key := range []StreamKey{NeteaseStream(186016), LocalStream(7)} {
		for _, file := range []string{StreamPlaylistName, "segment_012.ts"} {
			gotKey, gotFile, err := ParseStreamPath(key.BaseURL() + file)
			if err != nil || gotKey != key || gotFile != file {
				t.Errorf("ParseStreamPath(%q) = (%+v, %q, %v), want (%+v, %q, nil)", key.BaseURL()+file, gotKey, gotFile, err, key, file)
			}
		}
	}
	if _, _, err := ParseStreamPath("/streams/only-one-part"); err == nil {
		t.Error("缺少文件名的路径应报错")
	}
}
