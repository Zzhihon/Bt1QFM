package server

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"Bt1QFM/core/netease"
	"Bt1QFM/logger"
	"Bt1QFM/model"
)

// maxSongDetailIDs 是 /api/netease/song/details 一次查询的歌曲数上限（前端按它分批）
const maxSongDetailIDs = 100

// dynamicCoverConcurrency 是单次搜索同时向上游请求动态封面的上限：
// 足以把 20 条结果的等待从 20 个 RTT 压到 3 个，又不至于把上游代理打满。
const dynamicCoverConcurrency = 8

// neteaseHandler 把网易云客户端的查询结果写成 /api/netease/* 的响应；与代理通信只经由 netease.Client。
type neteaseHandler struct {
	client *netease.Client
}

func newNeteaseHandler(client *netease.Client) *neteaseHandler {
	return &neteaseHandler{client: client}
}

// searchResponse 是 /api/netease/search 的响应：失败时 HTTP 状态仍为 200，success 为 false
type searchResponse struct {
	Success bool             `json:"success"`
	Data    []searchSongItem `json:"data"`
	Error   string           `json:"error,omitempty"`
}

type searchSongItem struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Artists  []string `json:"artists"`
	Album    string   `json:"album"`
	Duration int      `json:"duration"`
	URL      string   `json:"url,omitempty"`
	PicURL   string   `json:"picUrl,omitempty"`
	VideoURL string   `json:"videoUrl,omitempty"` // 动态封面视频URL
}

// search 处理 GET /api/netease/search?q=|keywords=&limit=（默认 3 条，最多 50 条）
func (h *neteaseHandler) search(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		query = r.URL.Query().Get("keywords")
	}
	if query == "" {
		writeJSON(w, http.StatusOK, searchResponse{Error: "请提供搜索关键词"})
		return
	}
	limit := 3
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = min(l, 50)
	}

	result, err := h.client.SearchSongs(query, limit, 0)
	if err != nil {
		logger.Error("网易云搜索失败", logger.String("query", query), logger.ErrorField(err))
		writeJSON(w, http.StatusOK, searchResponse{Error: "搜索失败: " + err.Error()})
		return
	}

	items := make([]searchSongItem, len(result.Songs))
	for i, song := range result.Songs {
		artistNames := make([]string, len(song.Artists))
		for j, artist := range song.Artists {
			artistNames[j] = artist.Name
		}
		items[i] = searchSongItem{
			ID:       song.ID,
			Name:     song.Name,
			Artists:  artistNames,
			Album:    song.Album.Name,
			Duration: song.Duration,
			PicURL:   song.Album.PicURL,
		}
	}
	h.fillDynamicCovers(items)
	writeJSON(w, http.StatusOK, searchResponse{Success: true, Data: items})
}

// fillDynamicCovers 以有限并发为每首歌补上动态封面，结果顺序不变。
// 动态封面只是锦上添花：单首失败只记日志，不影响整个搜索结果。
func (h *neteaseHandler) fillDynamicCovers(items []searchSongItem) {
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
				logger.Warn("获取动态封面失败", logger.Int64("song_id", item.ID), logger.ErrorField(err))
				return
			}
			item.VideoURL = videoURL
		}()
	}
	wg.Wait()
}

// songDetail 处理 GET /api/netease/song/detail?ids=：只返回第一首；没有这首歌时为 200 且 success 为 false
func (h *neteaseHandler) songDetail(w http.ResponseWriter, r *http.Request) {
	ids := r.URL.Query().Get("ids")
	if ids == "" {
		http.Error(w, "Missing required parameter: ids", http.StatusBadRequest)
		return
	}
	song, err := h.client.GetSongDetail(ids)
	switch {
	case errors.Is(err, netease.ErrSongNotFound):
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "data": nil})
	case err != nil:
		logger.Error("获取网易云歌曲详情失败", logger.String("ids", ids), logger.ErrorField(err))
		http.Error(w, "Failed to fetch song detail: "+err.Error(), http.StatusInternalServerError)
	default:
		song.CoverURL = song.Album.PicURL
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": song})
	}
}

