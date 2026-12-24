package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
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
	err := r.ParseMultipartForm(32 << 20) // 32MB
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

		// 生成安全的文件名（与UploadTrackHandler保持完全一致）
		fileExt := filepath.Ext(fileHeader.Filename)
		if fileExt == "" {
			fileExt = ".mp3" // 默认扩展名
		}

		// 保存track到数据库
		trackID, err := h.trackRepo.CreateTrack(track)
		if err != nil {
			http.Error(w, "Failed to save track", http.StatusInternalServerError)
			return
		}

		// 将文件内容读取到缓冲区，避免文件关闭后无法读取
		fileBuffer := &bytes.Buffer{}
		if _, err := io.Copy(fileBuffer, file); err != nil {
			logger.Error("读取文件到缓冲区失败",
				logger.ErrorField(err),
				logger.Int64("trackId", trackID))
			h.trackRepo.UpdateTrackStatus(trackID, "failed")
			continue
		}

		// 启动异步处理
		go func(trackID int64, fileBuffer *bytes.Buffer) {
			// 处理音频文件流处理
			if err := h.startTrackStream(trackID, fileBuffer); err != nil {
				logger.Error("异步流处理失败",
					logger.ErrorField(err),
					logger.Int64("trackId", trackID))
				// 更新track状态为失败
				h.trackRepo.UpdateTrackStatus(trackID, "failed")
				return
			}
			// 更新track状态为完成
			h.trackRepo.UpdateTrackStatus(trackID, "completed")
		}(trackID, fileBuffer)

		trackIDs = append(trackIDs, trackID)
	}

	// 将tracks添加到专辑
	err = h.albumRepo.AddTracksToAlbum(r.Context(), albumID, trackIDs)
	if err != nil {
		http.Error(w, "Failed to add tracks to album", http.StatusInternalServerError)
		return
	}

	// 返回成功响应
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message": "Tracks uploaded successfully",
		"count":   len(trackIDs),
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

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(albums)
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

	// 读取原始请求体内容
	bodyBytes, _ := io.ReadAll(r.Body)
	logger.Debug("Raw request body", logger.String("body", string(bodyBytes)))
	// 需要重置 r.Body 以便后续解码
	r.Body = io.NopCloser(strings.NewReader(string(bodyBytes)))

	var album model.Album
	if err := json.NewDecoder(r.Body).Decode(&album); err != nil {
		logger.Error("Failed to decode album data (model.Album)",
			logger.ErrorField(err),
		)
		// 再次尝试用自定义结构体解码
		r.Body = io.NopCloser(strings.NewReader(string(bodyBytes)))
		type albumInput struct {
			Artist      string `json:"artist"`
			Name        string `json:"name"`
			CoverPath   string `json:"coverPath"`
			ReleaseTime string `json:"releaseTime"`
			Genre       string `json:"genre"`
			Description string `json:"description"`
		}
		var input albumInput
		if err2 := json.NewDecoder(r.Body).Decode(&input); err2 == nil {
			logger.Debug("Decoded albumInput struct", logger.String("artist", input.Artist), logger.String("name", input.Name), logger.String("releaseTime", input.ReleaseTime))
			parsedTime, timeErr := time.Parse(time.RFC3339, input.ReleaseTime)
			if timeErr != nil {
				logger.Error("Failed to parse releaseTime",
					logger.String("releaseTime", input.ReleaseTime),
					logger.ErrorField(timeErr),
				)
				http.Error(w, "Invalid releaseTime format", http.StatusBadRequest)
				return
			}
			album.Artist = input.Artist
			album.Name = input.Name
			album.CoverPath = input.CoverPath
			album.ReleaseTime = parsedTime
			album.Genre = input.Genre
			album.Description = sql.NullString{String: input.Description, Valid: input.Description != ""}
		} else {
			logger.Error("Failed to decode albumInput struct",
				logger.ErrorField(err2),
			)
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}
	} else {
		logger.Debug("Decoded model.Album struct", logger.String("artist", album.Artist), logger.String("name", album.Name))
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

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(album)
}

// GetAlbumHandler 获取专辑信息
func (h *APIHandler) GetAlbumHandler(w http.ResponseWriter, r *http.Request) {
	album, ok := h.ownedAlbum(w, r, mux.Vars(r)["id"])
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(album)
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

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tracks)
}
