package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"
	"Bt1QFM/storage"

	"github.com/gorilla/mux"
	"github.com/minio/minio-go/v7"
)

// APIHandler 处理所有API请求
type APIHandler struct {
	trackRepo       repository.TrackRepository
	userRepo        repository.UserRepository
	albumRepo       repository.AlbumRepository
	streamProcessor *audio.StreamProcessor
	cfg             *config.Config
}

// NewAPIHandler 创建新的API处理器
func NewAPIHandler(
	trackRepo repository.TrackRepository,
	userRepo repository.UserRepository,
	albumRepo repository.AlbumRepository,
	streamProcessor *audio.StreamProcessor,
	cfg *config.Config,
) *APIHandler {
	return &APIHandler{
		trackRepo:       trackRepo,
		userRepo:        userRepo,
		albumRepo:       albumRepo,
		streamProcessor: streamProcessor,
		cfg:             cfg,
	}
}

var nonAlphaNumeric = regexp.MustCompile(`[^a-zA-Z0-9_\-\.]`)
var multipleSpaces = regexp.MustCompile(`\s+`)

func generateSafeFilenamePrefix(title, artist, album string) string {
	// Fallback for empty title
	if strings.TrimSpace(title) == "" {
		title = "Untitled_Track"
	}

	var parts []string
	if strings.TrimSpace(artist) != "" {
		parts = append(parts, strings.TrimSpace(artist))
	}
	if strings.TrimSpace(album) != "" {
		parts = append(parts, strings.TrimSpace(album))
	}
	parts = append(parts, strings.TrimSpace(title))

	base := strings.Join(parts, " - ")

	// Replace multiple spaces with a single underscore
	base = multipleSpaces.ReplaceAllString(base, "_")
	// Replace known problematic characters or any non-alphanumeric (excluding _, -, .)
	base = nonAlphaNumeric.ReplaceAllString(base, "")

	// Prevent overly long filenames (e.g., 100 chars max for the prefix)
	maxLength := 100
	if len(base) > maxLength {
		base = base[:maxLength]
	}
	// Ensure it's not empty after sanitization
	if base == "" {
		base = "fallback_filename"
	}

	return base
}

// UploadConfig 定义上传配置
type UploadConfig struct {
	MaxFileSize   int64
	AllowedTypes  []string
	MaxConcurrent int
}

// DefaultUploadConfig 返回默认的上传配置
func DefaultUploadConfig() *UploadConfig {
	return &UploadConfig{
		MaxFileSize: 100 << 20, // 100MB
		AllowedTypes: []string{
			"audio/mpeg", "audio/mp3", // MP3
			"audio/wav", "audio/x-wav", // WAV
			"audio/flac", "audio/x-flac", // FLAC
			"audio/aac", // AAC
			"audio/mp4", // M4A
		},
		MaxConcurrent: 5,
	}
}

// uploadFormMemory 是解析上传表单时留在内存里的上限，文件超出的部分写进临时文件。
// 曲目原来按 MaxFileSize（100 MB）整份留在内存，再复制一份进 bytes.Buffer：5 个并发上传最多占 1 GB 内存
const uploadFormMemory = 32 << 20

// uploadSemaphore 用于控制并发上传
var uploadSemaphore = make(chan struct{}, DefaultUploadConfig().MaxConcurrent)