// songDetails 处理 GET /api/netease/song/details?ids=1,2,3：一次返回多首歌的详情（data 是数组，
// 上游查不到的歌不在其中），至多 maxSongDetailIDs 首。前端补全封面、歌手用它，代替逐首请求 /song/detail
func (h *neteaseHandler) songDetails(w http.ResponseWriter, r *http.Request) {
	ids, err := parseSongIDs(r.URL.Query().Get("ids"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	songs, err := h.client.GetSongDetails(ids)
	if err != nil {
		logger.Error("批量获取网易云歌曲详情失败", logger.Int("count", len(ids)), logger.ErrorField(err))
		http.Error(w, "Failed to fetch song details: "+err.Error(), http.StatusInternalServerError)
		return
	}
	data := make([]model.NeteaseSong, 0, len(songs))
	for _, song := range songs {
		song.CoverURL = song.Album.PicURL
		data = append(data, song)
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}

// parseSongIDs 解析逗号分隔的歌曲 ID：1～maxSongDetailIDs 个正整数
func parseSongIDs(raw string) ([]int64, error) {
	if raw == "" {
		return nil, errors.New("Missing required parameter: ids")
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxSongDetailIDs {
		return nil, fmt.Errorf("Too many ids: at most %d", maxSongDetailIDs)
	}
	ids := make([]int64, len(parts))
	for i, part := range parts {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("Invalid id: %q", part)
		}
		ids[i] = id
	}
	return ids, nil
}

// dynamicCover 处理 GET /api/netease/song/dynamic/cover?id=
func (h *neteaseHandler) dynamicCover(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "Missing 'id' parameter", http.StatusBadRequest)
		return
	}
	videoURL, err := h.client.GetDynamicCover(id)
	if err != nil {
		logger.Error("获取动态封面失败", logger.String("id", id), logger.ErrorField(err))
		http.Error(w, "Failed to get dynamic cover: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"code":    200,
		"message": "",
		"data":    map[string]string{"videoPlayUrl": videoURL},
	})
}

// lyric 处理 GET /api/netease/lyric/new?id=：成功时原样返回网易云的歌词结构；
// 失败时仍返回同样的结构（code 500、歌词为空），前端按无歌词显示
func (h *neteaseHandler) lyric(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing song ID parameter"})
		return
	}
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid song ID format"})
		return
	}
	lyric, err := h.client.GetLyric(id)
	if err != nil {
		logger.Error("获取歌词失败", logger.String("songId", id), logger.ErrorField(err))
		writeJSON(w, http.StatusInternalServerError, netease.LyricResponse{Code: 500})
		return
	}
	writeJSON(w, http.StatusOK, lyric)
}

// userPlaylists 处理 GET /api/netease/user/playlist?uid=
func (h *neteaseHandler) userPlaylists(w http.ResponseWriter, r *http.Request) {
	uid := r.URL.Query().Get("uid")
	if uid == "" {
		http.Error(w, "uid parameter is required", http.StatusBadRequest)
		return
	}
	raw, err := h.client.UserPlaylists(uid)
	writeNeteaseData(w, raw, err, "Failed to fetch user playlists")
}

// userIDs 处理 GET /api/netease/get/userids?nicknames=
func (h *neteaseHandler) userIDs(w http.ResponseWriter, r *http.Request) {
	nicknames := r.URL.Query().Get("nicknames")
	if nicknames == "" {
		http.Error(w, "nicknames parameter is required", http.StatusBadRequest)
		return
	}
	raw, err := h.client.UserIDs(nicknames)
	writeNeteaseData(w, raw, err, "Failed to fetch user IDs")
}

// playlistDetail 处理 GET /api/netease/playlist/detail?id=：响应为 {success, data: {playlist: {..., tracks}}}
func (h *neteaseHandler) playlistDetail(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "id parameter is required", http.StatusBadRequest)
		return
	}
	playlist, err := h.client.GetPlaylist(id)
	writeNeteaseData(w, map[string]any{"playlist": playlist}, err, "Failed to fetch playlist")
}

// writeNeteaseData 是收藏类接口的统一响应：成功为 200 {success: true, data}，失败为 500 纯文本
func writeNeteaseData(w http.ResponseWriter, data any, err error, failure string) {
	if err != nil {
		logger.Error(failure, logger.ErrorField(err))
		http.Error(w, failure, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}
