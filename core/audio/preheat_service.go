package audio

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/logger"
)

// PreheatService 预热服务
// 监控当前歌曲播放进度，在即将结束时让 StreamProcessor 提前准备下一首歌曲
type PreheatService struct {
	streamProcessor *StreamProcessor
	roomCache       *cache.RoomCache

	// 已尝试预热的歌曲 ID：每首歌在 PreheatCacheTTL 内只尝试一次，避免每个监控周期重复发起
	preheatMu      sync.Mutex
	preheatedSongs map[string]bool

	// 控制
	stopChan chan struct{}
	wg       sync.WaitGroup
}

// PreheatConfig 预热配置
type PreheatConfig struct {
	// 预热触发条件：剩余时间（秒）
	TriggerRemainingSeconds float64
	// 预热触发条件：播放进度百分比（0-1）
	TriggerProgressPercent float64
	// 监控间隔
	MonitorInterval time.Duration
	// 预热缓存过期时间
	PreheatCacheTTL time.Duration
}

// DefaultPreheatConfig 默认预热配置
var DefaultPreheatConfig = PreheatConfig{
	TriggerRemainingSeconds: 30.0, // 剩余 30 秒触发预热
	TriggerProgressPercent:  0.8,  // 或者播放到 80% 触发预热
	MonitorInterval:         5 * time.Second,
	PreheatCacheTTL:         30 * time.Minute,
}

// NewPreheatService 创建预热服务
func NewPreheatService(streamProcessor *StreamProcessor, roomCache *cache.RoomCache) *PreheatService {
	return &PreheatService{
		streamProcessor: streamProcessor,
		roomCache:       roomCache,
		preheatedSongs:  make(map[string]bool),
		stopChan:        make(chan struct{}),
	}
}

// Start 启动预热服务
func (ps *PreheatService) Start() {
	logger.Info("预热服务启动")

	ps.wg.Add(1)
	go ps.monitorPlayback()
}

// Stop 停止预热服务
func (ps *PreheatService) Stop() {
	logger.Info("预热服务停止中...")
	close(ps.stopChan)
	ps.wg.Wait()
	logger.Info("预热服务已停止")
}

// monitorPlayback 监控所有活跃播放的状态（房间和用户）
func (ps *PreheatService) monitorPlayback() {
	defer ps.wg.Done()

	ticker := time.NewTicker(DefaultPreheatConfig.MonitorInterval)
	defer ticker.Stop()

	// 定期清理过期的预热缓存
	cleanupTicker := time.NewTicker(DefaultPreheatConfig.PreheatCacheTTL)
	defer cleanupTicker.Stop()

	for {
		select {
		case <-ps.stopChan:
			return
		case <-ticker.C:
			ps.checkAllRooms()
			ps.checkAllUsers()
		case <-cleanupTicker.C:
			ps.cleanupPreheatCache()
		}
	}
}

// checkAllRooms 检查所有房间的播放状态
func (ps *PreheatService) checkAllRooms() {
	ctx := context.Background()

	// 获取所有活跃房间（这里简化处理，实际可能需要从数据库或缓存获取活跃房间列表）
	// 暂时通过 Redis 扫描 room:*:playback 来获取活跃房间
	rooms := ps.getActiveRooms(ctx)

	for _, roomID := range rooms {
		ps.checkRoomPlayback(ctx, roomID)
	}
}

// getActiveRooms 获取活跃房间列表
func (ps *PreheatService) getActiveRooms(ctx context.Context) []string {
	// 简化实现：扫描 Redis 中的房间播放状态
	// 实际生产环境可能需要维护一个活跃房间列表
	client := cache.RedisClient
	if client == nil {
		return nil
	}

	// 使用 SCAN 查找所有房间播放状态键
	var rooms []string
	var cursor uint64 = 0

	for {
		keys, nextCursor, err := client.Scan(ctx, cursor, "room:*:playback", 100).Result()
		if err != nil {
			break
		}

		for _, key := range keys {
			// 从 key 中提取 roomID: room:{roomID}:playback
			if len(key) > 19 { // "room:" + "roomID" + ":playback"
				roomID := key[5 : len(key)-9] // 提取 roomID
				rooms = append(rooms, roomID)
			}
		}

		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}

	return rooms
}

