package cache

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

// useRealRedis 让 RedisClient 指向真实 Redis：优先用 TEST_REDIS_ADDR（CI 的服务容器），
// 否则在随机端口启动本机 redis-server，都没有则 Skip（ADR 0001）。
func useRealRedis(t *testing.T) {
	t.Helper()
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		addr = startRedisServer(t)
	}
	prev := RedisClient
	RedisClient = redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() {
		RedisClient.Close()
		RedisClient = prev
	})
	if err := RedisClient.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("连接 Redis %s 失败: %v", addr, err)
	}
}

func startRedisServer(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("需要真实 Redis：未设置 TEST_REDIS_ADDR，本机也没有 redis-server")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("分配端口失败: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	cmd := exec.Command(bin, "--port", strconv.Itoa(port), "--bind", "127.0.0.1", "--save", "", "--appendonly", "no")
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动 redis-server 失败: %v", err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return addr
		}
		if time.Now().After(deadline) {
			t.Fatalf("redis-server 在 %s 上 5 秒内没有就绪: %v", addr, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func playlistTitles(t *testing.T, ctx context.Context, userID int64) []string {
	t.Helper()
	items, err := GetPlaylist(ctx, userID)
	if err != nil {
		t.Fatalf("GetPlaylist: %v", err)
	}
	titles := make([]string, 0, len(items))
	for _, item := range items {
		titles = append(titles, item.Title)
	}
	return titles
}

// 本地曲目与网易云歌曲的 ID 可能相同：删除时来源与 ID 都要对上，不能删掉另一首
func TestRemoveTrackFromPlaylistMatchesSourceAndID(t *testing.T) {
	useRealRedis(t)
	ctx := context.Background()
	userID := time.Now().UnixNano() // CI 的 Redis 是共用的，用不会与别的测试撞上的用户
	t.Cleanup(func() { RedisClient.Del(ctx, GetPlaylistKey(userID)) })

	for _, item := range []PlaylistItem{
		{TrackID: 5, Title: "local-5"},
		{NeteaseID: 5, Title: "netease-5"},
		{TrackID: 7, Title: "local-7"},
	} {
		if err := AddTrackToPlaylist(ctx, userID, item); err != nil {
			t.Fatalf("AddTrackToPlaylist(%s): %v", item.Title, err)
		}
	}

	if err := RemoveTrackFromPlaylist(ctx, userID, model.NeteaseStream(5)); err != nil {
		t.Fatalf("删除网易云歌曲 5: %v", err)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[local-5 local-7]" {
		t.Fatalf("删除网易云歌曲 5 后应剩 [local-5 local-7]，实际 %s", got)
	}

	if err := RemoveTrackFromPlaylist(ctx, userID, model.NeteaseStream(5)); err == nil {
		t.Fatal("网易云歌曲 5 已不在列表里，再删应报错，而不是删掉本地曲目 5")
	}

	if err := RemoveTrackFromPlaylist(ctx, userID, model.LocalStream(5)); err != nil {
		t.Fatalf("删除本地曲目 5: %v", err)
	}
	if got := fmt.Sprint(playlistTitles(t, ctx, userID)); got != "[local-7]" {
		t.Fatalf("删除本地曲目 5 后应剩 [local-7]，实际 %s", got)
	}
}

// 旧数据的成员 JSON 带着现在已没有的字段：按解析后重新序列化的字节删不到，要按存的原样删
func TestRemoveTrackFromPlaylistRemovesLegacyMember(t *testing.T) {
	useRealRedis(t)
	ctx := context.Background()
	userID := time.Now().UnixNano()
	key := GetPlaylistKey(userID)
	t.Cleanup(func() { RedisClient.Del(ctx, key) })

	legacy := `{"neteaseId":9,"title":"legacy-9","artist":"e2e","hlsPlaylistUrl":"/streams/netease/9/playlist.m3u8","position":0}`
	if err := RedisClient.ZAdd(ctx, key, &redis.Z{Score: 0, Member: legacy}).Err(); err != nil {
		t.Fatalf("写入旧数据: %v", err)
	}

	if err := RemoveTrackFromPlaylist(ctx, userID, model.NeteaseStream(9)); err != nil {
		t.Fatalf("删除旧数据里的网易云歌曲 9: %v", err)
	}
	if got := playlistTitles(t, ctx, userID); len(got) != 0 {
		t.Fatalf("删除后列表应为空，实际 %v", got)
	}
}
