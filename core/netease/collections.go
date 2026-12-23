package netease

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
)

// 收藏相关的查询以任意 uid、昵称或歌单 id 为参数，一律匿名请求（见 anonymous）。

// UserPlaylists 返回用户的歌单列表，即代理的原始响应
func (c *Client) UserPlaylists(uid string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.getJSON(anonymous, "/user/playlist", url.Values{"uid": {uid}}, &raw)
	return raw, err
}

// UserIDs 按昵称（逗号分隔）查询用户 ID，即代理的原始响应
func (c *Client) UserIDs(nicknames string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.getJSON(anonymous, "/get/userids", url.Values{"nicknames": {nicknames}}, &raw)
	return raw, err
}

// Playlist 是歌单详情。字段原样转发代理的 JSON，代理没给的字段为 null
type Playlist struct {
	ID          json.RawMessage `json:"id"`
	Name        json.RawMessage `json:"name"`
	Description json.RawMessage `json:"description"`
	CoverImgURL json.RawMessage `json:"coverImgUrl"`
	TrackCount  json.RawMessage `json:"trackCount"`
	Creator     json.RawMessage `json:"creator"`
	CreateTime  json.RawMessage `json:"createTime"`
	UpdateTime  json.RawMessage `json:"updateTime"`
	Tracks      json.RawMessage `json:"tracks"` // 解码 /playlist/detail 时是部分歌曲，返回前换成全部歌曲
}

// GetPlaylist 返回歌单信息与全部歌曲：/playlist/detail 里的 tracks 只是一部分，
// 完整列表取自 /playlist/track/all，两次请求并发进行。
func (c *Client) GetPlaylist(id string) (*Playlist, error) {
	query := url.Values{"id": {id}}

	var all struct {
		Songs json.RawMessage `json:"songs"`
	}
	tracksErr := make(chan error, 1)
	go func() { tracksErr <- c.getJSON(anonymous, "/playlist/track/all", query, &all) }()

	var detail struct {
		Playlist *Playlist `json:"playlist"`
	}
	detailErr := c.getJSON(anonymous, "/playlist/detail", query, &detail)
	if err := errors.Join(detailErr, <-tracksErr); err != nil {
		return nil, err
	}
	if detail.Playlist == nil {
		return nil, errors.New("代理响应里没有歌单信息")
	}

	// 歌曲列表缺失或不是数组时按空歌单返回
	detail.Playlist.Tracks = json.RawMessage("[]")
	if bytes.HasPrefix(all.Songs, []byte("[")) {
		detail.Playlist.Tracks = all.Songs
	}
	return detail.Playlist, nil
}
