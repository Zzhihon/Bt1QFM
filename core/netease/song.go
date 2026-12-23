package netease

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// GetSongURL 获取歌曲的音频下载地址。只做这一次上游查询、没有副作用：它在播放的关键路径上，
// 元数据入库见 RecordSong。
func (c *Client) GetSongURL(songID string) (string, error) {
	url := fmt.Sprintf("%s/song/url/v1?id=%s&level=lossless", c.BaseURL, songID)
	logger.Info("[GetSongURL] 开始获取歌曲URL", logger.String("song_id", songID))

	req, err := c.createRequest("GET", url)
	if err != nil {
		logger.Error("[GetSongURL] 创建请求失败", logger.String("song_id", songID), logger.ErrorField(err))
		return "", fmt.Errorf("创建请求失败: %w", err)
	}

	// 设置cookie确保返回正常码率的url
	req.AddCookie(&http.Cookie{
		Name:  "os",
		Value: "pc",
	})

	// 发送请求
	logger.Debug("[GetSongURL] 发送请求到网易云API", logger.String("song_id", songID))
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		logger.Error("[GetSongURL] 请求失败", logger.String("song_id", songID), logger.ErrorField(err))
		return "", fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	// 检查响应状态码
	if resp.StatusCode != http.StatusOK {
		logger.Error("[GetSongURL] 服务器返回错误状态码", logger.String("song_id", songID), logger.Int("status_code", resp.StatusCode))
		return "", fmt.Errorf("API返回错误状态码: %d", resp.StatusCode)
	}

	// 读取原始响应数据
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.Error("[GetSongURL] 读取响应失败", logger.String("song_id", songID), logger.ErrorField(err))
		return "", fmt.Errorf("读取响应失败: %w", err)
	}

	// 重新创建响应体
	resp.Body = io.NopCloser(bytes.NewBuffer(body))

	var result struct {
		Data []struct {
			ID  int64  `json:"id"`
			URL string `json:"url"`
		} `json:"data"`
		Code int    `json:"code"`
		Msg  string `json:"msg,omitempty"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		logger.Error("[GetSongURL] 解析响应失败", logger.String("song_id", songID), logger.ErrorField(err))
		return "", fmt.Errorf("解析响应失败: %w", err)
	}

	// 检查API返回码
	if result.Code != 200 {
		logger.Error("[GetSongURL] API返回错误", logger.String("song_id", songID), logger.String("msg", result.Msg), logger.Int("code", result.Code))
		return "", fmt.Errorf("API返回错误: %s (code: %d)", result.Msg, result.Code)
	}

	if len(result.Data) == 0 {
		logger.Error("[GetSongURL] 未找到歌曲数据", logger.String("song_id", songID))
		return "", fmt.Errorf("未找到歌曲数据")
	}

	if result.Data[0].URL == "" {
		logger.Warn("[GetSongURL] 歌曲URL为空，可能是版权限制", logger.String("song_id", songID))
		return "", fmt.Errorf("歌曲URL为空，可能是版权限制")
	}

	logger.Info("[GetSongURL] 成功获取歌曲URL", logger.String("song_id", songID))

	return result.Data[0].URL, nil
}

// maxColumnChars 是 netease_song 文本列（utf8mb4 VARCHAR(255)）按字符计的宽度
const maxColumnChars = 255

// RecordSong 把网易云歌曲的元数据写入 netease_song 表（存在则更新），加入歌单时据此补全歌曲信息。
// 需要额外请求一次歌曲详情，所以调用方应放在播放关键路径之外。
func (c *Client) RecordSong(songID, fileURL string) error {
	id, err := strconv.ParseInt(songID, 10, 64)
	if err != nil {
		return fmt.Errorf("歌曲ID无效: %w", err)
	}
	detail, err := c.GetSongDetail(songID)
	if err != nil {
		return fmt.Errorf("获取歌曲详情失败: %w", err)
	}

	artists := make([]string, len(detail.Artists))
	for i, a := range detail.Artists {
		artists[i] = a.Name
	}
	// 地址与封面截断后就没用了，超长时换成可识别的占位
	filePath := fileURL
	if utf8.RuneCountInString(filePath) > maxColumnChars {
		filePath = "netease://" + songID
	}
	coverArtPath := detail.Album.PicURL
	if utf8.RuneCountInString(coverArtPath) > maxColumnChars {
		coverArtPath = "netease://cover/" + songID
	}

	song := &model.NeteaseSongDB{
		ID:              id,
		Title:           truncateChars(detail.Name),
		Artist:          truncateChars(strings.Join(artists, ",")),
		Album:           truncateChars(detail.Album.Name),
		FilePath:        filePath,
		CoverArtPath:    coverArtPath,
		HLSPlaylistPath: fmt.Sprintf("/streams/netease/%s/playlist.m3u8", songID),
		Duration:        float64(detail.Duration) / 1000.0,
	}

	repo := repository.NewNeteaseSongRepository()
	updated, err := repo.UpdateNeteaseSong(song)
	if err != nil {
		return fmt.Errorf("更新歌曲信息失败: %w", err)
	}
	if !updated {
		if _, err := repo.InsertNeteaseSong(song); err != nil {
			return fmt.Errorf("插入歌曲信息失败: %w", err)
		}
	}
	return nil
}

// truncateChars 按字符截断到列宽。按字节切会把中文从中间切开，写入 utf8mb4 列时 MySQL 报 "Incorrect string value"。
func truncateChars(s string) string {
	if utf8.RuneCountInString(s) <= maxColumnChars {
		return s
	}
	return string([]rune(s)[:maxColumnChars-3]) + "..."
}

// GetSongDetail 获取歌曲详情
func (c *Client) GetSongDetail(songID string) (*model.NeteaseSong, error) {
	url := fmt.Sprintf("%s/song/detail?ids=%s", c.BaseURL, songID)
	logger.Info("[GetSongDetail] 开始获取歌曲详情", logger.String("song_id", songID))

	req, err := c.createRequest("GET", url)
	if err != nil {
		logger.Error("[GetSongDetail] 创建请求失败", logger.String("song_id", songID), logger.ErrorField(err))
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		logger.Error("[GetSongDetail] 请求失败", logger.String("song_id", songID), logger.ErrorField(err))
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	var result struct {
		Songs []model.NeteaseSong `json:"songs"`
		Code  int                 `json:"code"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		logger.Error("[GetSongDetail] 解析响应失败", logger.String("song_id", songID), logger.ErrorField(err))
		return nil, fmt.Errorf("解析响应失败: %w", err)
	}

	if len(result.Songs) > 0 {
		logger.Info("[GetSongDetail] 成功获取歌曲详情", logger.String("song_id", songID))
		return &result.Songs[0], nil
	}

	logger.Warn("[GetSongDetail] 未找到歌曲", logger.String("song_id", songID))
	return nil, fmt.Errorf("未找到歌曲")
}

