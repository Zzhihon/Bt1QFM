package netease

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"Bt1QFM/config"
	"Bt1QFM/logger"
	// "Bt1QFM/core/audio"
)

// HandleUserPlaylists 处理获取用户歌单列表请求
func (h *NeteaseHandler) HandleUserPlaylists(w http.ResponseWriter, r *http.Request) {
	uid := r.URL.Query().Get("uid")
	if uid == "" {
		http.Error(w, "uid parameter is required", http.StatusBadRequest)
		return
	}

	// 从配置获取网易云API URL
	cfg := config.Load()
	apiURL := fmt.Sprintf("%s/user/playlist?uid=%s", cfg.NeteaseAPIURL, url.QueryEscape(uid))

	// 发送请求到网易云API
	resp, err := http.Get(apiURL)
	if err != nil {
		logger.Error("获取用户歌单失败", logger.ErrorField(err))
		http.Error(w, "Failed to fetch user playlists", http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	// 解析响应
	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		logger.Error("解析用户歌单响应失败", logger.ErrorField(err))
		http.Error(w, "Failed to parse response", http.StatusInternalServerError)
		return
	}

	// 设置响应头
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	// 返回结果
	if err := json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"data":    result,
	}); err != nil {
		logger.Error("编码用户歌单响应失败", logger.ErrorField(err))
	}
}

// HandleGetUserIDs 处理通过用户名获取UID请求
func (h *NeteaseHandler) HandleGetUserIDs(w http.ResponseWriter, r *http.Request) {
	nicknames := r.URL.Query().Get("nicknames")
	if nicknames == "" {
		http.Error(w, "nicknames parameter is required", http.StatusBadRequest)
		return
	}

	// 从配置获取网易云API URL
	cfg := config.Load()
	apiURL := fmt.Sprintf("%s/get/userids?nicknames=%s", cfg.NeteaseAPIURL, url.QueryEscape(nicknames))

	// 发送请求到网易云API
	resp, err := http.Get(apiURL)
	if err != nil {
		logger.Error("获取用户ID失败", logger.ErrorField(err))
		http.Error(w, "Failed to fetch user IDs", http.StatusInternalServerError)
		return
	}
	defer resp.Body.Close()

	// 解析响应
	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		logger.Error("解析用户ID响应失败", logger.ErrorField(err))
		http.Error(w, "Failed to parse response", http.StatusInternalServerError)
		return
	}

	// 设置响应头
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	// 返回结果
	if err := json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"data":    result,
	}); err != nil {
		logger.Error("编码用户ID响应失败", logger.ErrorField(err))
	}
}

// HandlePlaylistDetail 处理获取歌单详情请求
func (h *NeteaseHandler) HandlePlaylistDetail(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "id parameter is required", http.StatusBadRequest)
		return
	}

	// 从配置获取网易云API URL
	cfg := config.Load()

	// 首先获取歌单基本信息
	playlistInfoURL := fmt.Sprintf("%s/playlist/detail?id=%s", cfg.NeteaseAPIURL, url.QueryEscape(id))

	// 发送请求获取歌单基本信息
	playlistResp, err := http.Get(playlistInfoURL)
	if err != nil {
		logger.Error("获取歌单基本信息失败", logger.ErrorField(err))
		http.Error(w, "Failed to fetch playlist info", http.StatusInternalServerError)
		return
	}
	defer playlistResp.Body.Close()

	// 解析歌单基本信息
	var playlistInfo map[string]interface{}
	if err := json.NewDecoder(playlistResp.Body).Decode(&playlistInfo); err != nil {
		logger.Error("解析歌单基本信息响应失败", logger.ErrorField(err))
		http.Error(w, "Failed to parse playlist info", http.StatusInternalServerError)
		return
	}

	// 获取歌单完整歌曲列表
	trackListURL := fmt.Sprintf("%s/playlist/track/all?id=%s", cfg.NeteaseAPIURL, url.QueryEscape(id))

	// 发送请求获取完整歌曲列表
	trackResp, err := http.Get(trackListURL)
	if err != nil {
		logger.Error("获取歌单歌曲列表失败", logger.ErrorField(err))
		http.Error(w, "Failed to fetch track list", http.StatusInternalServerError)
		return
	}
	defer trackResp.Body.Close()

	// 解析歌曲列表
	var trackList map[string]interface{}
	if err := json.NewDecoder(trackResp.Body).Decode(&trackList); err != nil {
		logger.Error("解析歌单歌曲列表响应失败", logger.ErrorField(err))
		http.Error(w, "Failed to parse track list", http.StatusInternalServerError)
		return
	}

	// 合并歌单信息和歌曲列表
	combinedResult := map[string]interface{}{
		"playlist": map[string]interface{}{},
	}

	// 从基本信息中提取歌单信息
	if playlistData, ok := playlistInfo["playlist"].(map[string]interface{}); ok {
		playlistResult := map[string]interface{}{
			"id":          playlistData["id"],
			"name":        playlistData["name"],
			"description": playlistData["description"],
			"coverImgUrl": playlistData["coverImgUrl"],
			"trackCount":  playlistData["trackCount"],
			"creator":     playlistData["creator"],
			"createTime":  playlistData["createTime"],
			"updateTime":  playlistData["updateTime"],
		}

		// 从完整歌曲列表中提取歌曲信息，并检查处理状态
		if songs, ok := trackList["songs"].([]interface{}); ok {
			// 获取 MP3Processor 实例来检查处理状态
			processedSongs := make([]interface{}, len(songs))

			for i, songData := range songs {
				song := songData.(map[string]interface{})
				// songID := fmt.Sprintf("%.0f", song["id"].(float64))

				// 这里可以添加处理状态检查逻辑
				// 注意：需要从全局获取 MP3Processor 实例
				// 或者通过依赖注入的方式传入

				// 添加处理状态信息到歌曲数据中
				song["processing"] = false // 默认不在处理中

				processedSongs[i] = song
			}

			playlistResult["tracks"] = processedSongs
		} else {
			playlistResult["tracks"] = []interface{}{}
		}

		combinedResult["playlist"] = playlistResult
	} else {
		logger.Error("无法解析歌单基本信息")
		http.Error(w, "Failed to parse playlist data", http.StatusInternalServerError)
		return
	}

	// 设置响应头
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	// 返回合并后的结果
	if err := json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"data":    combinedResult,
	}); err != nil {
		logger.Error("编码歌单详情响应失败", logger.ErrorField(err))
	}
}
