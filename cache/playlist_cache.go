package cache

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"Bt1QFM/model"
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

// ErrAlreadyInPlaylist 表示要加的歌（来源与 ID 都相同）已经在播放列表里
var ErrAlreadyInPlaylist = errors.New("track already in playlist")

// AddTrackToPlaylist 把 item 加到用户播放列表的最后；同一首（来源与 ID 都相同）已经在列表里时不改动，
// 返回 ErrAlreadyInPlaylist。见 AddTracksToPlaylist
func AddTrackToPlaylist(ctx context.Context, userID int64, item PlaylistItem) error {
	added, err := AddTracksToPlaylist(ctx, userID, []PlaylistItem{item})
	if err == nil && !added[0] {
		return ErrAlreadyInPlaylist
	}
	return err
}

// AddTracksToPlaylist 按顺序把 items 加到用户播放列表的最后，返回每一首是否真的加了：
// 同一首（来源与 ID 都相同）已经在列表里、或在 items 里排在前面的已经加过时跳过，记为 false。
// 查重与写入在一个事务里：两个标签页、快速双击或重复的批量添加同时到达也只留一份。
// 原来不查重，读出列表算好位置后直接 ZAdd，再加一次就多一份；批量添加原来逐首各走一次事务
func AddTracksToPlaylist(ctx context.Context, userID int64, items []PlaylistItem) ([]bool, error) {
	store := personalPlaylist(userID)
	store.ttl = personalPlaylistTTL
	var added []bool
	_, err := store.update(ctx, func(current []PlaylistItem) ([]PlaylistItem, error) {
		// 事务冲突时这个函数会重跑：每次从头算
		added = make([]bool, len(items))
		listed := make(map[model.StreamKey]bool, len(current)+len(items))
		for _, existing := range current {
			listed[playlistItemStream(existing)] = true
		}
		next := current
		for i, item := range items {
			stream := playlistItemStream(item)
			if listed[stream] {
				continue
			}
			listed[stream] = true
			added[i] = true
			next = append(next, item)
		}
		if len(next) == len(current) {
			return nil, errNothingToAdd
		}
		return next, nil
	})
	if errors.Is(err, errNothingToAdd) {
		return added, nil
	}
	return added, err
}

// errNothingToAdd 让 AddTracksToPlaylist 在每一首都已在列表里时不写 Redis（不重设过期时间，与原来单首加歌时一致）
var errNothingToAdd = errors.New("nothing to add")

// playlistItemStream 是个人播放列表里一项对应的流：有网易云 ID 的是网易云歌曲，否则是本地曲目
// （与加入播放列表、返回播放列表时的判断一致）
func playlistItemStream(item PlaylistItem) model.StreamKey {
	if item.NeteaseID != 0 {
		return model.NeteaseStream(item.NeteaseID)
	}
	return model.LocalStream(item.TrackID)
}

// ErrNotInPlaylist 表示要移动的歌不在播放列表里
var ErrNotInPlaylist = errors.New("track not found in playlist")

// PurgeFromPlaylist 从用户的播放列表里删掉 stream 的每一项：来源与 ID 都要相同（本地曲目与网易云歌曲的 ID 可能相同）。
// 列表里可能有重复（批次 167 之前服务端加歌不去重，两个标签页各加一次就有两份，24 小时过期前还在），前端按“删掉所有副本”算出删除后的列表；
// 不在列表里时什么也不做（别的标签页刚删过）。用户从播放列表删歌、曲目从曲库删除都用它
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
			return nil, ErrNotInPlaylist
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
