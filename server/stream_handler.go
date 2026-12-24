package server

import (
	"context"
	"net/http"
	"time"

	"Bt1QFM/core/audio"
	"Bt1QFM/logger"
	"Bt1QFM/model"
)

// StreamHandler 处理 HLS 流媒体请求
type StreamHandler struct {
	streamProcessor *audio.StreamProcessor
	// playlistWait 是播放列表请求等到可以开播的最长时间，默认 defaultPlaylistWait；测试可缩短
	playlistWait time.Duration
}

// defaultPlaylistWait 比前端 HEAD 探测的超时（PlayerContext 的 PROBE_TIMEOUT_MS，15 秒）短：
// 等不到时前端拿到明确的 503，而不是自己超时中止
const defaultPlaylistWait = 12 * time.Second

// NewStreamHandler 创建 StreamHandler 实例
func NewStreamHandler(streamProcessor *audio.StreamProcessor) *StreamHandler {
	return &StreamHandler{streamProcessor: streamProcessor, playlistWait: defaultPlaylistWait}
}

// streamRequest 是一次流文件请求：哪路流的哪个文件
type streamRequest struct {
	key      model.StreamKey
	fileName string
}

// ServeHTTP 实现 http.Handler 接口
func (h *StreamHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, fileName, err := model.ParseStreamPath(r.URL.Path)
	if err != nil {
		http.Error(w, "Invalid stream path", http.StatusBadRequest)
		return
	}
	req := &streamRequest{key: key, fileName: fileName}

	// 正在处理中的歌曲
	if h.streamProcessor.IsProcessing(req.key) {
		h.handleProcessingStream(w, r, req)
		return
	}

	// 尝试直接获取已存在的文件
	data, contentType, err := h.streamProcessor.StreamGet(req.key, req.fileName)
	if err == nil {
		writeStream(w, req.fileName, data, contentType)
		return
	}

	// 网易云歌曲未找到，触发重新处理
	if req.key.Netease && req.fileName == model.StreamPlaylistName {
		h.handleNeteaseReprocess(w, r, req)
		return
	}

	logger.Warn("获取流分片失败",
		logger.String("stream", req.key.Dir()),
		logger.String("fileName", req.fileName),
		logger.ErrorField(err))
	http.Error(w, "File not found", http.StatusNotFound)
}

// handleProcessingStream 处理正在转码中的流请求
func (h *StreamHandler) handleProcessingStream(w http.ResponseWriter, r *http.Request, req *streamRequest) {
	if req.fileName == model.StreamPlaylistName {
		h.servePlaylistWhenPlayable(w, r, req)
		return
	}
	h.handleSegmentRequest(w, r, req)
}

// handleSegmentRequest 返回正在转码的流里的一个分片：还没生成时至多等 3 秒
func (h *StreamHandler) handleSegmentRequest(w http.ResponseWriter, r *http.Request, req *streamRequest) {
	data, contentType := h.waitForSegment(r.Context(), req, 3*time.Second)
	if data != nil {
		writeStream(w, req.fileName, data, contentType)
		return
	}
	if r.Context().Err() != nil {
		return // 客户端已经走了
	}
	logger.Warn("等待分片超时",
		logger.String("stream", req.key.Dir()),
		logger.String("fileName", req.fileName))
	http.Error(w, "Segment not ready", http.StatusNotFound)
}

// handleNeteaseReprocess 网易云歌曲的流不存在：启动（或等待已在进行的）处理，并渐进式返回播放列表
func (h *StreamHandler) handleNeteaseReprocess(w http.ResponseWriter, r *http.Request, req *streamRequest) {
	if h.streamProcessor.StartNetease(req.key.ID) {
		logger.Info("网易云歌曲资源未找到，开始处理", logger.String("stream", req.key.Dir()))
	} else {
		logger.Info("歌曲正在被其他请求处理，等待其结果", logger.String("stream", req.key.Dir()))
	}
	h.servePlaylistWhenPlayable(w, r, req)
}

