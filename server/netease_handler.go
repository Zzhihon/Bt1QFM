package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"Bt1QFM/core/netease"
	"Bt1QFM/logger"
	"Bt1QFM/model"
)

// maxSongDetailIDs 是 /api/netease/song/details 一次查询的歌曲数上限（前端按它分批）
const maxSongDetailIDs = 100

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
	PicURL   string   `json:"picUrl,omitempty"`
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

	result, err := h.client.SearchSongs(r.Context(), query, limit, 0)
	if err != nil {
		logger.Error("网易云搜索失败", logger.String("query", query), logger.ErrorField(err))
		writeJSON(w, http.StatusOK, searchResponse{Error: "搜索失败，请稍后再试"})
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
	writeJSON(w, http.StatusOK, searchResponse{Success: true, Data: items})
}

// songDetail 处理 GET /api/netease/song/detail?ids=：只返回第一首；没有这首歌时为 200 且 success 为 false。
// ids 与批量接口一样经 parseSongIDs 校验：原来原样转给上游（带站点账号的 cookie），绕过了批量接口的上限（T-SEC-23）
func (h *neteaseHandler) songDetail(w http.ResponseWriter, r *http.Request) {
	ids, problem := parseSongIDs(r.URL.Query().Get("ids"))
	if problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	songs, err := h.client.GetSongDetails(r.Context(), ids)
	switch {
	case err != nil:
		logger.Error("获取网易云歌曲详情失败", logger.Int64("firstId", ids[0]), logger.Int("count", len(ids)), logger.ErrorField(err))
		http.Error(w, "Failed to fetch song detail", http.StatusInternalServerError)
	case len(songs) == 0:
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "data": nil})
	default:
		song := songs[0]
		song.CoverURL = song.Album.PicURL
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": song})
	}
}

// songDetails 处理 GET /api/netease/song/details?ids=1,2,3：一次返回多首歌的详情（data 是数组，
// 上游查不到的歌不在其中），至多 maxSongDetailIDs 首。前端补全封面、歌手用它，代替逐首请求 /song/detail
func (h *neteaseHandler) songDetails(w http.ResponseWriter, r *http.Request) {
	ids, problem := parseSongIDs(r.URL.Query().Get("ids"))
	if problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	songs, err := h.client.GetSongDetails(r.Context(), ids)
	if err != nil {
		logger.Error("批量获取网易云歌曲详情失败", logger.Int("count", len(ids)), logger.ErrorField(err))
		http.Error(w, "Failed to fetch song details", http.StatusInternalServerError)
		return
	}
	data := make([]model.NeteaseSong, 0, len(songs))
	for _, song := range songs {
		song.CoverURL = song.Album.PicURL
		data = append(data, song)
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}

// parseSongIDs 解析逗号分隔的歌曲 ID：1～maxSongDetailIDs 个正整数。不合法时 problem 是回给客户端的说明
func parseSongIDs(raw string) (ids []int64, problem string) {
	if raw == "" {
		return nil, "Missing required parameter: ids"
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxSongDetailIDs {
		return nil, fmt.Sprintf("Too many ids: at most %d", maxSongDetailIDs)
	}
	ids = make([]int64, len(parts))
	for i, part := range parts {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Sprintf("Invalid id: %q", part)
		}
		ids[i] = id
	}
	return ids, ""
}

// dynamicCover 处理 GET /api/netease/song/dynamic/cover?id=
func (h *neteaseHandler) dynamicCover(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "Missing 'id' parameter", http.StatusBadRequest)
		return
	}
	videoURL, err := h.client.GetDynamicCover(r.Context(), id)
	if err != nil {
		logger.Error("获取动态封面失败", logger.String("id", id), logger.ErrorField(err))
		http.Error(w, "Failed to get dynamic cover", http.StatusInternalServerError)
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
	lyric, err := h.client.GetLyric(r.Context(), id)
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
	raw, err := h.client.UserPlaylists(r.Context(), uid)
	writeNeteaseData(w, raw, err, "Failed to fetch user playlists")
}

// userIDs 处理 GET /api/netease/get/userids?nicknames=
func (h *neteaseHandler) userIDs(w http.ResponseWriter, r *http.Request) {
	nicknames := r.URL.Query().Get("nicknames")
	if nicknames == "" {
		http.Error(w, "nicknames parameter is required", http.StatusBadRequest)
		return
	}
	raw, err := h.client.UserIDs(r.Context(), nicknames)
	writeNeteaseData(w, raw, err, "Failed to fetch user IDs")
}

// playlistDetail 处理 GET /api/netease/playlist/detail?id=：响应为 {success, data: {playlist: {..., tracks}}}
func (h *neteaseHandler) playlistDetail(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "id parameter is required", http.StatusBadRequest)
		return
	}
	playlist, err := h.client.GetPlaylist(r.Context(), id)
	writeNeteaseData(w, map[string]any{"playlist": playlist}, err, "Failed to fetch playlist")
}

// writeNeteaseData 是收藏类接口的统一响应：成功为 200 {success: true, data}，失败为 500 纯文本。
// 本文件的处理函数都只回固定文案、把错误记进日志：上游错误的原文带着网易云代理的内网地址（*url.Error）
func writeNeteaseData(w http.ResponseWriter, data any, err error, failure string) {
	if err != nil {
		logger.Error(failure, logger.ErrorField(err))
		http.Error(w, failure, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}
