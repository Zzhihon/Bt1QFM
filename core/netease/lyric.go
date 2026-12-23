package netease

import (
	"fmt"
	"net/url"
)

// LyricUser 歌词贡献者信息
type LyricUser struct {
	ID       int    `json:"id"`
	Status   int    `json:"status"`
	Demand   int    `json:"demand"`
	UserID   int    `json:"userid"`
	Nickname string `json:"nickname"`
	Uptime   int64  `json:"uptime"`
}

// LyricData 歌词数据
type LyricData struct {
	Version int    `json:"version"`
	Lyric   string `json:"lyric"`
}

// LyricResponse 歌词API响应
type LyricResponse struct {
	SGC       bool       `json:"sgc"`
	SFY       bool       `json:"sfy"`
	QFY       bool       `json:"qfy"`
	Code      int        `json:"code"`
	TransUser *LyricUser `json:"transUser,omitempty"`
	LyricUser *LyricUser `json:"lyricUser,omitempty"`
	LRC       LyricData  `json:"lrc"`
	TLyric    *LyricData `json:"tlyric,omitempty"`
	RomaLRC   *LyricData `json:"romalrc,omitempty"`
	YRC       *LyricData `json:"yrc,omitempty"`      // 逐字歌词
	YTLyric   *LyricData `json:"ytlrc,omitempty"`    // 逐字翻译歌词
	YRomaLRC  *LyricData `json:"yromalrc,omitempty"` // 逐字罗马音歌词
	KLyric    *LyricData `json:"klyric,omitempty"`   // 卡拉OK歌词
}

// GetLyric 获取歌词（含翻译、罗马音与逐字歌词）
func (c *Client) GetLyric(songID string) (*LyricResponse, error) {
	var lyric LyricResponse
	if err := c.getJSON(anonymous, "/lyric/new", url.Values{"id": {songID}}, &lyric); err != nil {
		return nil, err
	}
	if lyric.Code != 200 {
		return nil, fmt.Errorf("歌词API返回错误: code=%d", lyric.Code)
	}
	return &lyric, nil
}
