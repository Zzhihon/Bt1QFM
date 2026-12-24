package room

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/internal/testrepo"
	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

// 预热的是前端真正会切到的那一首：规则必须与 PlayerContext.handleRoomStep 一致。
// 旧的轮询实现按 CurrentIndex 找当前歌曲，而房主上报写入的 CurrentIndex 恒为 0，所以总是预热歌单第二首。
func TestNextRoomSongMatchesFrontendRule(t *testing.T) {
	playlist := []cache.PlaylistItem{{SongID: "netease_1"}, {SongID: "local_1"}, {SongID: "2"}}
	local := func(id string) model.StreamKey { return model.StreamKey{ID: id} }
	netease := func(id string) model.StreamKey { return model.StreamKey{ID: id, Netease: true} }
	cases := []struct {
		current model.StreamKey
		want    string
	}{
		{local("1"), "2"},           // 本地歌 1 不是同号的网易云歌曲 1
		{netease("1"), "local_1"},   // 带前缀的网易云歌曲
		{netease("2"), "netease_1"}, // 不带前缀的是网易云歌曲；末尾循环到开头
		{local("2"), "netease_1"},   // 不在歌单里：第一首
	}
	for _, c := range cases {
		if got := nextRoomSong(playlist, c.current); got == nil || got.SongID != c.want {
			t.Errorf("nextRoomSong(%+v) = %+v, want %s", c.current, got, c.want)
		}
	}
	if got := nextRoomSong(nil, netease("1")); got != nil {
		t.Errorf("空歌单 nextRoomSong = %+v, want nil", got)
	}
}

// 房主上报的 songId 不带来源：预热按同一条上报的 hlsUrl 认出正在放的是本地歌 186016，预热它之后的那首；
// 上报里没有流地址时不知道在放哪首，不预热
func TestPreheatNextFindsCurrentSongByStream(t *testing.T) {
	testredis.Use(t, &cache.RedisClient)
	ctx := context.Background()
	roomID := fmt.Sprintf("preheat-%d", time.Now().UnixNano()) // CI 的 Redis 是共用的
	roomCache := cache.NewRoomCache()
	t.Cleanup(func() { roomCache.ClearRoom(ctx, roomID) })

	rooms := testrepo.NewRooms()
	rooms.AddRoom(roomID, 1, 10)
	h, _ := startHub(t, nil)
	requested := make(chan string, 8)
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, func(songID string) (string, error) {
		requested <- songID
		return "", errors.New("测试不下载")
	})
	m := NewRoomManager(rooms, roomCache, h, sp, nil)
	for _, songID := range []string{"netease_186016", "local_186016", "netease_186017"} {
		if _, err := m.AddSong(ctx, roomID, 1, &SongData{SongID: songID, Name: songID}); err != nil {
			t.Fatalf("AddSong(%s): %v", songID, err)
		}
	}
	report := func(hlsURL string) *MasterSyncData {
		return &MasterSyncData{SongID: "186016", HlsURL: hlsURL, Position: 7, Duration: 8000, IsPlaying: true}
	}

	m.preheatNext(ctx, roomID, report(""))
	select {
	case id := <-requested:
		t.Fatalf("上报里没有流地址时不应预热，实际预热了 %s", id)
	case <-time.After(300 * time.Millisecond):
	}

	m.preheatNext(ctx, roomID, report(model.LocalStream(186016).PlaylistURL()))
	expectRequest(t, requested, "186017")
	waitIdle(t, sp, "186017")
}

func TestNearEnd(t *testing.T) {
	cases := []struct {
		position, duration float64
		want               bool
	}{
		{100, 240, false},
		{210, 240, true},   // 剩余 30 秒
		{790, 1000, false}, // 剩余 210 秒、79%
		{800, 1000, true},  // 80%
		{10, 0, false},     // 时长未知
	}
	for _, c := range cases {
		if got := nearEnd(c.position, c.duration); got != c.want {
			t.Errorf("nearEnd(%v, %v) = %v, want %v", c.position, c.duration, got, c.want)
		}
	}
}

