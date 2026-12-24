package server

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"Bt1QFM/logger"

	"github.com/gorilla/mux"

	"Bt1QFM/model"
)

// RegisterAlbumRoutes 注册专辑接口：列出与创建专辑之外，按 ID 访问的接口只对专辑的主人开放（见 ownedAlbum）
func RegisterAlbumRoutes(router *mux.Router, h *APIHandler, requireAuth func(http.HandlerFunc) http.HandlerFunc) {
	router.HandleFunc("/api/albums", requireAuth(h.GetUserAlbumsHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/albums", requireAuth(h.CreateAlbumHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/albums/upload-tracks", requireAuth(h.UploadTracksToAlbumHandler)).Methods(http.MethodPost)
	router.HandleFunc("/api/albums/{id}", requireAuth(h.GetAlbumHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/albums/{id}", requireAuth(h.DeleteAlbumHandler)).Methods(http.MethodDelete)
	router.HandleFunc("/api/albums/{id}/tracks", requireAuth(h.GetAlbumTracksHandler)).Methods(http.MethodGet)
	router.HandleFunc("/api/albums/{id}/tracks/{track_id}", requireAuth(h.RemoveTrackFromAlbumHandler)).Methods(http.MethodDelete)
}

// ownedAlbum 返回当前用户名下 ID 为 rawID 的专辑；写了响应时返回 false。
// ID 不合法写 400；专辑不存在或属于别人都写 404，不区分两者，免得按 ID 探测别人的专辑
func (h *APIHandler) ownedAlbum(w http.ResponseWriter, r *http.Request, rawID string) (*model.Album, bool) {
	caller, ok := currentUser(w, r)
	if !ok {
		return nil, false
	}
	albumID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		http.Error(w, "Invalid album ID", http.StatusBadRequest)
		return nil, false
	}
	album, err := h.albumRepo.GetAlbumByID(r.Context(), albumID)
	if err != nil {
		logger.Error("Failed to get album",
			logger.Int64("albumId", albumID),
			logger.ErrorField(err),
		)
		http.Error(w, "Failed to get album", http.StatusInternalServerError)
		return nil, false
	}
	if album == nil || album.UserID != caller.UserID {
		http.Error(w, "Album not found", http.StatusNotFound)
		return nil, false
	}
	return album, true
}

// UploadTracksToAlbumHandler 处理批量上传歌曲到专辑的请求
func (h *APIHandler) UploadTracksToAlbumHandler(w http.ResponseWriter, r *http.Request) {
	// 获取当前用户ID
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	// 解析multipart表单
	err := r.ParseMultipartForm(uploadFormMemory)
	if err != nil {
		http.Error(w, "Failed to parse form", http.StatusBadRequest)
		return
	}

	album, ok := h.ownedAlbum(w, r, r.FormValue("albumId"))
	if !ok {
		return
	}
	albumID := album.ID

	// 获取上传的文件
	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		http.Error(w, "No files uploaded", http.StatusBadRequest)
		return
	}

	var trackIDs []int64
	failed := 0
	for _, fileHeader := range files {
		// 打开文件
		file, err := fileHeader.Open()
		if err != nil {
			http.Error(w, "Failed to open file", http.StatusInternalServerError)
			return
		}
		defer file.Close()

		// 提取原始文件名（去掉扩展名）作为title
		originalName := strings.TrimSuffix(fileHeader.Filename, filepath.Ext(fileHeader.Filename))

		// 创建新的track记录
		track := &model.Track{
			UserID: userID,
			Title:  originalName, // 使用原始文件名作为标题
			Artist: album.Artist,
			Album:  album.Name,
			Status: "processing", // 添加状态字段
			Source: "album",      // 标记来源为专辑
		}

		// 保存track到数据库
		trackID, err := h.trackRepo.CreateTrack(track)
		if err != nil {
			http.Error(w, "Failed to save track", http.StatusInternalServerError)
			return
		}

		// 在 handler 返回前交给流处理器（multipart 的文件随后被删除）；处理失败的曲目已被删除，不加进专辑
		if err := h.startTrackStream(trackID, file); err != nil {
			logger.Error("处理上传的音频失败", logger.ErrorField(err), logger.Int64("trackId", trackID))
			failed++
			continue
		}
		trackIDs = append(trackIDs, trackID)
	}

	// 一首都没处理成：原来照样回 200 “Tracks uploaded successfully”、count 为 0，前端提示上传成功
	if len(trackIDs) == 0 {
		http.Error(w, "Failed to process audio files", http.StatusInternalServerError)
		return
	}

	// 将tracks添加到专辑
	err = h.albumRepo.AddTracksToAlbum(r.Context(), albumID, trackIDs)
	if err != nil {
		http.Error(w, "Failed to add tracks to album", http.StatusInternalServerError)
		return
	}

	// 返回成功响应；failed 是处理失败、没有加进专辑的文件数
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"message": "Tracks uploaded successfully",
		"count":   len(trackIDs),
		"failed":  failed,
	})
}