// UploadTrackHandler handles audio file uploads and metadata.
func (h *APIHandler) UploadTrackHandler(w http.ResponseWriter, r *http.Request) {
	logger.Info("开始处理上传请求",
		logger.String("method", r.Method),
		logger.String("path", r.URL.Path),
		logger.String("remoteAddr", r.RemoteAddr),
		logger.String("userAgent", r.UserAgent()),
		logger.Int64("contentLength", r.ContentLength),
	)

	config := DefaultUploadConfig()

	// 检查请求大小
	if r.ContentLength > config.MaxFileSize {
		logger.Warn("请求体过大，拒绝处理",
			logger.Int64("contentLength", r.ContentLength),
			logger.Int64("maxSize", config.MaxFileSize))
		http.Error(w, fmt.Sprintf("Request too large. Maximum size is %d MB", config.MaxFileSize>>20), http.StatusRequestEntityTooLarge)
		return
	}

	// 获取信号量，控制并发
	select {
	case uploadSemaphore <- struct{}{}:
		defer func() { <-uploadSemaphore }()
	default:
		logger.Warn("服务器繁忙，拒绝新的上传请求")
		http.Error(w, "Server is busy, please try again later", http.StatusServiceUnavailable)
		return
	}

	if r.Method != http.MethodPost {
		logger.Warn("不支持的请求方法", logger.String("method", r.Method))
		http.Error(w, "Only POST method is allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get user ID from context
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID
	logger.Info("获取用户信息成功", logger.Int64("userId", userID))

	// 解析表单
	parseStart := time.Now()
	logger.Info("开始解析表单",
		logger.Int64("contentLength", r.ContentLength),
		logger.String("contentType", r.Header.Get("Content-Type")))

	// 文件超过 uploadFormMemory 的部分由 net/http 写进临时文件，handler 返回后自动删除。
	// 读请求体受服务端 ReadTimeout（300 秒）约束，超时以 i/o timeout 错误返回
	if err := r.ParseMultipartForm(uploadFormMemory); err != nil {
		// 检查是否是网络相关错误
		if strings.Contains(err.Error(), "i/o timeout") ||
			strings.Contains(err.Error(), "read tcp") ||
			strings.Contains(err.Error(), "connection reset") {
			logger.Error("网络连接问题导致表单解析失败",
				logger.ErrorField(err),
				logger.String("remoteAddr", r.RemoteAddr),
				logger.Int64("contentLength", r.ContentLength),
				logger.Duration("parseTime", time.Since(parseStart)))
			http.Error(w, "Network connection issue. Please check your connection and try again.", http.StatusRequestTimeout)
			return
		}

		// 检查是否是请求体过大的问题
		if strings.Contains(err.Error(), "request body too large") ||
			strings.Contains(err.Error(), "multipart message too large") {
			logger.Error("请求体过大导致表单解析失败",
				logger.ErrorField(err),
				logger.Int64("contentLength", r.ContentLength),
				logger.Int64("maxSize", config.MaxFileSize))
			http.Error(w, fmt.Sprintf("File too large. Maximum size is %d MB", config.MaxFileSize>>20), http.StatusRequestEntityTooLarge)
			return
		}

		logger.Error("解析表单失败",
			logger.ErrorField(err),
			logger.String("remoteAddr", r.RemoteAddr),
			logger.Int64("contentLength", r.ContentLength),
			logger.Duration("parseTime", time.Since(parseStart)))
		http.Error(w, "Failed to parse upload form. Please check your file and try again.", http.StatusBadRequest)
		return
	}

	logger.Info("解析表单完成",
		logger.Duration("耗时", time.Since(parseStart)),
		logger.Int64("contentLength", r.ContentLength))

	// 获取并验证音频文件
	validateStart := time.Now()
	trackFile, trackHeader, err := r.FormFile("trackFile")
	if err != nil {
		logger.Error("获取音频文件失败",
			logger.ErrorField(err),
			logger.String("remoteAddr", r.RemoteAddr))
		if err == http.ErrMissingFile {
			http.Error(w, "Missing audio file. Please select a file to upload.", http.StatusBadRequest)
		} else {
			http.Error(w, "Failed to process uploaded file.", http.StatusBadRequest)
		}
		return
	}
	defer trackFile.Close()

	// 验证文件大小
	if trackHeader.Size > config.MaxFileSize {
		logger.Warn("文件过大",
			logger.Int64("size", trackHeader.Size),
			logger.Int64("maxSize", config.MaxFileSize),
			logger.String("filename", trackHeader.Filename))
		http.Error(w, fmt.Sprintf("File too large. Maximum size is %d MB", config.MaxFileSize>>20), http.StatusBadRequest)
		return
	}

	// 验证文件类型
	contentType := trackHeader.Header.Get("Content-Type")
	validType := false
	for _, t := range config.AllowedTypes {
		if contentType == t {
			validType = true
			break
		}
	}
	if !validType {
		logger.Warn("不支持的文件类型",
			logger.String("contentType", contentType),
			logger.String("filename", trackHeader.Filename))
		http.Error(w, "Invalid file type. Supported formats: MP3, WAV, FLAC, AAC, M4A.", http.StatusBadRequest)
		return
	}
	logger.Info("文件验证完成",
		logger.Duration("耗时", time.Since(validateStart)),
		logger.Int64("fileSize", trackHeader.Size),
		logger.String("contentType", contentType),
		logger.String("filename", trackHeader.Filename))

	// 获取其他表单数据
	title := r.FormValue("title")
	if title == "" {
		logger.Warn("缺少标题字段")
		http.Error(w, "Missing 'title' in form", http.StatusBadRequest)
		return
	}
	artist := r.FormValue("artist")
	album := r.FormValue("album")
	logger.Info("获取元数据完成",
		logger.String("title", title),
		logger.String("artist", artist),
		logger.String("album", album))

	// 生成安全的文件名
	generateStart := time.Now()
	safeBaseFilename := generateSafeFilenamePrefix(title, artist, album)
	trackFileExt := filepath.Ext(trackHeader.Filename)
	if trackFileExt == "" {
		trackFileExt = ".dat"
	}
	trackStoreFileName := safeBaseFilename + trackFileExt

	// 设置文件路径
	minioTrackPath := "audio/" + trackStoreFileName
	trackFilePath := "/static/audio/" + trackStoreFileName
	logger.Info("生成文件名完成",
		logger.Duration("耗时", time.Since(generateStart)),
		logger.String("safeFilename", safeBaseFilename),
		logger.String("minioPath", minioTrackPath))

	// 处理封面图片（如果存在）
	var coverArtServePath string
	coverFile, coverHeader, err := r.FormFile("coverFile")
	if err == nil {
		defer coverFile.Close()

		// 验证封面文件
		if coverHeader.Size > 10<<20 { // 10MB
			logger.Warn("封面文件过大", logger.Int64("size", coverHeader.Size))
			http.Error(w, "Cover file too large", http.StatusBadRequest)
			return
		}

		coverContentType, err := sniffCoverImage(coverFile)
		if err != nil {
			logger.Error("读取封面文件失败", logger.ErrorField(err))
			http.Error(w, "Failed to read cover file", http.StatusInternalServerError)
			return
		}
		if coverContentType == "" {
			logger.Warn("不支持的封面文件类型", logger.String("contentType", coverHeader.Header.Get("Content-Type")))
			http.Error(w, "Invalid cover file type. Supported formats: JPEG, PNG, GIF, WebP.", http.StatusBadRequest)
			return
		}

		var minioCoverPath string
		minioCoverPath, coverArtServePath = newCoverObject(coverContentType)

		// 上传封面到MinIO
		if err := h.uploadFileToMinio(coverFile, minioCoverPath, coverContentType); err != nil {
			logger.Error("上传封面到MinIO失败", logger.ErrorField(err))
			http.Error(w, "Failed to upload cover to MinIO", http.StatusInternalServerError)
			return
		}
		logger.Info("封面文件上传成功", logger.String("path", minioCoverPath))
	} else if err != http.ErrMissingFile {
		logger.Error("处理封面文件失败", logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Error processing cover file: %v", err), http.StatusBadRequest)
		return
	}

	// 创建track记录
	dbStart := time.Now()
	newTrack := &model.Track{
		UserID:       userID,
		Title:        title,
		Artist:       artist,
		Album:        album,
		FilePath:     trackFilePath,
		CoverArtPath: coverArtServePath,
		Status:       "processing", // 添加状态字段
		Source:       "library",    // 标记来源为library
	}
	trackID, err := h.trackRepo.CreateTrack(newTrack)
	if err != nil {
		logger.Error("创建曲目记录失败",
			logger.ErrorField(err),
			logger.Int64("userId", userID))
		if strings.Contains(strings.ToLower(err.Error()), "unique constraint") || strings.Contains(strings.ToLower(err.Error()), "duplicate entry") {
			http.Error(w, fmt.Sprintf("Failed to create track: A track with a similar name or file path already exists for your account. Original error: %v", err), http.StatusConflict)
		} else {
			http.Error(w, fmt.Sprintf("Failed to create track entry in database: %v", err), http.StatusInternalServerError)
		}
		return
	}
	newTrack.ID = trackID
	logger.Info("创建曲目记录成功",
		logger.Int64("trackId", trackID),
		logger.Duration("耗时", time.Since(dbStart)))

	// 先交给流处理器再回应：multipart 的文件在 handler 返回后由 net/http 删除。
	// 写临时文件是本机拷贝，转码在流处理器的后台进行，不拖慢回应
	if err := h.startTrackStream(trackID, trackFile); err != nil {
		logger.Error("处理上传的音频失败", logger.ErrorField(err), logger.Int64("trackId", trackID))
		http.Error(w, "Failed to process audio file", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"message": "Track upload started",
		"trackId": trackID,
		"track":   newTrack,
	})
}

// startTrackStream 把上传的音频写入临时文件，交给流处理器在后台转码（它在转码结束后删除临时文件），
// 记下曲目的播放列表地址，并按结果把曲目状态写成 completed 或 failed（状态的含义见 T-REL-08）。
// 失败时同时把曲目软删除：上传方已收到失败，曲库与专辑里不该再出现一首放不了的歌（曲库只按 state 过滤）。
// 流按曲目 ID 存放，地址只由 model.LocalStream 派生；曲库上传与专辑上传共用这一处，都在 handler 返回前调用
func (h *APIHandler) startTrackStream(trackID int64, audio io.Reader) error {
	err := h.streamTrack(trackID, audio)
	status := "completed"
	if err != nil {
		status = "failed"
	}
	if statusErr := h.trackRepo.UpdateTrackStatus(trackID, status); statusErr != nil {
		logger.Error("更新曲目状态失败", logger.ErrorField(statusErr), logger.Int64("trackId", trackID), logger.String("status", status))
	}
	if err != nil {
		if stateErr := h.trackRepo.UpdateTrackState(trackID, model.TrackDeleted); stateErr != nil {
			logger.Error("删除处理失败的曲目失败", logger.ErrorField(stateErr), logger.Int64("trackId", trackID))
		}
	}
	return err
}

func (h *APIHandler) streamTrack(trackID int64, audio io.Reader) error {
	tempFile, err := os.CreateTemp("", "upload-*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	_, copyErr := io.Copy(tempFile, audio)
	if err := errors.Join(copyErr, tempFile.Close()); err != nil {
		os.Remove(tempFile.Name())
		return fmt.Errorf("写入临时文件失败: %w", err)
	}

	if err := h.streamProcessor.StartLocal(trackID, tempFile.Name()); err != nil {
		os.Remove(tempFile.Name())
		return fmt.Errorf("流处理失败: %w", err)
	}
	hlsPath := model.LocalStream(trackID).PlaylistURL()
	if err := h.trackRepo.UpdateTrackHLSPath(trackID, hlsPath, 0); err != nil {
		return fmt.Errorf("更新HLS路径失败: %w", err)
	}
	logger.Info("曲目流处理已开始", logger.Int64("trackId", trackID), logger.String("hlsPath", hlsPath))
	return nil
}

// uploadFileToMinio 上传文件到MinIO
func (h *APIHandler) uploadFileToMinio(file multipart.File, objectPath, contentType string) error {
	client := storage.GetMinioClient()
	if client == nil {
		return fmt.Errorf("MinIO client not initialized")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 重置文件指针到开始位置
	if seeker, ok := file.(io.Seeker); ok {
		seeker.Seek(0, io.SeekStart)
	}

	// 读取文件内容到缓冲区
	buffer := &bytes.Buffer{}
	size, err := io.Copy(buffer, file)
	if err != nil {
		return fmt.Errorf("failed to read file: %v", err)
	}

	opts := minio.PutObjectOptions{
		ContentType:      contentType,
		DisableMultipart: true,
	}

	_, err = client.PutObject(ctx, h.cfg.MinioBucket, objectPath, bytes.NewReader(buffer.Bytes()), size, opts)
	if err != nil {
		return fmt.Errorf("failed to upload to MinIO: %v", err)
	}

	return nil
}

// GetTracksHandler retrieves and returns a list of all tracks for the current user.
func (h *APIHandler) GetTracksHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Only GET method is allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get user ID from context (set by AuthMiddleware)
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	// 获取includeAlbum参数（是否包含专辑来源的tracks）
	includeAlbum := r.URL.Query().Get("includeAlbum") == "true"

	tracks, err := h.trackRepo.GetAllTracksByUserID(userID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to retrieve tracks for user %d: %v", userID, err), http.StatusInternalServerError)
		return
	}

	// 根据includeAlbum参数过滤
	if !includeAlbum {
		filteredTracks := make([]*model.Track, 0)
		for _, track := range tracks {
			if track.Source == "library" || track.Source == "" {
				filteredTracks = append(filteredTracks, track)
			}
		}
		tracks = filteredTracks
	}

	writeJSON(w, http.StatusOK, tracks)
}

// StreamHandler serves the HLS playlist for a given track ID.

// UploadCoverHandler 处理封面图片上传
func (h *APIHandler) UploadCoverHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	const maxFileSize = 10 << 20 // 10MB
	if err := r.ParseMultipartForm(maxFileSize); err != nil {
		logger.Error("解析表单失败", logger.ErrorField(err))
		http.Error(w, "Failed to parse form", http.StatusBadRequest)
		return
	}

	artist := r.FormValue("artist")
	album := r.FormValue("album")
	if artist == "" || album == "" {
		logger.Warn("缺少必要字段",
			logger.Bool("hasArtist", artist != ""),
			logger.Bool("hasAlbum", album != ""))
		http.Error(w, "Artist and album are required", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("cover")
	if err != nil {
		logger.Error("获取文件失败", logger.ErrorField(err))
		http.Error(w, "Failed to get cover file", http.StatusBadRequest)
		return
	}
	defer file.Close()

	if header.Size > maxFileSize {
		logger.Warn("文件过大", logger.Int64("size", header.Size))
		http.Error(w, "File too large", http.StatusBadRequest)
		return
	}

	contentType, err := sniffCoverImage(file)
	if err != nil {
		logger.Error("读取封面文件失败", logger.ErrorField(err))
		http.Error(w, "Failed to read cover file", http.StatusInternalServerError)
		return
	}
	if contentType == "" {
		logger.Warn("不支持的文件类型", logger.String("contentType", header.Header.Get("Content-Type")))
		http.Error(w, "Only JPEG, PNG, GIF and WebP images are allowed", http.StatusBadRequest)
		return
	}

	minioCoverPath, servePath := newCoverObject(contentType)

	// 上传到MinIO
	if err := h.uploadFileToMinio(file, minioCoverPath, contentType); err != nil {
		logger.Error("上传到MinIO失败", logger.ErrorField(err))
		http.Error(w, "Failed to upload cover to MinIO", http.StatusInternalServerError)
		return
	}

	response := map[string]string{
		"coverPath": servePath,
	}
	writeJSON(w, http.StatusOK, response)
	logger.Info("封面上传成功",
		logger.String("artist", artist),
		logger.String("album", album),
		logger.String("path", minioCoverPath))
}

// DeleteTrackHandler 软删除track（设置state=0）
func (h *APIHandler) DeleteTrackHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 获取用户ID
	caller, ok := currentUser(w, r)
	if !ok {
		return
	}
	userID := caller.UserID

	// 获取track ID
	vars := mux.Vars(r)
	trackID, err := strconv.ParseInt(vars["id"], 10, 64)
	if err != nil {
		logger.Error("Invalid track ID",
			logger.String("id", vars["id"]),
			logger.ErrorField(err))
		http.Error(w, "Invalid track ID", http.StatusBadRequest)
		return
	}

	// 验证track是否属于当前用户
	track, err := h.trackRepo.GetTrackByID(trackID)
	if err != nil {
		logger.Error("获取track失败",
			logger.Int64("trackId", trackID),
			logger.ErrorField(err))
		http.Error(w, "Failed to get track", http.StatusInternalServerError)
		return
	}

	if track == nil {
		http.Error(w, "Track not found", http.StatusNotFound)
		return
	}

	if track.UserID != userID {
		logger.Warn("用户尝试删除不属于自己的track",
			logger.Int64("userId", userID),
			logger.Int64("trackId", trackID),
			logger.Int64("trackUserId", track.UserID))
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	if err := h.trackRepo.UpdateTrackState(trackID, model.TrackDeleted); err != nil {
		logger.Error("软删除track失败",
			logger.Int64("trackId", trackID),
			logger.ErrorField(err))
		http.Error(w, "Failed to delete track", http.StatusInternalServerError)
		return
	}

	logger.Info("Track软删除成功",
		logger.Int64("trackId", trackID),
		logger.Int64("userId", userID))

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Track deleted successfully",
	})
}