// 用真实的 StreamProcessor：上游地址请求被记录下来并返回错误，处理随即结束。
// 本地歌曲不预热；同一首歌只预热一次；正被点播处理时不算预热过，之后的上报还能再试。
func TestPreheatStartsEachNeteaseSongOnce(t *testing.T) {
	useUnreachableRedis(t)
	requested := make(chan string, 8)
	release := make(chan struct{})
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, func(songID string) (string, error) {
		requested <- songID
		<-release
		return "", errors.New("测试不下载")
	})
	p := newPreheater(sp)

	p.preheat(&cache.PlaylistItem{SongID: "local_7"})
	p.preheat(&cache.PlaylistItem{SongID: "netease_../../secret"})
	p.preheat(&cache.PlaylistItem{SongID: ""})
	select {
	case id := <-requested:
		t.Fatalf("本地歌曲与非数字 ID 不应预热: %q", id)
	case <-time.After(300 * time.Millisecond):
	}

	// 点播先占用了 186016：预热被拒绝
	if !sp.StartNetease("186016") {
		t.Fatal("点播应能开始处理")
	}
	expectRequest(t, requested, "186016")
	p.preheat(&cache.PlaylistItem{SongID: "netease_186016"})
	close(release)
	waitIdle(t, sp, "186016")

	// 点播那一轮结束（失败）后，下一次上报仍会预热
	p.preheat(&cache.PlaylistItem{SongID: "netease_186016"})
	expectRequest(t, requested, "186016")
	waitIdle(t, sp, "186016")

	// 已预热过：不再发起
	p.preheat(&cache.PlaylistItem{SongID: "186016"})
	select {
	case id := <-requested:
		t.Fatalf("同一首歌被重复预热: %s", id)
	case <-time.After(300 * time.Millisecond):
	}
}

// 当前歌还在转码时不预热：浏览器报的时长只是已转好的分片之和，看起来总是"快放完了"
func TestShouldPreheatWaitsForCurrentSongTranscode(t *testing.T) {
	useUnreachableRedis(t)
	release := make(chan struct{})
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, func(string) (string, error) {
		<-release
		return "", errors.New("测试不下载")
	})
	p := newPreheater(sp)
	nearEndReport := &MasterSyncData{SongID: "186016", Position: 7, Duration: 8000, IsPlaying: true}
	current := model.NeteaseStream(186016)

	if !sp.StartNetease("186016") {
		t.Fatal("应能开始处理当前歌")
	}
	if p.shouldPreheat(nearEndReport, current) {
		t.Fatal("当前歌转码中不应预热")
	}
	if !p.shouldPreheat(nearEndReport, model.LocalStream(186016)) {
		t.Fatal("在放的是本地歌 186016：同号的网易云歌曲在转码，不是当前歌在转码，应预热")
	}
	close(release)
	waitIdle(t, sp, "186016")

	if !p.shouldPreheat(nearEndReport, current) {
		t.Fatal("当前歌已转码且快放完时应预热")
	}
	if p.shouldPreheat(&MasterSyncData{SongID: "186016", Position: 7, Duration: 8000}, current) {
		t.Fatal("暂停时不应预热")
	}
	if p.shouldPreheat(&MasterSyncData{SongID: "186016", Position: 60, Duration: 240000, IsPlaying: true}, current) {
		t.Fatal("离结束还远时不应预热")
	}
}

func expectRequest(t *testing.T, requested <-chan string, want string) {
	t.Helper()
	select {
	case got := <-requested:
		if got != want {
			t.Fatalf("请求了 %s 的上游地址, want %s", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("没有为 %s 请求上游地址", want)
	}
}

// waitIdle 等网易云歌曲 songID 的处理结束
func waitIdle(t *testing.T, sp *audio.StreamProcessor, songID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for sp.IsProcessing(model.StreamKey{ID: songID, Netease: true}) {
		if time.Now().After(deadline) {
			t.Fatalf("%s 的处理没有结束", songID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 与 server/stream_handler_test.go 中的同名函数相同：测试辅助无法跨包共享，放进非测试代码会被 make go-dead 判为不可达。
func useUnreachableRedis(t *testing.T) {
	t.Helper()
	prev := cache.RedisClient
	cache.RedisClient = redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() {
		cache.RedisClient.Close()
		cache.RedisClient = prev
	})
}