// servePlaylistWhenPlayable 是正在处理的流的播放列表请求（转码中、或刚开始重新处理的网易云歌曲）共用的一处：
// 至多等 playlistWait，有足够分片开播就返回渐进式播放列表；处理已经结束就读存储。都没有时，
// 仍在处理回 503 并带 Retry-After，处理已结束（失败）回 404。客户端断开时立即放弃。
// 原来这里有两份：一份等 15 秒后回 202 加一段文字（前端的 HEAD 探测把 2xx 当成功，hls.js 拿到的不是 M3U8），
// 一份等 30 秒后回 404（前端 15 秒就放弃了）；两份都不看请求的 context
func (h *StreamHandler) servePlaylistWhenPlayable(w http.ResponseWriter, r *http.Request, req *streamRequest) {
	if hlsState := h.waitForPlayable(r.Context(), req.key, h.playlistWait); hlsState != nil {
		writeProgressivePlaylist(w, hlsState)
		return
	}
	if r.Context().Err() != nil {
		return // 客户端已经走了
	}
	if h.serveStored(w, req) {
		return
	}
	if h.streamProcessor.IsProcessing(req.key) {
		logger.Warn("等待分片超时", logger.String("stream", req.key.Dir()))
		w.Header().Set("Retry-After", "2")
		http.Error(w, "Stream is still being prepared, please retry", http.StatusServiceUnavailable)
		return
	}
	http.Error(w, "File not found", http.StatusNotFound)
}

// waitForPlayable 先查一次、再每 100 毫秒查一次，直到已有足够分片可以开始播放（返回其状态），
// 或处理已结束、超时、ctx 结束（返回 nil）
func (h *StreamHandler) waitForPlayable(ctx context.Context, key model.StreamKey, timeout time.Duration) *audio.ProgressiveHLSState {
	var playable *audio.ProgressiveHLSState
	poll(ctx, timeout, func() bool {
		hlsState := audio.GetProgressiveHLSManager().GetState(key)
		if hlsState != nil && hlsState.HasEnoughSegmentsToPlay() {
			playable = hlsState
			return true
		}
		return !h.streamProcessor.IsProcessing(key)
	})
	return playable
}

// waitForSegment 等待分片出现在存储里（先查一次），超时或 ctx 结束时返回 nil
func (h *StreamHandler) waitForSegment(ctx context.Context, req *streamRequest, timeout time.Duration) ([]byte, string) {
	var data []byte
	var contentType string
	poll(ctx, timeout, func() bool {
		var err error
		data, contentType, err = h.streamProcessor.StreamGet(req.key, req.fileName)
		return err == nil
	})
	return data, contentType
}

// poll 立即调用一次 done，之后每 100 毫秒一次，直到它返回 true、超时或 ctx 结束
func poll(ctx context.Context, timeout time.Duration, done func() bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for !done() {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// serveStored 从存储层读取请求的文件并写回；不存在时返回 false 且不写任何内容
func (h *StreamHandler) serveStored(w http.ResponseWriter, req *streamRequest) bool {
	data, contentType, err := h.streamProcessor.StreamGet(req.key, req.fileName)
	if err != nil {
		return false
	}
	writeStream(w, req.fileName, data, contentType)
	return true
}

// writeStream 写回流里的文件 fileName。分片写成后内容不再变，允许浏览器与 CDN 长期缓存。
// 播放列表一律每次重新获取（只有几 KB）：仍在增长的渐进式播放列表自不必说；本地临时目录里的播放列表也不一定是最终的——
// 转码中途失败时它没有结尾，分片上传失败时 MinIO 里没有它。两种情况下网易云歌曲都要等临时目录清理后由下一次请求重新处理
// （本地曲目这时已作废，见 core/audio 的 persistPlaylist）。
// 原来从存储读到的播放列表一律缓存一年，浏览器之后不再请求它，重新处理就触发不了
func writeStream(w http.ResponseWriter, fileName string, data []byte, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if fileName == model.StreamPlaylistName {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000")
	}
	if _, err := w.Write(data); err != nil {
		logger.Error("写入响应失败", logger.ErrorField(err))
	}
}

// writeProgressivePlaylist 写回按已完成分片生成的播放列表
func writeProgressivePlaylist(w http.ResponseWriter, hlsState *audio.ProgressiveHLSState) {
	writeStream(w, model.StreamPlaylistName, []byte(hlsState.GenerateM3U8()), "application/vnd.apple.mpegurl")
}
