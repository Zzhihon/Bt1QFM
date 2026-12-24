package room

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/logger"
	"Bt1QFM/model"
)

// 预热：房主每次上报进度（master_report，播放中约 5 秒一次）时检查，当前歌快放完就提前下载并转码房间歌单里的下一首，
// 切歌时听众不必等待。只有网易云歌曲需要预热：本地上传在上传时已经转码。

const (
	preheatRemainingSeconds = 30.0             // 剩余不足 30 秒
	preheatProgress         = 0.8              // 或已播放 80%
	preheatRetryAfter       = 30 * time.Minute // 同一首歌在这段时间内只预热一次
)

// StreamPreparer 在后台准备网易云歌曲的流（实现：audio.StreamProcessor）
type StreamPreparer interface {
	// StartNetease 歌曲没有在处理时开始处理并返回 true；流已存在时后台任务直接结束
	StartNetease(songID string) bool
	// IsProcessing 报告该流是否正在下载或转码
	IsProcessing(key model.StreamKey) bool
}

// preheater 记录最近预热过的歌曲，避免同一首歌在每次上报时都去查一遍存储
type preheater struct {
	streams StreamPreparer

	mu      sync.Mutex
	started map[string]time.Time // 网易云歌曲 ID -> 开始预热的时间
}

func newPreheater(streams StreamPreparer) *preheater {
	return &preheater{streams: streams, started: make(map[string]time.Time)}
}

// preheatNext 当前歌快放完时预热房间歌单里的下一首。
// 上报的 songId 不带来源，当前歌按同一条上报的 hlsUrl 认：本地歌 N 与网易云歌曲 N 不是同一首
func (m *RoomManager) preheatNext(ctx context.Context, roomID string, report *MasterSyncData) {
	current, _, err := model.ParseStreamPath(report.HlsURL)
	if err != nil {
		return // 上报里没有流地址，不知道在放哪首
	}
	if !m.preheater.shouldPreheat(report, current) {
		return
	}
	playlist, err := m.GetPlaylist(ctx, roomID)
	if err != nil {
		logger.Warn("预热：读取房间歌单失败", logger.String("roomId", roomID), logger.ErrorField(err))
		return
	}
	if next := nextRoomSong(playlist, current); next != nil {
		m.preheater.preheat(next)
	}
}

// shouldPreheat 判断房主这次上报时是否该预热下一首；current 是上报里正在放的那首。
// 当前歌还在转码时，播放列表只列出已完成的分片，浏览器报的时长偏短，看起来"快放完了"；
// 等它转完再判断，也免得两首歌同时转码。
func (p *preheater) shouldPreheat(report *MasterSyncData, current model.StreamKey) bool {
	return report.IsPlaying &&
		!p.streams.IsProcessing(current) &&
		nearEnd(report.Position, float64(report.Duration)/1000)
}

// nearEnd 判断歌曲是否快放完；时长未知时为 false
func nearEnd(position, duration float64) bool {
	if duration <= 0 {
		return false
	}
	return duration-position <= preheatRemainingSeconds || position/duration >= preheatProgress
}

// nextRoomSong 返回房间歌单里 current 之后的一首，规则与前端 PlayerContext.handleRoomStep 相同：
// 按来源与 ID 认歌，首尾循环，当前歌曲不在歌单里时为第一首。
func nextRoomSong(playlist []cache.PlaylistItem, current model.StreamKey) *cache.PlaylistItem {
	if len(playlist) == 0 {
		return nil
	}
	index := slices.IndexFunc(playlist, func(item cache.PlaylistItem) bool {
		return roomSongStream(item.SongID) == current
	})
	return &playlist[(index+1)%len(playlist)]
}

// roomSongStream 是房间歌单的 SongID 对应的流："local_<id>" 为本地上传，"netease_<id>" 与不带前缀的为网易云。
// 与前端 utils/stream.ts 的 parseRoomSongId 相同。
func roomSongStream(songID string) model.StreamKey {
	if id, ok := strings.CutPrefix(songID, "local_"); ok {
		return model.StreamKey{ID: id}
	}
	return model.StreamKey{ID: strings.TrimPrefix(songID, "netease_"), Netease: true}
}

// isDigits 判断 s 是否为非空的十进制数字串
func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// preheat 开始准备 song；本地歌曲与近期预热过的歌曲直接跳过。
// SongID 由客户端提交且会被拼进存储路径，网易云歌曲 ID 只能是数字。
func (p *preheater) preheat(song *cache.PlaylistItem) {
	stream := roomSongStream(song.SongID)
	if !stream.Netease || !isDigits(stream.ID) {
		return
	}
	id := stream.ID

	now := time.Now()
	p.mu.Lock()
	if at, ok := p.started[id]; ok && now.Sub(at) < preheatRetryAfter {
		p.mu.Unlock()
		return
	}
	for songID, at := range p.started {
		if now.Sub(at) >= preheatRetryAfter {
			delete(p.started, songID)
		}
	}
	p.started[id] = now
	p.mu.Unlock()

	if !p.streams.StartNetease(id) {
		// 正被点播处理：不算预热过，那一轮若失败，下次上报还能重试
		p.mu.Lock()
		delete(p.started, id)
		p.mu.Unlock()
		return
	}
	logger.Info("开始预热歌曲", logger.String("songId", id), logger.String("name", song.Name))
}