// checkRoomPlayback 检查单个房间的播放状态
func (ps *PreheatService) checkRoomPlayback(ctx context.Context, roomID string) {
	// 获取当前播放状态
	playbackState, err := ps.roomCache.GetPlaybackState(ctx, roomID)
	if err != nil || playbackState == nil {
		return
	}

	// 检查是否正在播放
	if !playbackState.IsPlaying {
		return
	}

	// 获取房间歌单
	playlist, err := ps.roomCache.GetRoomPlaylist(ctx, roomID)
	if err != nil || len(playlist) == 0 {
		return
	}

	// 获取当前歌曲
	currentIndex := playbackState.CurrentIndex
	if currentIndex < 0 || currentIndex >= len(playlist) {
		return
	}

	currentSong := playlist[currentIndex]
	currentDuration := float64(currentSong.Duration)
	currentPosition := playbackState.Position

	// 检查是否需要预热
	if currentDuration <= 0 {
		return
	}

	remainingSeconds := currentDuration - currentPosition
	progressPercent := currentPosition / currentDuration

	shouldPreheat := remainingSeconds <= DefaultPreheatConfig.TriggerRemainingSeconds ||
		progressPercent >= DefaultPreheatConfig.TriggerProgressPercent

	if !shouldPreheat {
		return
	}

	// 获取下一首歌
	nextIndex := currentIndex + 1
	if nextIndex >= len(playlist) {
		// 如果是最后一首，可能需要循环播放，这里暂时跳过
		return
	}

	ps.preheat(&playlist[nextIndex], "room:"+roomID)
}

// preheat 让 StreamProcessor 提前准备即将播放的歌曲；owner 标明是哪个房间或用户的下一首（仅用于日志）。
// 只有网易云歌曲需要预热：本地上传在上传时已经转码；流已存在时 StartNetease 会直接结束。
func (ps *PreheatService) preheat(song *cache.PlaylistItem, owner string) {
	songID, ok := neteaseSongID(song)
	if !ok {
		return
	}

	ps.preheatMu.Lock()
	tried := ps.preheatedSongs[songID]
	ps.preheatedSongs[songID] = true
	ps.preheatMu.Unlock()
	if tried {
		return
	}

	if !ps.streamProcessor.StartNetease(songID) {
		// 正被点播处理：不算尝试过，那一轮若失败，下个监控周期还能重试
		ps.preheatMu.Lock()
		delete(ps.preheatedSongs, songID)
		ps.preheatMu.Unlock()
		return
	}
	logger.Info("开始预热歌曲", logger.String("owner", owner), logger.String("songId", songID), logger.String("title", song.Title))
}

// neteaseSongID 返回播放列表项对应的网易云歌曲 ID；本地歌曲返回 false。
// 房间歌单的 SongID 由前端写成 "netease_<id>" / "local_<id>"；不带前缀的按网易云 ID 处理。
func neteaseSongID(song *cache.PlaylistItem) (string, bool) {
	switch {
	case song.NeteaseID != 0:
		return strconv.FormatInt(song.NeteaseID, 10), true
	case strings.HasPrefix(song.SongID, "local_"):
		return "", false
	case song.SongID != "":
		return strings.TrimPrefix(song.SongID, "netease_"), true
	default:
		return "", false
	}
}

// cleanupPreheatCache 清理预热缓存
func (ps *PreheatService) cleanupPreheatCache() {
	ps.preheatMu.Lock()
	defer ps.preheatMu.Unlock()

	// 简单清空，让下次需要时重新判断
	ps.preheatedSongs = make(map[string]bool)

	logger.Debug("预热缓存已清理")
}

// ========== 用户播放列表预热 ==========

// checkAllUsers 检查所有活跃用户的播放状态
func (ps *PreheatService) checkAllUsers() {
	ctx := context.Background()

	// 获取所有活跃用户
	userIDs, err := cache.GetActiveUserPlaybacks(ctx)
	if err != nil {
		return
	}

	for _, userID := range userIDs {
		ps.checkUserPlayback(ctx, userID)
	}
}

// checkUserPlayback 检查单个用户的播放状态
func (ps *PreheatService) checkUserPlayback(ctx context.Context, userID int64) {
	// 获取用户播放状态
	position, duration, progress, isPlaying, err := cache.GetUserCurrentSongProgress(ctx, userID)
	if err != nil {
		return
	}

	// 检查是否正在播放
	if !isPlaying {
		return
	}

	// 检查是否需要预热
	if duration <= 0 {
		return
	}

	remainingSeconds := duration - position

	shouldPreheat := remainingSeconds <= DefaultPreheatConfig.TriggerRemainingSeconds ||
		progress >= DefaultPreheatConfig.TriggerProgressPercent

	if !shouldPreheat {
		return
	}

	// 获取下一首歌
	nextSong, hasNext, err := cache.GetUserNextSong(ctx, userID)
	if err != nil || !hasNext {
		return
	}

	ps.preheat(nextSong, "user:"+strconv.FormatInt(userID, 10))
}