// SearchSongs 搜索歌曲
func (c *Client) SearchSongs(keyword string, limit, offset int) (*model.NeteaseSearchResult, error) {
	params := url.Values{}
	params.Set("keywords", keyword)
	params.Set("limit", fmt.Sprintf("%d", limit))
	params.Set("offset", fmt.Sprintf("%d", offset))

	url := fmt.Sprintf("%s/search?%s", c.BaseURL, params.Encode())
	logger.Info("[SearchSongs] 开始搜索歌曲",
		logger.String("keyword", keyword),
		logger.Int("limit", limit),
		logger.Int("offset", offset))

	req, err := c.createRequest("GET", url)
	if err != nil {
		logger.Error("[SearchSongs] 创建请求失败", logger.ErrorField(err))
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		logger.Error("[SearchSongs] 请求失败", logger.ErrorField(err))
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	// 读取原始响应数据
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.Error("[SearchSongs] 读取响应失败", logger.ErrorField(err))
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}

	// 重新创建响应体
	resp.Body = io.NopCloser(bytes.NewBuffer(body))

	var result struct {
		Result struct {
			Songs []struct {
				ID      int64  `json:"id"`
				Name    string `json:"name"`
				Artists []struct {
					ID        int64  `json:"id"`
					Name      string `json:"name"`
					Img1v1Url string `json:"img1v1Url"`
				} `json:"artists"`
				Album struct {
					ID     int64  `json:"id"`
					Name   string `json:"name"`
					PicID  int64  `json:"picId"`
					PicUrl string `json:"picUrl"` // 添加专辑封面URL
				} `json:"album"`
				Duration int `json:"duration"`
			} `json:"songs"`
			Total int `json:"songCount"`
		} `json:"result"`
		Code int `json:"code"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		logger.Error("[SearchSongs] 解析响应失败", logger.ErrorField(err))
		return nil, fmt.Errorf("解析响应失败: %w", err)
	}

	logger.Info("[SearchSongs] 搜索完成", logger.Int("songs_count", len(result.Result.Songs)))

	// 转换结果
	searchResult := &model.NeteaseSearchResult{
		Total: result.Result.Total,
		Songs: make([]model.NeteaseSong, len(result.Result.Songs)),
	}

	for i, song := range result.Result.Songs {
		// 使用专辑封面URL，如果没有则使用第一个艺术家的图片
		picURL := song.Album.PicUrl
		if picURL == "" && len(song.Artists) > 0 && song.Artists[0].Img1v1Url != "" {
			picURL = song.Artists[0].Img1v1Url
		}

		artists := make([]model.NeteaseArtist, len(song.Artists))
		for j, artist := range song.Artists {
			artists[j] = model.NeteaseArtist{
				ID:   artist.ID,
				Name: artist.Name,
			}
		}

		searchResult.Songs[i] = model.NeteaseSong{
			ID:      song.ID,
			Name:    song.Name,
			Artists: artists,
			Album: model.NeteaseAlbum{
				ID:     song.Album.ID,
				Name:   song.Album.Name,
				PicURL: picURL,
			},
			Duration: song.Duration,
		}
	}

	return searchResult, nil
}

// GetDynamicCover 获取歌曲动态封面
func (c *Client) GetDynamicCover(songID string) (string, error) {
	url := fmt.Sprintf("%s/song/dynamic/cover?id=%s", c.BaseURL, songID)
	logger.Info("[GetDynamicCover] 开始获取动态封面", logger.String("song_id", songID))

	req, err := c.createRequest("GET", url)
	if err != nil {
		logger.Error("[GetDynamicCover] 创建请求失败", logger.String("song_id", songID), logger.ErrorField(err))
		return "", fmt.Errorf("创建请求失败: %w", err)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		logger.Error("[GetDynamicCover] 请求失败", logger.String("song_id", songID), logger.ErrorField(err))
		return "", fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	var result struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			VideoPlayURL string `json:"videoPlayUrl"`
		} `json:"data"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		logger.Error("[GetDynamicCover] 解析响应失败", logger.String("song_id", songID), logger.ErrorField(err))
		return "", fmt.Errorf("解析响应失败: %w", err)
	}

	if result.Code != 200 {
		logger.Error("[GetDynamicCover] API返回错误", logger.String("song_id", songID), logger.String("message", result.Message), logger.Int("code", result.Code))
		return "", fmt.Errorf("API返回错误: %s (code: %d)", result.Message, result.Code)
	}

	if result.Data.VideoPlayURL == "" {
		logger.Warn("[GetDynamicCover] 未找到动态封面", logger.String("song_id", songID))
		return "", nil
	}

	logger.Info("[GetDynamicCover] 成功获取动态封面", logger.String("song_id", songID))
	return result.Data.VideoPlayURL, nil
}
