package netease

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"Bt1QFM/logger"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// ErrSongNotFound 表示代理正常应答但没有这首歌
var ErrSongNotFound = errors.New("未找到歌曲")

// GetSongURL 获取歌曲的音频下载地址。只做这一次上游查询、没有副作用：它在播放的关键路径上，
// 元数据入库见 RecordSong。
func (c *Client) GetSongURL(songID string) (string, error) {
	var result struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
		Code int    `json:"code"`
		Msg  string `json:"msg,omitempty"`
	}
	query := url.Values{"id": {songID}, "level": {"lossless"}}
	if err := c.getJSON(asPCAccount, "/song/url/v1", query, &result); err != nil {
		return "", err
	}
	switch {
	case result.Code != 200:
		return "", fmt.Errorf("API返回错误: %s (code: %d)", result.Msg, result.Code)
	case len(result.Data) == 0:
		return "", fmt.Errorf("未找到歌曲数据")
	case result.Data[0].URL == "":
		return "", fmt.Errorf("歌曲URL为空，可能是版权限制")
	}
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
		HLSPlaylistPath: model.NeteaseStream(id).PlaylistURL(),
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

// GetSongDetail 获取歌曲详情；ids 可以是逗号分隔的多个 ID，只返回第一首。没有这首歌时返回 ErrSongNotFound
func (c *Client) GetSongDetail(ids string) (*model.NeteaseSong, error) {
	songs, code, err := c.songDetail(ids)
	if err != nil {
		return nil, err
	}
	if code != 200 || len(songs) == 0 {
		return nil, ErrSongNotFound
	}
	return &songs[0], nil
}

// GetSongDetails 一次查询多首歌的详情；上游查不到的歌不在结果里
func (c *Client) GetSongDetails(ids []int64) ([]model.NeteaseSong, error) {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	songs, code, err := c.songDetail(strings.Join(parts, ","))
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("song/detail 返回 code %d", code)
	}
	return songs, nil
}

// songDetail 请求上游 /song/detail（ids 逗号分隔），返回歌曲与上游的 code
func (c *Client) songDetail(ids string) ([]model.NeteaseSong, int, error) {
	var result struct {
		Songs []model.NeteaseSong `json:"songs"`
		Code  int                 `json:"code"`
	}
	err := c.getJSON(asAccount, "/song/detail", url.Values{"ids": {ids}}, &result)
	return result.Songs, result.Code, err
}

// SearchSongs 搜索歌曲
func (c *Client) SearchSongs(keyword string, limit, offset int) (*model.NeteaseSearchResult, error) {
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
					PicUrl string `json:"picUrl"`
				} `json:"album"`
				Duration int `json:"duration"`
			} `json:"songs"`
			Total int `json:"songCount"`
		} `json:"result"`
	}
	query := url.Values{
		"keywords": {keyword},
		"limit":    {strconv.Itoa(limit)},
		"offset":   {strconv.Itoa(offset)},
	}
	if err := c.getJSON(asAccount, "/search", query, &result); err != nil {
		return nil, err
	}

	searchResult := &model.NeteaseSearchResult{
		Total: result.Result.Total,
		Songs: make([]model.NeteaseSong, len(result.Result.Songs)),
	}
	for i, song := range result.Result.Songs {
		// 使用专辑封面URL，如果没有则使用第一个艺术家的图片
		picURL := song.Album.PicUrl
		if picURL == "" && len(song.Artists) > 0 {
			picURL = song.Artists[0].Img1v1Url
		}
		artists := make([]model.NeteaseArtist, len(song.Artists))
		for j, artist := range song.Artists {
			artists[j] = model.NeteaseArtist{ID: artist.ID, Name: artist.Name}
		}
		searchResult.Songs[i] = model.NeteaseSong{
			ID:       song.ID,
			Name:     song.Name,
			Artists:  artists,
			Album:    model.NeteaseAlbum{ID: song.Album.ID, Name: song.Album.Name, PicURL: picURL},
			Duration: song.Duration,
		}
	}
	return searchResult, nil
}

// SearchSongCards 搜索歌曲，返回最多 limit 张歌曲卡片（房间里的 /netease 搜歌与 AI 推荐共用）。
// 搜索结果里的专辑封面不总是准确，用一次批量详情查询换成详情里的封面；详情查询失败时沿用搜索结果的封面。
func (c *Client) SearchSongCards(keyword string, limit int) ([]model.SongCard, error) {
	result, err := c.SearchSongs(keyword, limit, 0)
	if err != nil || len(result.Songs) == 0 {
		return nil, err
	}

	ids := make([]int64, len(result.Songs))
	for i, song := range result.Songs {
		ids[i] = song.ID
	}
	covers := make(map[int64]string, len(ids))
	details, err := c.GetSongDetails(ids)
	if err != nil {
		logger.Warn("批量查询歌曲详情失败，使用搜索结果里的封面", logger.String("keyword", keyword), logger.ErrorField(err))
	}
	for _, detail := range details {
		if detail.Album.PicURL != "" {
			covers[detail.ID] = detail.Album.PicURL
		}
	}

	cards := make([]model.SongCard, len(result.Songs))
	for i, song := range result.Songs {
		artists := make([]string, len(song.Artists))
		for j, artist := range song.Artists {
			artists[j] = artist.Name
		}
		cover, ok := covers[song.ID]
		if !ok {
			cover = song.Album.PicURL
		}
		cards[i] = model.SongCard{
			ID:       strconv.FormatInt(song.ID, 10),
			Name:     song.Name,
			Artists:  artists,
			Album:    song.Album.Name,
			Duration: song.Duration,
			CoverURL: cover,
			HLSURL:   model.NeteaseStream(song.ID).PlaylistURL(),
			Source:   "netease",
		}
	}
	return cards, nil
}

// GetDynamicCover 获取歌曲动态封面的视频地址；歌曲没有动态封面时返回空串
func (c *Client) GetDynamicCover(songID string) (string, error) {
	var result struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			VideoPlayURL string `json:"videoPlayUrl"`
		} `json:"data"`
	}
	if err := c.getJSON(asAccount, "/song/dynamic/cover", url.Values{"id": {songID}}, &result); err != nil {
		return "", err
	}
	if result.Code != 200 {
		return "", fmt.Errorf("API返回错误: %s (code: %d)", result.Message, result.Code)
	}
	return result.Data.VideoPlayURL, nil
}
