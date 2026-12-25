package server

import (
	"context"
	"errors"
	"fmt"
	"mime/multipart"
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

	release, ok := acquireUploadSlot(w)
	if !ok {
		return
	}
	defer release()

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

	// 一个文件失败只记这一首、接着处理其余的：原来打不开文件或建曲目失败就直接回 500，
	// 同一请求里已处理好的曲目不再加进专辑，只留在曲库里
	var trackIDs []int64
	failed, rejected := 0, 0
	for _, fileHeader := range files {
		trackID, err := h.addUploadedAlbumTrack(userID, album, fileHeader)
		var rejection uploadRejection
		switch {
		case errors.As(err, &rejection):
			logger.Warn("拒绝上传到专辑的文件", logger.String("file", fileHeader.Filename), logger.String("problem", string(rejection)))
			failed++
			rejected++
		case err != nil:
			logger.Error("上传到专辑的文件处理失败", logger.String("file", fileHeader.Filename), logger.Int64("albumId", albumID), logger.ErrorField(err))
			failed++
		default:
			trackIDs = append(trackIDs, trackID)
		}
	}

	// 一首都没处理成：原来照样回 200 “Tracks uploaded successfully”、count 为 0，前端提示上传成功
	if len(trackIDs) == 0 && rejected == len(files) {
		http.Error(w, "None of the files is a supported audio file (MP3, WAV, FLAC, AAC, M4A, at most 100 MB each)", http.StatusBadRequest)
		return
	}
	if len(trackIDs) == 0 {
		http.Error(w, "Failed to process audio files", http.StatusInternalServerError)
		return
	}

	// 曲目已经建好、开始转码：客户端这时断开（前端点了“取消”）也要加进专辑。
	// 用请求的 ctx 会在断开后失败，这几首歌只留在曲库里、不在专辑里
	err = h.albumRepo.AddTracksToAlbum(context.WithoutCancel(r.Context()), albumID, trackIDs)
	if err != nil {
		logger.Error("把上传的曲目加进专辑失败", logger.Int64("albumId", albumID), logger.ErrorField(err))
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

// uploadRejection 是不合上传规则（audioUploadProblem）的文件被拒的原因
type uploadRejection string

func (r uploadRejection) Error() string { return string(r) }

// addUploadedAlbumTrack 为上传到专辑的一个文件建曲目（标题取文件名，歌手、专辑取专辑的），
// 在 handler 返回前交给流处理器（multipart 的文件随后被删除）。不合上传规则时返回 uploadRejection、不建曲目；
// 交给流处理器失败的曲目已被 startTrackStream 删除
func (h *APIHandler) addUploadedAlbumTrack(userID int64, album *model.Album, fileHeader *multipart.FileHeader) (int64, error) {
	file, err := fileHeader.Open()
	if err != nil {
		return 0, fmt.Errorf("open upload: %w", err)
	}
	defer file.Close()
	problem, err := audioUploadProblem(file, fileHeader.Size)
	if err != nil {
		return 0, fmt.Errorf("read upload: %w", err)
	}
	if problem != "" {
		return 0, uploadRejection(problem)
	}

	trackID, err := h.trackRepo.CreateTrack(&model.Track{
		UserID: userID,
		// 文件名当标题：浏览器给的文件名可以很长，截到列宽（tracks.title），不因此让整首上传失败
		Title:  truncateRunes(strings.TrimSuffix(fileHeader.Filename, filepath.Ext(fileHeader.Filename)), maxMediaTextLength),
		Artist: album.Artist,
		Album:  album.Name,
		Source: "album",
	})
	if err != nil {
		return 0, err
	}
	if err := h.startTrackStream(trackID, file); err != nil {
		return 0, fmt.Errorf("track %d: %w", trackID, err)
	}
	return trackID, nil
}

// GetUserAlbumsHandler 获取用户的所有专辑
func (h *APIHandler) GetUserAlbumsHandler(w http.ResponseWriter, r *http.Request) {
	logger.Debug("Handling get user albums request",
		logger.String("method", r.Method),
		logger.String("path", r.URL.Path),
	)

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

	// 请求体只取这几个字段：用户、ID 与时间戳由服务端定
	var input struct {
		Artist      string    `json:"artist"`
		Name        string    `json:"name"`
		CoverPath   string    `json:"coverPath"`
		ReleaseTime time.Time `json:"releaseTime"`
		Genre       string    `json:"genre"`
		Description string    `json:"description"`
	}
	if !decodeJSON(w, r, &input, maxJSONBody) {
		return
	}
	if problem := tooLongField(
		textField{"artist", input.Artist, maxMediaTextLength},
		textField{"name", input.Name, maxMediaTextLength},
		textField{"coverPath", input.CoverPath, maxMediaTextLength},
		textField{"genre", input.Genre, maxGenreLength},
	); problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	if len(input.Description) > maxDescriptionBytes {
		http.Error(w, fmt.Sprintf("description is too long (at most %d bytes)", maxDescriptionBytes), http.StatusBadRequest)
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
