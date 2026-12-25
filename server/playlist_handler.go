package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"Bt1QFM/cache"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"

	"github.com/gorilla/mux"
)

// RegisterPlaylistRoutes 注册个人播放列表的接口。每条路由列出它接受的方法：没列出的方法会落到
// server.go 最后的 PathPrefix("/") 静态文件服务，拿到 404，到不了这里的处理函数
func RegisterPlaylistRoutes(router *mux.Router, h *APIHandler, requireAuth func(http.HandlerFunc) http.HandlerFunc) {
	router.HandleFunc("/api/playlist", requireAuth(h.PlaylistHandler)).Methods(http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete)
	router.HandleFunc("/api/playlist/all", requireAuth(h.AddAllTracksToPlaylistHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/playlist/batch", requireAuth(h.AddBatchToPlaylistHandler)).Methods(http.MethodPost)
}

// PlaylistHandler 处理播放列表相关的请求
// CORS 头与预检由 server.go 的路由中间件统一处理。
func (h *APIHandler) PlaylistHandler(w http.ResponseWriter, r *http.Request) {
	// 获取当前用户ID（从认证中间件中获取）
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	ctx := r.Context()

	switch r.Method {
	case http.MethodGet:
		// 获取播放列表
		h.GetPlaylistHandler(ctx, userID, w, r)
	case http.MethodPost:
		// 添加歌曲到播放列表
		h.AddToPlaylistHandler(ctx, userID, w, r)
	case http.MethodDelete:
		// 可能是从播放列表中删除歌曲或清空播放列表
		if r.URL.Query().Get("clear") == "true" {
			h.ClearPlaylistHandler(ctx, userID, w, r)
		} else {
			h.RemoveFromPlaylistHandler(ctx, userID, w, r)
		}
	case http.MethodPut:
		// ?shuffle=true 打乱；?trackId= 或 ?neteaseId= 加 &position= 把这首歌移到该位置（拖拽排序）
		switch {
		case r.URL.Query().Get("shuffle") == "true":
			h.ShufflePlaylistHandler(ctx, userID, w, r)
		case r.URL.Query().Has("position"):
			h.MovePlaylistItemHandler(ctx, userID, w, r)
		default:
			http.Error(w, "PUT supports ?shuffle=true or ?trackId=|neteaseId= with &position=", http.StatusBadRequest)
		}
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// GetPlaylistHandler 返回用户的播放列表
func (h *APIHandler) GetPlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	// 检查用户ID是否有效
	if userID <= 0 {
		http.Error(w, "Invalid user ID", http.StatusBadRequest)
		return
	}

	// 获取播放列表
	playlist, err := cache.GetPlaylist(ctx, userID)
	if err != nil {
		logger.Error("获取播放列表失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Failed to get playlist", http.StatusInternalServerError)
		return
	}

	// 为每首歌添加完整信息（如果需要）
	enhancedPlaylist := make([]map[string]interface{}, 0, len(playlist))
	for _, item := range playlist {
		// 如果是网易云音乐的歌曲
		if item.NeteaseID != 0 {
			enhancedPlaylist = append(enhancedPlaylist, map[string]interface{}{
				"neteaseId":      item.NeteaseID,
				"title":          item.Title,
				"artist":         item.Artist,
				"album":          item.Album,
				"position":       item.Position,
				"hlsPlaylistUrl": model.NeteaseStream(item.NeteaseID).PlaylistURL(),
			})
			continue
		}

		// 检查trackRepo是否初始化
		if h.trackRepo == nil {
			logger.Error("trackRepo 未初始化")
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}

		track, err := h.trackRepo.GetTrackByID(item.TrackID)
		if err != nil {
			logger.Warn("获取歌曲完整信息失败，使用播放列表里的信息", logger.Int64("trackId", item.TrackID), logger.ErrorField(err))
			// 使用现有的播放列表项信息
			enhancedPlaylist = append(enhancedPlaylist, map[string]interface{}{
				"trackId":  item.TrackID,
				"title":    item.Title,
				"artist":   item.Artist,
				"album":    item.Album,
				"position": item.Position,
			})
		} else if track != nil {
			// 使用从数据库获取的完整信息
			enhancedPlaylist = append(enhancedPlaylist, map[string]interface{}{
				"trackId":        track.ID,
				"title":          track.Title,
				"artist":         track.Artist,
				"album":          track.Album,
				"position":       item.Position,
				"coverArtPath":   track.CoverArtPath,
				"hlsPlaylistUrl": model.LocalStream(track.ID).PlaylistURL(),
			})
		} else {
			// 如果track为nil，使用播放列表项的基本信息
			enhancedPlaylist = append(enhancedPlaylist, map[string]interface{}{
				"trackId":  item.TrackID,
				"title":    item.Title,
				"artist":   item.Artist,
				"album":    item.Album,
				"position": item.Position,
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"playlist": enhancedPlaylist,
	})
}

// playlistRequestItem 是加入播放列表的一首歌：单首接口的请求体，批量接口 items 里的一项
type playlistRequestItem struct {
	TrackID   int64  `json:"trackId,omitempty"`
	NeteaseID int64  `json:"neteaseId,omitempty"`
	Title     string `json:"title"`
	Artist    string `json:"artist"`
	Album     string `json:"album"`
}

// playlistItemProblem 是一首歌不能加入的原因：单首接口回的状态码，与回给客户端的固定文案
type playlistItemProblem struct {
	status  int
	message string
}

// resolvePlaylistItem 核对要加入的一首歌，得出存进播放列表的那一项。
// 网易云歌曲：库里没有时按请求里的信息建档，已有就用库里的歌名、歌手、专辑（播放时 netease.RecordSong 按歌曲详情写入）。
// 本地曲目：只能加自己的（删掉的 GetTrackByID 不返回），别人的与不存在的一样是 404，不透露它在不在
func (h *APIHandler) resolvePlaylistItem(userID int64, req playlistRequestItem) (cache.PlaylistItem, *playlistItemProblem) {
	item := cache.PlaylistItem{TrackID: req.TrackID, NeteaseID: req.NeteaseID, Title: req.Title, Artist: req.Artist, Album: req.Album}
	switch {
	case req.NeteaseID != 0:
		song, err := repository.NewNeteaseSongRepository().EnsureNeteaseSong(&model.NeteaseSongDB{
			ID:              req.NeteaseID,
			Title:           req.Title,
			Artist:          req.Artist,
			Album:           req.Album,
			HLSPlaylistPath: model.NeteaseStream(req.NeteaseID).PlaylistURL(),
		})
		if err != nil {
			logger.Error("写入网易云歌曲记录失败", logger.Int64("neteaseId", req.NeteaseID), logger.ErrorField(err))
			return item, &playlistItemProblem{http.StatusInternalServerError, "Failed to save netease song"}
		}
		item.Title, item.Artist, item.Album = song.Title, song.Artist, song.Album
	case req.TrackID != 0:
		track, err := h.trackRepo.GetTrackByID(req.TrackID)
		if err != nil {
			logger.Error("查询歌曲失败", logger.Int64("trackId", req.TrackID), logger.ErrorField(err))
			return item, &playlistItemProblem{http.StatusInternalServerError, "Failed to get track information"}
		}
		if track == nil || track.UserID != userID {
			return item, &playlistItemProblem{http.StatusNotFound, "Track not found"}
		}
	default:
		return item, &playlistItemProblem{http.StatusBadRequest, "Either trackId or neteaseId must be provided"}
	}
	return item, nil
}

// AddToPlaylistHandler 将歌曲添加到播放列表
func (h *APIHandler) AddToPlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	var req playlistRequestItem
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		logger.Warn("解析加入播放列表请求失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	item, problem := h.resolvePlaylistItem(userID, req)
	if problem != nil {
		http.Error(w, problem.message, problem.status)
		return
	}

	// added 为 false：这首已经在列表里，没有再加一份（前端提示“已在播放列表”，不算新加的）
	err := cache.AddTrackToPlaylist(ctx, userID, item)
	if errors.Is(err, cache.ErrAlreadyInPlaylist) {
		writeJSON(w, http.StatusOK, map[string]any{"message": "Track already in playlist", "added": false})
		return
	}
	if err != nil {
		logger.Error("加入播放列表失败", logger.Int64("userId", userID), logger.Int64("trackId", item.TrackID), logger.Int64("neteaseId", item.NeteaseID), logger.ErrorField(err))
		http.Error(w, "Failed to add track to playlist", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"message": "Track added to playlist successfully", "added": true})
}

// maxPlaylistBatch 是批量加入一次最多带的歌数；前端按它分批（web/ui/src/contexts/PlayerContext.tsx 的 PLAYLIST_BATCH_SIZE）
const maxPlaylistBatch = 500

// maxPlaylistBatchBody 是批量加入的请求体上限：每首只带 ID、歌名、歌手、专辑，500 首远小于 1 MiB。
// 原来不设上限，整个请求体解码完才检查首数
const maxPlaylistBatchBody = 1 << 20

// playlistBatchResult 是批量加入里一首歌的结果，与请求的 items 一一对应：
// added 为 true 是新加的；为 false 且没有 error 是已在列表里；error 是不能加入的原因（与单首接口的错误文案相同）
type playlistBatchResult struct {
	Added bool   `json:"added"`
	Error string `json:"error,omitempty"`
}

// AddBatchToPlaylistHandler 处理 POST /api/playlist/batch：body 为 {items: [与单首接口相同的歌, ...]}，
// 一个事务里查重、按顺序追加，回 {results: [...]}。
// 原来批量添加逐首 POST /api/playlist：收藏页 300 首的歌单发 300 个请求、走 300 次事务，并发时还会互相冲突重试
func (h *APIHandler) AddBatchToPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Items []playlistRequestItem `json:"items"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPlaylistBatchBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if len(body.Items) == 0 || len(body.Items) > maxPlaylistBatch {
		http.Error(w, fmt.Sprintf("items must contain 1 to %d tracks", maxPlaylistBatch), http.StatusBadRequest)
		return
	}

	results := make([]playlistBatchResult, len(body.Items))
	var items []cache.PlaylistItem
	var positions []int // items[j] 对应请求里的第 positions[j] 首
	// 查库出错（5xx）后其余的歌不再逐首去查，按同样的原因失败：库挂了时每首都要等一次驱动超时，500 首就是 500 次
	var outage *playlistItemProblem
	for i, req := range body.Items {
		if outage != nil {
			results[i].Error = outage.message
			continue
		}
		item, problem := h.resolvePlaylistItem(caller.UserID, req)
		if problem != nil {
			results[i].Error = problem.message
			if problem.status >= http.StatusInternalServerError {
				outage = problem
			}
			continue
		}
		items = append(items, item)
		positions = append(positions, i)
	}
	if len(items) > 0 {
		added, err := cache.AddTracksToPlaylist(r.Context(), caller.UserID, items)
		if err != nil {
			logger.Error("批量加入播放列表失败", logger.Int64("userId", caller.UserID), logger.Int("count", len(items)), logger.ErrorField(err))
			http.Error(w, "Failed to add tracks to playlist", http.StatusInternalServerError)
			return
		}
		for j, i := range positions {
			results[i].Added = added[j]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// streamFromQuery 读出请求指定的歌：?trackId= 是本地曲目，?neteaseId= 是网易云歌曲。
// 失败时已应答 400，返回 false
func streamFromQuery(w http.ResponseWriter, r *http.Request) (model.StreamKey, bool) {
	query := r.URL.Query()
	switch {
	case query.Get("trackId") != "":
		trackID, err := strconv.ParseInt(query.Get("trackId"), 10, 64)
		if err != nil {
			http.Error(w, "Invalid track ID format", http.StatusBadRequest)
			return model.StreamKey{}, false
		}
		return model.LocalStream(trackID), true
	case query.Get("neteaseId") != "":
		neteaseID, err := strconv.ParseInt(query.Get("neteaseId"), 10, 64)
		if err != nil {
			http.Error(w, "Invalid netease ID format", http.StatusBadRequest)
			return model.StreamKey{}, false
		}
		return model.NeteaseStream(neteaseID), true
	default:
		http.Error(w, "Either trackId or neteaseId is required", http.StatusBadRequest)
		return model.StreamKey{}, false
	}
}

// MovePlaylistItemHandler 把一首歌移到 ?position= 指定的位置（从 0 起），见 cache.MovePlaylistItem
func (h *APIHandler) MovePlaylistItemHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	stream, ok := streamFromQuery(w, r)
	if !ok {
		return
	}
	position, err := strconv.Atoi(r.URL.Query().Get("position"))
	if err != nil || position < 0 {
		http.Error(w, "Invalid position", http.StatusBadRequest)
		return
	}

	if err := cache.MovePlaylistItem(ctx, userID, stream, position); err != nil {
		if errors.Is(err, cache.ErrNotInPlaylist) {
			http.Error(w, "Track not in playlist", http.StatusNotFound)
			return
		}
		logger.Error("调整播放列表顺序失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Failed to move track in playlist", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Track moved successfully",
	})
}

// RemoveFromPlaylistHandler 从播放列表中删掉这首歌的所有副本（见 cache.PurgeFromPlaylist）；不在列表里也回 200
func (h *APIHandler) RemoveFromPlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	stream, ok := streamFromQuery(w, r)
	if !ok {
		return
	}

	if err := cache.PurgeFromPlaylist(ctx, userID, stream); err != nil {
		logger.Error("从播放列表移除失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Failed to remove track from playlist", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Track removed from playlist successfully",
	})
}

// ClearPlaylistHandler 清空播放列表
func (h *APIHandler) ClearPlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	if err := cache.ClearPlaylist(ctx, userID); err != nil {
		logger.Error("清空播放列表失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Failed to clear playlist", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Playlist cleared successfully",
	})
}

// ShufflePlaylistHandler 随机排序播放列表
func (h *APIHandler) ShufflePlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	if err := cache.ShufflePlaylist(ctx, userID); err != nil {
		logger.Error("打乱播放列表失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Failed to shuffle playlist", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Playlist shuffled successfully",
	})
}

// AddAllTracksToPlaylistHandler 将用户的所有歌曲添加到播放列表
func (h *APIHandler) AddAllTracksToPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	// 获取当前用户ID（从认证中间件中获取）
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	// 先取曲目再替换：取不到时播放列表保持原样（原来先清空，取曲目失败就只剩一个空列表）
	tracks, err := h.trackRepo.GetAllTracksByUserID(userID)
	if err != nil {
		logger.Error("获取用户歌曲失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Failed to get user tracks", http.StatusInternalServerError)
		return
	}
	items := make([]cache.PlaylistItem, len(tracks))
	for i, track := range tracks {
		items[i] = cache.PlaylistItem{TrackID: track.ID, Title: track.Title, Artist: track.Artist, Album: track.Album}
	}

	// 一次写完：原来逐首加，N 首要 N 次往返、每次都读出整个列表算位置，期间读播放列表会看到加了一半的
	if err := cache.ReplacePlaylist(r.Context(), userID, items); err != nil {
		logger.Error("用全部歌曲替换播放列表失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Failed to replace playlist", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": fmt.Sprintf("Added %d tracks to playlist", len(items)),
		"count":   len(items),
	})
}
