package netease

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"

	"Bt1QFM/config"
	"Bt1QFM/logger"
	"Bt1QFM/model"
)

// dynamicCoverConcurrency 是单次搜索同时向上游请求动态封面的上限：
// 足以把 20 条结果的等待从 20 个 RTT 压到 3 个，又不至于把上游代理打满。
const dynamicCoverConcurrency = 8

// NeteaseHandler 处理网易云音乐相关的请求
type NeteaseHandler struct {
	client *Client
	config *config.Config
}

// NewNeteaseHandler 创建新的网易云音乐处理器
func NewNeteaseHandler(baseURL string, cfg *config.Config) *NeteaseHandler {
	client := NewClient()
	client.SetBaseURL(baseURL)
	return &NeteaseHandler{
		client: client,
		config: cfg,
	}
}

// SearchResponse 搜索响应结构
type SearchResponse struct {
	Success bool             `json:"success"`
	Data    []SearchSongItem `json:"data"`
	Error   string           `json:"error,omitempty"`
}

// SearchSongItem 搜索结果项
type SearchSongItem struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Artists  []string `json:"artists"`
	Album    string   `json:"album"`
	Duration int      `json:"duration"`
	URL      string   `json:"url,omitempty"`
	PicURL   string   `json:"picUrl,omitempty"`
	VideoURL string   `json:"videoUrl,omitempty"` // 动态封面视频URL
}

// HandleSearch 处理搜索请求
func (h *NeteaseHandler) HandleSearch(w http.ResponseWriter, r *http.Request) {
	// 获取查询参数 - 同时支持 q 和 keywords 两种参数名
	query := r.URL.Query().Get("q")
	if query == "" {
		query = r.URL.Query().Get("keywords")
	}
	if query == "" {
		logger.Error("[HandleSearch] 错误: 缺少搜索关键词")
		json.NewEncoder(w).Encode(SearchResponse{
			Success: false,
			Error:   "请提供搜索关键词",
		})
		return
	}

	// 获取 limit 参数，默认为 3
	limit := 3
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if l, err := parseLimit(limitStr); err == nil && l > 0 {
			limit = l
			if limit > 50 {
				limit = 50 // 最大限制50
			}
		}
	}

	logger.Info("[HandleSearch] 开始搜索歌曲", logger.String("query", query), logger.Int("limit", limit))

	// 使用已实现的SearchSongs函数
	result, err := h.client.SearchSongs(query, limit, 0)
	if err != nil {
		logger.Error("[HandleSearch] 搜索失败", logger.ErrorField(err))
		json.NewEncoder(w).Encode(SearchResponse{
			Success: false,
			Error:   "搜索失败: " + err.Error(),
		})
		return
	}

	logger.Info("[HandleSearch] 搜索成功", logger.Int("songs_count", len(result.Songs)))

	response := SearchResponse{
		Success: true,
		Data:    make([]SearchSongItem, len(result.Songs)),
	}
	for i, song := range result.Songs {
		artistNames := make([]string, len(song.Artists))
		for j, artist := range song.Artists {
			artistNames[j] = artist.Name
		}
		response.Data[i] = SearchSongItem{
			ID:       song.ID,
			Name:     song.Name,
			Artists:  artistNames,
			Album:    song.Album.Name,
			Duration: song.Duration,
			PicURL:   song.Album.PicURL,
		}
	}
	h.fillDynamicCovers(response.Data)

	// 返回结果
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
	logger.Info("[HandleSearch] 搜索请求处理完成")
}

// fillDynamicCovers 以有限并发为每首歌补上动态封面，结果顺序不变。
// 动态封面只是锦上添花：单首失败只记日志，不影响整个搜索结果。
func (h *NeteaseHandler) fillDynamicCovers(items []SearchSongItem) {
	sem := make(chan struct{}, dynamicCoverConcurrency)
	var wg sync.WaitGroup
	for i := range items {
		item := &items[i]
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			videoURL, err := h.client.GetDynamicCover(strconv.FormatInt(item.ID, 10))
			if err != nil {
				logger.Warn("[HandleSearch] 获取动态封面失败", logger.Int64("song_id", item.ID), logger.ErrorField(err))
				return
			}
			item.VideoURL = videoURL
		}()
	}
	wg.Wait()
}