// GetUserAlbumsHandler 获取用户的所有专辑
func (h *APIHandler) GetUserAlbumsHandler(w http.ResponseWriter, r *http.Request) {
	logger.Debug("Handling get user albums request",
		logger.String("method", r.Method),
		logger.String("path", r.URL.Path),
	)

	if r.Method != http.MethodGet {
		logger.Warn("Invalid method for get user albums",
			logger.String("method", r.Method),
		)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	logger.Debug("Getting albums for user", logger.Int64("userId", userID))

	albums, err := h.albumRepo.GetAlbumsByUserID(r.Context(), userID)
	if err != nil {
		logger.Error("Failed to get user albums",
			logger.Int64("userId", userID),
			logger.ErrorField(err),
		)
		http.Error(w, "Failed to get albums", http.StatusInternalServerError)
		return
	}

	logger.Info("Successfully retrieved user albums",
		logger.Int64("userId", userID),
		logger.Int("count", len(albums)),
	)

	writeJSON(w, http.StatusOK, albums)
}

// CreateAlbumHandler 创建新专辑
func (h *APIHandler) CreateAlbumHandler(w http.ResponseWriter, r *http.Request) {
	logger.Debug("Handling create album request",
		logger.String("method", r.Method),
		logger.String("path", r.URL.Path),
	)

	if r.Method != http.MethodPost {
		logger.Warn("Invalid method for create album",
			logger.String("method", r.Method),
		)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 请求体只取这几个字段：用户、ID 与时间戳由服务端定
	var input struct {
		Artist      string    `json:"artist"`
		Name        string    `json:"name"`
		CoverPath   string    `json:"coverPath"`
		ReleaseTime time.Time `json:"releaseTime"`
		Genre       string    `json:"genre"`
		Description string    `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		logger.Warn("解析创建专辑请求失败", logger.ErrorField(err))
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	// 没带发行时间时取今天，与专辑页的默认值一致：零值时间被 MySQL 8 默认的 NO_ZERO_DATE 拒绝，原来回 500
	if input.ReleaseTime.IsZero() {
		input.ReleaseTime = time.Now()
	}
	album := model.Album{
		Artist:      input.Artist,
		Name:        input.Name,
		CoverPath:   input.CoverPath,
		ReleaseTime: input.ReleaseTime,
		Genre:       input.Genre,
		Description: model.NewNullString(input.Description),
	}

	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID
	album.UserID = userID

	logger.Debug("Creating new album",
		logger.Int64("userId", userID),
		logger.String("artist", album.Artist),
		logger.String("name", album.Name),
	)

	id, err := h.albumRepo.CreateAlbum(r.Context(), &album)
	if err != nil {
		logger.Error("Failed to create album",
			logger.Int64("userId", userID),
			logger.String("artist", album.Artist),
			logger.String("name", album.Name),
			logger.ErrorField(err),
		)
		http.Error(w, "Failed to create album", http.StatusInternalServerError)
		return
	}

	album.ID = id
	logger.Info("Album created successfully",
		logger.Int64("albumId", id),
		logger.String("artist", album.Artist),
		logger.String("name", album.Name),
	)

	writeJSON(w, http.StatusCreated, album)
}

// GetAlbumHandler 获取专辑信息
func (h *APIHandler) GetAlbumHandler(w http.ResponseWriter, r *http.Request) {
	album, ok := h.ownedAlbum(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, album)
}

// DeleteAlbumHandler 删除专辑
func (h *APIHandler) DeleteAlbumHandler(w http.ResponseWriter, r *http.Request) {
	album, ok := h.ownedAlbum(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	if err := h.albumRepo.DeleteAlbum(r.Context(), album.ID); err != nil {
		logger.Error("Failed to delete album",
			logger.Int64("albumId", album.ID),
			logger.ErrorField(err),
		)
		http.Error(w, "Failed to delete album", http.StatusInternalServerError)
		return
	}

	logger.Info("Album deleted successfully", logger.Int64("albumId", album.ID))
	w.WriteHeader(http.StatusNoContent)
}

// RemoveTrackFromAlbumHandler 从专辑中移除歌曲
func (h *APIHandler) RemoveTrackFromAlbumHandler(w http.ResponseWriter, r *http.Request) {
	trackID, err := strconv.ParseInt(mux.Vars(r)["track_id"], 10, 64)
	if err != nil {
		http.Error(w, "Invalid track ID", http.StatusBadRequest)
		return
	}
	album, ok := h.ownedAlbum(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}

	if err := h.albumRepo.RemoveTrackFromAlbum(r.Context(), album.ID, trackID); err != nil {
		logger.Error("Failed to remove track from album",
			logger.Int64("albumId", album.ID),
			logger.Int64("trackId", trackID),
			logger.ErrorField(err),
		)
		http.Error(w, "Failed to remove track from album", http.StatusInternalServerError)
		return
	}

	logger.Info("Track removed from album successfully",
		logger.Int64("albumId", album.ID),
		logger.Int64("trackId", trackID),
	)
	w.WriteHeader(http.StatusNoContent)
}

// GetAlbumTracksHandler 获取专辑中的所有歌曲
func (h *APIHandler) GetAlbumTracksHandler(w http.ResponseWriter, r *http.Request) {
	album, ok := h.ownedAlbum(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	albumID := album.ID

	tracks, err := h.albumRepo.GetAlbumTracks(r.Context(), albumID)
	if err != nil {
		logger.Error("Failed to get album tracks",
			logger.Int64("albumId", albumID),
			logger.ErrorField(err),
		)
		http.Error(w, "Failed to get album tracks", http.StatusInternalServerError)
		return
	}

	// 曲目没有封面时用专辑封面补上（写回曲目表）
	for _, track := range tracks {
		if (track.CoverArtPath == "" || track.CoverArtPath == "null") && album.CoverPath != "" {
			err := h.trackRepo.UpdateTrackCoverArtPath(track.ID, album.CoverPath)
			if err == nil {
				track.CoverArtPath = album.CoverPath
			}
		}
	}

	logger.Info("Successfully retrieved album tracks",
		logger.Int64("albumId", albumID),
		logger.Int("count", len(tracks)),
	)

	writeJSON(w, http.StatusOK, tracks)
}
