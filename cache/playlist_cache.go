package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"Bt1QFM/model"

	"github.com/go-redis/redis/v8"
)

// PlaylistItem 表示播放列表中的一个项目
type PlaylistItem struct {
	TrackID   int64  `json:"trackId,omitempty"`   // 本地音乐ID
	NeteaseID int64  `json:"neteaseId,omitempty"` // 网易云音乐ID
	SongID    string `json:"songId,omitempty"`    // 通用歌曲ID（房间歌单用）
	Title     string `json:"title"`
	Name      string `json:"name,omitempty"` // 歌曲名称（房间歌单用）
	Artist    string `json:"artist"`
	Album     string `json:"album,omitempty"`
	Cover     string `json:"cover,omitempty"`    // 封面URL
	Duration  int    `json:"duration,omitempty"` // 时长（秒）
	Source    string `json:"source,omitempty"`   // 来源：local, netease
	Position  int    `json:"position"`           // 在播放列表中的位置
	AddedBy   int64  `json:"addedBy,omitempty"`  // 添加者ID
	AddedAt   int64  `json:"addedAt,omitempty"`  // 添加时间戳
}

// GetPlaylistKey 根据用户ID生成播放列表的Redis键
func GetPlaylistKey(userID int64) string {
	return fmt.Sprintf("playlist:%d", userID)
}

// personalPlaylistTTL 是加歌与整体替换（ReplacePlaylist）时设的过期时间
const personalPlaylistTTL = 24 * time.Hour

// personalPlaylist 是用户的个人播放列表；删歌、移动、打乱时整体重写，不设过期时间（与改动前一致，见 T-DB-03）
func personalPlaylist(userID int64) playlistStore {
	return playlistStore{client: RedisClient, key: GetPlaylistKey(userID)}
}

// ReplacePlaylist 用 items 整体替换用户的播放列表，位置按 items 的顺序从 0 编号。
// 一个事务写完，读播放列表的请求看不到写了一半的列表；过期时间与加歌时一样
func ReplacePlaylist(ctx context.Context, userID int64, items []PlaylistItem) error {
	store := personalPlaylist(userID)
	store.ttl = personalPlaylistTTL
	_, err := store.update(ctx, func([]PlaylistItem) ([]PlaylistItem, error) { return items, nil })
	return err
}

// AddTrackToPlaylist 将歌曲添加到用户的播放列表中
func AddTrackToPlaylist(ctx context.Context, userID int64, item PlaylistItem) error {
	if RedisClient == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	playlistKey := GetPlaylistKey(userID)

	items, err := GetPlaylist(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to get current playlist: %w", err)
	}

	// 新歌排在最后：位置是现有最大位置加 1，空列表从 0 开始
	item.Position = 0
	for _, existing := range items {
		item.Position = max(item.Position, existing.Position+1)
	}

	// 将项目转换为JSON
	itemJSON, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("failed to marshal playlist item: %w", err)
	}

	// 使用有序集合来存储播放列表项目，分数为项目位置
	err = RedisClient.ZAdd(ctx, playlistKey, &redis.Z{
		Score:  float64(item.Position),
		Member: itemJSON,
	}).Err()

	if err != nil {
		return fmt.Errorf("failed to add track to playlist: %w", err)
	}

	err = RedisClient.Expire(ctx, playlistKey, personalPlaylistTTL).Err()
	if err != nil {
		return fmt.Errorf("failed to set playlist expiration: %w", err)
	}

	return nil
}

// playlistItemStream 是个人播放列表里一项对应的流：有网易云 ID 的是网易云歌曲，否则是本地曲目
// （与加入播放列表、返回播放列表时的判断一致）
func playlistItemStream(item PlaylistItem) model.StreamKey {
	if item.NeteaseID != 0 {
		return model.NeteaseStream(item.NeteaseID)
	}
	return model.LocalStream(item.TrackID)
}

// errNotInPlaylist 表示要删除或移动的歌不在播放列表里
var errNotInPlaylist = errors.New("track not found in playlist")

// RemoveTrackFromPlaylist 从用户的播放列表中删除 stream 指定的歌曲：来源与 ID 都要相同，
// 本地曲目与网易云歌曲的 ID 可能相同
func RemoveTrackFromPlaylist(ctx context.Context, userID int64, stream model.StreamKey) error {
	_, err := personalPlaylist(userID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		i := slices.IndexFunc(items, func(item PlaylistItem) bool { return playlistItemStream(item) == stream })
		if i < 0 {
			return nil, errNotInPlaylist
		}
		return slices.Delete(items, i, i+1), nil
	})
	return err
}

// PurgeFromPlaylist 从用户的播放列表里删掉 stream 的每一项（列表里可能有重复：服务端加歌不去重，
// 两个标签页各加一次就有两份）；不在列表里时什么也不做。用于曲目从曲库删除时
func PurgeFromPlaylist(ctx context.Context, userID int64, stream model.StreamKey) error {
	_, err := personalPlaylist(userID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		return slices.DeleteFunc(items, func(item PlaylistItem) bool { return playlistItemStream(item) == stream }), nil
	})
	return err
}

// MovePlaylistItem 把 stream 指定的歌移到第 to 首（从 0 起），其余歌的先后不变。按来源与 ID 找歌，
// 期间列表被别的请求改过也不会移错歌；to 超出列表时移到最后
func MovePlaylistItem(ctx context.Context, userID int64, stream model.StreamKey, to int) error {
	_, err := personalPlaylist(userID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		i := slices.IndexFunc(items, func(item PlaylistItem) bool { return playlistItemStream(item) == stream })
		if i < 0 {
			return nil, errNotInPlaylist
		}
		item := items[i]
		items = slices.Delete(items, i, i+1)
		return slices.Insert(items, min(to, len(items)), item), nil
	})
	return err
}

// GetPlaylist 获取用户的整个播放列表，按播放顺序
func GetPlaylist(ctx context.Context, userID int64) ([]PlaylistItem, error) {
	return personalPlaylist(userID).read(ctx)
}

// ClearPlaylist 清空用户的播放列表
func ClearPlaylist(ctx context.Context, userID int64) error {
	if RedisClient == nil {
		return fmt.Errorf("Redis client not initialized")
	}

	playlistKey := GetPlaylistKey(userID)
	err := RedisClient.Del(ctx, playlistKey).Err()
	if err != nil {
		return fmt.Errorf("failed to clear playlist: %w", err)
	}

	return nil
}

// ShufflePlaylist 随机打乱用户的播放列表。打乱的是播放列表项本身：
// 本地曲目与网易云歌曲的 ID 可能相同，不能按 ID 找回原来的项
func ShufflePlaylist(ctx context.Context, userID int64) error {
	_, err := personalPlaylist(userID).update(ctx, func(items []PlaylistItem) ([]PlaylistItem, error) {
		rand.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
		return items, nil
	})
	return err
}
