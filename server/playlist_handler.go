package server

import (
	"context"
	"encoding/json"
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
		http.Error(w, fmt.Sprintf("Failed to get playlist: %v", err), http.StatusInternalServerError)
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

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"playlist": enhancedPlaylist,
	})
}

// AddToPlaylistHandler 将歌曲添加到播放列表
func (h *APIHandler) AddToPlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	var requestData struct {
		TrackID   int64  `json:"trackId,omitempty"`
		NeteaseID int64  `json:"neteaseId,omitempty"`
		Title     string `json:"title"`
		Artist    string `json:"artist"`
		Album     string `json:"album"`
	}

	if err := json.NewDecoder(r.Body).Decode(&requestData); err != nil {
		logger.Warn("解析加入播放列表请求失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// 检查是否提供了有效的ID
	if requestData.TrackID == 0 && requestData.NeteaseID == 0 {
		http.Error(w, "Either trackId or neteaseId must be provided", http.StatusBadRequest)
		return
	}

	// 如果是网易云音乐的歌曲
	if requestData.NeteaseID != 0 {
		// 验证网易云音乐歌曲信息
		neteaseRepo := repository.NewNeteaseSongRepository()
		song, err := neteaseRepo.GetNeteaseSongByID(fmt.Sprintf("%d", requestData.NeteaseID))
		if err != nil {
			logger.Error("查询网易云歌曲失败", logger.Int64("neteaseId", requestData.NeteaseID), logger.ErrorField(err))
			http.Error(w, "Failed to get netease song information", http.StatusInternalServerError)
			return
		}
		if song == nil {
			logger.Info("网易云歌曲不在库中，按请求数据建档", logger.Int64("neteaseId", requestData.NeteaseID))
			// 当数据库中不存在时，尝试插入一条简单记录，保证后续播放功能正常
			hlsPath := model.NeteaseStream(requestData.NeteaseID).PlaylistURL()
			newSong := &model.NeteaseSongDB{
				ID:              requestData.NeteaseID,
				Title:           requestData.Title,
				Artist:          requestData.Artist,
				Album:           requestData.Album,
				HLSPlaylistPath: hlsPath,
			}
			if _, err := neteaseRepo.InsertNeteaseSong(newSong); err != nil {
				logger.Error("创建网易云歌曲记录失败", logger.Int64("neteaseId", requestData.NeteaseID), logger.ErrorField(err))
				http.Error(w, "Failed to create netease song", http.StatusInternalServerError)
				return
			}
			song = newSong
		}

		// 使用数据库中的信息更新请求数据
		requestData.Title = song.Title
		requestData.Artist = song.Artist
		requestData.Album = song.Album
	} else if requestData.TrackID != 0 {
		// 如果是普通歌曲，验证歌曲信息
		track, err := h.trackRepo.GetTrackByID(requestData.TrackID)
		if err != nil {
			logger.Error("查询歌曲失败", logger.Int64("trackId", requestData.TrackID), logger.ErrorField(err))
			http.Error(w, "Failed to get track information", http.StatusInternalServerError)
			return
		}
		// 只能加自己的、没删掉的曲目；别人的与不存在的一样回 404，不透露它在不在
		if track == nil || track.UserID != userID || track.State != model.TrackActive {
			http.Error(w, "Track not found", http.StatusNotFound)
			return
		}
	}

	item := cache.PlaylistItem{
		TrackID:   requestData.TrackID,
		NeteaseID: requestData.NeteaseID,
		Title:     requestData.Title,
		Artist:    requestData.Artist,
		Album:     requestData.Album,
	}

	if err := cache.AddTrackToPlaylist(ctx, userID, item); err != nil {
		logger.Error("加入播放列表失败", logger.Int64("userId", userID), logger.Int64("trackId", item.TrackID), logger.Int64("neteaseId", item.NeteaseID), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to add track to playlist: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Track added to playlist successfully",
	})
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
		logger.Error("调整播放列表顺序失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to move track in playlist: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Track moved successfully",
	})
}

// RemoveFromPlaylistHandler 从播放列表中删除歌曲
func (h *APIHandler) RemoveFromPlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	stream, ok := streamFromQuery(w, r)
	if !ok {
		return
	}

	if err := cache.RemoveTrackFromPlaylist(ctx, userID, stream); err != nil {
		logger.Error("从播放列表移除失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to remove track from playlist: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Track removed from playlist successfully",
	})
}

// ClearPlaylistHandler 清空播放列表
func (h *APIHandler) ClearPlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	if err := cache.ClearPlaylist(ctx, userID); err != nil {
		logger.Error("清空播放列表失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to clear playlist: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Playlist cleared successfully",
	})
}

// ShufflePlaylistHandler 随机排序播放列表
func (h *APIHandler) ShufflePlaylistHandler(ctx context.Context, userID int64, w http.ResponseWriter, r *http.Request) {
	if err := cache.ShufflePlaylist(ctx, userID); err != nil {
		logger.Error("打乱播放列表失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to shuffle playlist: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Playlist shuffled successfully",
	})
}

// AddAllTracksToPlaylistHandler 将用户的所有歌曲添加到播放列表
func (h *APIHandler) AddAllTracksToPlaylistHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Only POST method is allowed", http.StatusMethodNotAllowed)
		return
	}

	// 获取当前用户ID（从认证中间件中获取）
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	ctx := r.Context()

	// 首先清空现有播放列表
	if err := cache.ClearPlaylist(ctx, userID); err != nil {
		logger.Error("加入全部歌曲前清空播放列表失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to clear existing playlist: %v", err), http.StatusInternalServerError)
		return
	}

	// 获取用户的所有歌曲
	tracks, err := h.trackRepo.GetAllTracksByUserID(userID)
	if err != nil {
		logger.Error("获取用户歌曲失败", logger.Int64("userId", userID), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to get user tracks: %v", err), http.StatusInternalServerError)
		return
	}

	addedCount := 0
	for i, track := range tracks {
		item := cache.PlaylistItem{
			TrackID:  track.ID,
			Title:    track.Title,
			Artist:   track.Artist,
			Album:    track.Album,
			Position: i,
		}

		if err := cache.AddTrackToPlaylist(ctx, userID, item); err != nil {
			logger.Warn("加入播放列表失败，跳过该曲", logger.Int64("userId", userID), logger.Int64("trackId", track.ID), logger.ErrorField(err))
			continue
		}
		addedCount++
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message": fmt.Sprintf("Added %d tracks to playlist", addedCount),
		"count":   addedCount,
	})
}
