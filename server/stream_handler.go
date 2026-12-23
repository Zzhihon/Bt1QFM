package server

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"Bt1QFM/core/audio"
	"Bt1QFM/logger"
)

// StreamHandler 处理 HLS 流媒体请求
type StreamHandler struct {
	streamProcessor *audio.StreamProcessor
}

// NewStreamHandler 创建 StreamHandler 实例
func NewStreamHandler(streamProcessor *audio.StreamProcessor) *StreamHandler {
	return &StreamHandler{streamProcessor: streamProcessor}
}

// streamRequest 封装请求参数
type streamRequest struct {
	streamID  string
	fileName  string
	isNetease bool
}

// parseStreamPath 解析流媒体路径
// 格式: /streams/[netease/]streamID/filename
func parseStreamPath(urlPath string) (*streamRequest, error) {
	path := strings.TrimPrefix(urlPath, "/streams/")
	parts := strings.Split(path, "/")

	switch {
	case len(parts) >= 3 && parts[0] == "netease":
		return &streamRequest{
			streamID:  parts[1],
			fileName:  parts[2],
			isNetease: true,
		}, nil
	case len(parts) >= 2:
		return &streamRequest{
			streamID:  parts[0],
			fileName:  parts[1],
			isNetease: false,
		}, nil
	default:
		return nil, fmt.Errorf("invalid stream path: %s", urlPath)
	}
}

// ServeHTTP 实现 http.Handler 接口
func (h *StreamHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, err := parseStreamPath(r.URL.Path)
	if err != nil {
		http.Error(w, "Invalid stream path", http.StatusBadRequest)
		return
	}

	// 正在处理中的歌曲
	if h.streamProcessor.IsProcessing(req.streamID) {
		h.handleProcessingStream(w, req)
		return
	}

	// 尝试直接获取已存在的文件
	data, contentType, err := h.streamProcessor.StreamGet(req.streamID, req.fileName, req.isNetease)
	if err == nil {
		h.writeStreamResponse(w, data, contentType, false)
		return
	}

	// 网易云歌曲未找到，触发重新处理
	if req.isNetease && req.fileName == "playlist.m3u8" {
		h.handleNeteaseReprocess(w, req)
		return
	}

	logger.Warn("获取流分片失败",
		logger.String("streamId", req.streamID),
		logger.String("fileName", req.fileName),
		logger.ErrorField(err))
	http.Error(w, "File not found", http.StatusNotFound)
}

// handleProcessingStream 处理正在转码中的流请求
func (h *StreamHandler) handleProcessingStream(w http.ResponseWriter, req *streamRequest) {
	if req.fileName == "playlist.m3u8" {
		h.handleProgressivePlaylist(w, req)
		return
	}

	// 非 m3u8 请求，尝试获取已完成的分片
	h.handleSegmentRequest(w, req)
}

// handleProgressivePlaylist 处理渐进式播放列表请求
func (h *StreamHandler) handleProgressivePlaylist(w http.ResponseWriter, req *streamRequest) {
	hlsState := audio.GetProgressiveHLSManager().GetState(req.streamID)

	// 已有足够分片可用，直接返回（智能判断）
	if hlsState != nil && hlsState.HasEnoughSegmentsToPlay() {
		h.writeM3U8Response(w, hlsState)
		return
	}

	// 等待足够分片生成（最多 15 秒）
	logger.Info("等待足够分片生成...",
		logger.String("streamId", req.streamID),
		logger.Bool("isNetease", req.isNetease))

	if hlsState = h.waitForPlayable(req.streamID, 15*time.Second); hlsState != nil {
		h.writeM3U8Response(w, hlsState)
		return
	}
	if h.serveStored(w, req) {
		return
	}

	logger.Warn("等待分片超时",
		logger.String("streamId", req.streamID))
	http.Error(w, "Processing in progress, please retry", http.StatusAccepted)
}

