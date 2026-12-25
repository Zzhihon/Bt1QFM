package netease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"

	"Bt1QFM/logger"
)

// 收藏相关的查询以任意 uid、昵称或歌单 id 为参数，一律匿名请求（见 anonymous）。

// userPlaylistPageSize 是 /user/playlist 一页取多少个：代理文档里的默认值，不会撞上上游对 limit 可能有的上限
const userPlaylistPageSize = 30

// maxUserPlaylistPages 是最多翻几页（900 个歌单），上游一直说还有时不至于没完没了地请求
const maxUserPlaylistPages = 30

// UserPlaylists 返回用户的全部歌单：第一页代理的原始响应，playlist 换成逐页取回、按顺序拼起来的完整列表。
// 上游一页默认 30 个，自建与收藏的歌单在同一个列表里；原来只取第一页，第 30 个以后的歌单在收藏页永远看不到。
// ctx 结束时停止翻页：接口不用登录，原来浏览器断开后照样把最多 30 页请求完，循环请求就能让代理出口被网易云限流
func (c *Client) UserPlaylists(ctx context.Context, uid string) (json.RawMessage, error) {
	var first map[string]json.RawMessage
	all := []json.RawMessage{}
	for page := 0; page < maxUserPlaylistPages; page++ {
		query := url.Values{"uid": {uid}, "limit": {strconv.Itoa(userPlaylistPageSize)}, "offset": {strconv.Itoa(page * userPlaylistPageSize)}}
		var reply map[string]json.RawMessage
		if err := c.getJSON(ctx, anonymous, "/user/playlist", query, &reply); err != nil {
			return nil, err
		}
		if first == nil {
			first = reply
		}
		var playlists []json.RawMessage
		if json.Unmarshal(reply["playlist"], &playlists) != nil || len(playlists) == 0 {
			break // 没有这一项或不是数组：到头了（第一页就这样时原样返回）
		}
		all = append(all, playlists...)
		if !hasMorePlaylists(reply["more"], len(playlists)) {
			break
		}
		if page == maxUserPlaylistPages-1 {
			logger.Warn("用户歌单超过翻页上限，后面的没有取", logger.String("uid", uid), logger.Int("playlists", len(all)))
		}
	}
	if _, ok := first["playlist"]; ok {
		first["playlist"], _ = json.Marshal(all)
	}
	if _, ok := first["more"]; ok {
		first["more"] = json.RawMessage("false")
	}
	return json.Marshal(first)
}

// hasMorePlaylists 判断 /user/playlist 后面还有没有：响应里有布尔的 more 就按它，没有时按这一页是否取满
func hasMorePlaylists(more json.RawMessage, got int) bool {
	var flag bool
	if json.Unmarshal(more, &flag) == nil {
		return flag
	}
	return got == userPlaylistPageSize
}

// UserIDs 按昵称（逗号分隔）查询用户 ID，即代理的原始响应
func (c *Client) UserIDs(ctx context.Context, nicknames string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.getJSON(ctx, anonymous, "/get/userids", url.Values{"nicknames": {nicknames}}, &raw)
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
func (c *Client) GetPlaylist(ctx context.Context, id string) (*Playlist, error) {
	query := url.Values{"id": {id}}

	var all struct {
		Songs json.RawMessage `json:"songs"`
	}
	tracksErr := make(chan error, 1)
	go func() { tracksErr <- c.getJSON(ctx, anonymous, "/playlist/track/all", query, &all) }()

	var detail struct {
		Playlist *Playlist `json:"playlist"`
	}
	detailErr := c.getJSON(ctx, anonymous, "/playlist/detail", query, &detail)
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
