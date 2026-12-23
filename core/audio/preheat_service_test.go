package audio

import (
	"testing"

	"Bt1QFM/cache"
	"Bt1QFM/config"
)

// 房间歌单的 SongID 由前端写成 "netease_<id>" / "local_<id>"：带前缀原样交给网易云会解析失败，房间预热就永远不生效。
func TestNeteaseSongID(t *testing.T) {
	cases := []struct {
		name   string
		song   cache.PlaylistItem
		wantID string
		wantOK bool
	}{
		{"用户歌单的网易云 ID", cache.PlaylistItem{NeteaseID: 186016}, "186016", true},
		{"房间歌单带前缀", cache.PlaylistItem{SongID: "netease_186016"}, "186016", true},
		{"房间歌单无前缀", cache.PlaylistItem{SongID: "186016"}, "186016", true},
		{"房间歌单的本地歌曲", cache.PlaylistItem{SongID: "local_7"}, "", false},
		{"用户歌单的本地歌曲", cache.PlaylistItem{TrackID: 7}, "", false},
		{"空条目", cache.PlaylistItem{}, "", false},
	}
	for _, c := range cases {
		id, ok := neteaseSongID(&c.song)
		if id != c.wantID || ok != c.wantOK {
			t.Errorf("%s: neteaseSongID = (%q, %v), want (%q, %v)", c.name, id, ok, c.wantID, c.wantOK)
		}
	}
}

// 歌曲正被点播处理时，预热不能把它记成"已尝试"：那一轮若失败，30 分钟内都不会再预热。
func TestPreheatRetriesSongBusyWithOnDemandProcessing(t *testing.T) {
	sp := NewStreamProcessor(&config.Config{}, nil)
	ps := NewPreheatService(sp, nil)
	if !sp.locks.tryLock("186016", true) {
		t.Fatal("空表应能占用")
	}

	ps.preheat(&cache.PlaylistItem{SongID: "netease_186016"}, "room:test")

	ps.preheatMu.Lock()
	defer ps.preheatMu.Unlock()
	if ps.preheatedSongs["186016"] {
		t.Fatal("处理中被拒绝的预热不应记为已尝试")
	}
}