// handleSegmentRequest 处理分片请求
func (h *StreamHandler) handleSegmentRequest(w http.ResponseWriter, req *streamRequest) {
	logger.Info("检测到歌曲正在处理中，尝试获取已完成分片",
		logger.String("streamId", req.streamID),
		logger.String("fileName", req.fileName),
		logger.Bool("isNetease", req.isNetease))

	// 先尝试直接获取
	data, contentType, err := h.streamProcessor.StreamGet(req.streamID, req.fileName, req.isNetease)
	if err == nil {
		h.writeStreamResponse(w, data, contentType, false)
		return
	}

	// 短暂等待分片就绪（最多 3 秒）
	logger.Info("分片尚未就绪，短暂等待",
		logger.String("streamId", req.streamID),
		logger.String("fileName", req.fileName))

	data, contentType = h.waitForSegment(req, 3*time.Second)
	if data != nil {
		h.writeStreamResponse(w, data, contentType, false)
		return
	}

	logger.Warn("等待分片超时",
		logger.String("streamId", req.streamID),
		logger.String("fileName", req.fileName))
	http.Error(w, "Segment not ready", http.StatusNotFound)
}

// handleNeteaseReprocess 网易云歌曲的流不存在：启动（或等待已在进行的）处理，并渐进式返回播放列表
func (h *StreamHandler) handleNeteaseReprocess(w http.ResponseWriter, req *streamRequest) {
	if h.streamProcessor.StartNetease(req.streamID) {
		logger.Info("网易云歌曲资源未找到，开始处理", logger.String("streamId", req.streamID))
	} else {
		logger.Info("歌曲正在被其他请求处理，等待其结果", logger.String("streamId", req.streamID))
	}

	if hlsState := h.waitForPlayable(req.streamID, 30*time.Second); hlsState != nil {
		logger.Info("渐进式播放：分片已就绪",
			logger.String("streamId", req.streamID),
			logger.Int("segmentCount", hlsState.GetCompletedSegmentCount()),
			logger.Bool("isComplete", !hlsState.IsProcessing()))
		h.writeM3U8Response(w, hlsState)
		return
	}
	if h.serveStored(w, req) {
		return
	}
	http.Error(w, "File not found", http.StatusNotFound)
}

// waitForPlayable 轮询直到已有足够分片可以开始播放（返回其状态），或处理已结束、超时（返回 nil）
func (h *StreamHandler) waitForPlayable(streamID string, timeout time.Duration) *audio.ProgressiveHLSState {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for time.Now().Before(deadline) {
		<-ticker.C
		hlsState := audio.GetProgressiveHLSManager().GetState(streamID)
		if hlsState != nil && hlsState.HasEnoughSegmentsToPlay() {
			return hlsState
		}
		if !h.streamProcessor.IsProcessing(streamID) {
			return nil
		}
	}
	return nil
}

// serveStored 从存储层读取请求的文件并写回；不存在时返回 false 且不写任何内容
func (h *StreamHandler) serveStored(w http.ResponseWriter, req *streamRequest) bool {
	data, contentType, err := h.streamProcessor.StreamGet(req.streamID, req.fileName, req.isNetease)
	if err != nil {
		return false
	}
	h.writeStreamResponse(w, data, contentType, false)
	return true
}

// waitForSegment 等待分片就绪
func (h *StreamHandler) waitForSegment(req *streamRequest, timeout time.Duration) ([]byte, string) {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for time.Now().Before(deadline) {
		<-ticker.C
		data, contentType, err := h.streamProcessor.StreamGet(req.streamID, req.fileName, req.isNetease)
		if err == nil {
			return data, contentType
		}
	}
	return nil, ""
}

// writeStreamResponse 写入流媒体响应
func (h *StreamHandler) writeStreamResponse(w http.ResponseWriter, data []byte, contentType string, noCache bool) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if noCache {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000")
	}

	if _, err := w.Write(data); err != nil {
		logger.Error("写入响应失败", logger.ErrorField(err))
	}
}

// writeM3U8Response 写入 M3U8 响应
func (h *StreamHandler) writeM3U8Response(w http.ResponseWriter, hlsState *audio.ProgressiveHLSState) {
	content := hlsState.GenerateM3U8()
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	if hlsState.IsProcessing() {
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000")
	}

	w.Write([]byte(content))
}