// HandleSongDetail handles requests for Netease song details.
func (h *NeteaseHandler) HandleSongDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// 获取歌曲ID
	ids := r.URL.Query().Get("ids")
	if ids == "" {
		http.Error(w, "Missing required parameter: ids", http.StatusBadRequest)
		return
	}

	// 直接调用网易云API（通过本地代理3000端口）获取原始响应
	url := fmt.Sprintf("%s/song/detail?ids=%s", h.client.BaseURL, ids)
	req, err := h.client.createRequest("GET", url)
	if err != nil {
		logger.Error("[HandleSongDetail] Failed to create request", logger.String("ids", ids), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to create request: %v", err), http.StatusInternalServerError)
		return
	}

	resp, err := h.client.HTTPClient.Do(req)
	if err != nil {
		logger.Error("[HandleSongDetail] Request to proxy failed", logger.String("ids", ids), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Request to proxy failed: %v", err), http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	// 读取原始响应数据
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.Error("[HandleSongDetail] Failed to read response body", logger.String("ids", ids), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to read response body: %v", err), http.StatusInternalServerError)
		return
	}

	// 定义一个临时 struct 来匹配网易云 API 的原始结构
	var tempResult struct {
		Songs []struct {
			ID       int64                 `json:"id"`
			Name     string                `json:"name"`
			Artists  []model.NeteaseArtist `json:"ar"` // 使用 model.NeteaseArtist，但 tag 是 ar
			Album    model.NeteaseAlbum    `json:"al"` // 使用 model.NeteaseAlbum，但 tag 是 al
			Duration int                   `json:"dt"` // 使用 dt
			URL      string                `json:"url"`
			CoverURL string                `json:"coverUrl"`
		} `json:"songs"`
		Code int `json:"code"`
	}

	// 将读取的body重新放入响应体，以便NewDecoder读取
	resp.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))

	// 解析到临时 struct
	if err := json.NewDecoder(resp.Body).Decode(&tempResult); err != nil {
		logger.Error("[HandleSongDetail] Failed to decode JSON response", logger.String("ids", ids), logger.ErrorField(err))
		http.Error(w, fmt.Sprintf("Failed to decode JSON: %v", err), http.StatusInternalServerError)
		return
	}

	// 构建符合前端期望的响应结构
	response := struct {
		Success bool               `json:"success"`
		Data    *model.NeteaseSong `json:"data"`
	}{
		Success: false, // 默认失败
		Data:    nil,
	}

	// 如果解析成功且有歌曲数据，手动映射到 model.NeteaseSong 结构
	if tempResult.Code == 200 && len(tempResult.Songs) > 0 {
		originalSong := tempResult.Songs[0]
		// 手动创建并填充 model.NeteaseSong 结构
		response.Data = &model.NeteaseSong{
			ID:       originalSong.ID,
			Name:     originalSong.Name,
			Artists:  originalSong.Artists,
			Album:    originalSong.Album,
			Duration: originalSong.Duration,
			URL:      originalSong.URL,
			CoverURL: originalSong.Album.PicURL, // 使用 Album 中的 picUrl 作为 CoverURL
			// CreatedAt 可以根据需要设置或忽略
		}
		response.Success = true
	} else {
		logger.Warn("[HandleSongDetail] Proxy returned non-200 code or empty songs list", logger.String("ids", ids))
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// HandleDynamicCover handles requests for Netease dynamic song cover.
func (h *NeteaseHandler) HandleDynamicCover(w http.ResponseWriter, r *http.Request) {
	logger.Info("[HandleDynamicCover] Handling dynamic cover request")

	if r.Method != http.MethodGet {
		http.Error(w, "Only GET method is allowed", http.StatusMethodNotAllowed)
		logger.Error("[HandleDynamicCover] Method not allowed for dynamic cover")
		return
	}

	ids := r.URL.Query().Get("id")
	if ids == "" {
		http.Error(w, "Missing 'id' parameter", http.StatusBadRequest)
		logger.Error("[HandleDynamicCover] Missing 'id' parameter for dynamic cover")
		return
	}

	// 假设 GetDynamicCover 只需要一个 ID
	coverURL, err := h.client.GetDynamicCover(ids)

	// 构建符合前端期望的 JSON 响应结构
	response := struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			VideoPlayURL string `json:"videoPlayUrl"`
		} `json:"data"`
	}{
		Code:    200, // 默认成功
		Message: "",
		Data: struct {
			VideoPlayURL string `json:"videoPlayUrl"`
		}{
			VideoPlayURL: coverURL,
		},
	}

	if err != nil {
		logger.Error("[HandleDynamicCover] Error getting dynamic cover", logger.String("id", ids), logger.ErrorField(err))
		response.Code = 500 // 或者根据错误类型设置其他状态码
		response.Message = fmt.Sprintf("Failed to get dynamic cover: %v", err)
		response.Data.VideoPlayURL = "" // 错误时清空URL
		http.Error(w, response.Message, http.StatusInternalServerError)
		return // 发生错误时提前返回
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		logger.Error("[HandleDynamicCover] Error encoding JSON response", logger.ErrorField(err))
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}

	logger.Info("[HandleDynamicCover] Successfully returned dynamic cover", logger.String("id", ids))
}

// parseLimit 解析limit参数
func parseLimit(s string) (int, error) {
	return strconv.Atoi(s)
}
