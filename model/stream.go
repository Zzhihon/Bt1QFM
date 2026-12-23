package model

import (
	"fmt"
	"strconv"
	"strings"
)

// StreamPlaylistName 是每路 HLS 流的播放列表文件名
const StreamPlaylistName = "playlist.m3u8"

// StreamURLPrefix 是所有流文件 URL 的公共前缀（路由按它挂载 StreamHandler）
const StreamURLPrefix = "/streams/"

// StreamKey 标识一路 HLS 流：本地上传曲目按 trackID，网易云歌曲按歌曲 ID。
//
// 对外约定 "/streams/[netease/]<id>/<file>" 只在这里实现：播放 URL、ffmpeg 的分片前缀、
// 对象存储路径（去掉开头的 "/"）都由它派生，ParseStreamPath 是它的逆运算。
// 这些路径已写进前端、数据库里的 hls 路径与 MinIO 对象键，改格式就是破坏兼容。
type StreamKey struct {
	ID      string
	Netease bool
}

// LocalStream 返回本地上传曲目的流
func LocalStream(trackID int64) StreamKey {
	return StreamKey{ID: strconv.FormatInt(trackID, 10)}
}

// NeteaseStream 返回网易云歌曲的流
func NeteaseStream(songID int64) StreamKey {
	return StreamKey{ID: strconv.FormatInt(songID, 10), Netease: true}
}

func (k StreamKey) dir() string {
	if k.Netease {
		return "streams/netease/" + k.ID
	}
	return "streams/" + k.ID
}

// BaseURL 是流内文件的 URL 前缀（以 "/" 结尾），即 ffmpeg 的 -hls_base_url
func (k StreamKey) BaseURL() string {
	return "/" + k.dir() + "/"
}

// PlaylistURL 是流的播放列表 URL
func (k StreamKey) PlaylistURL() string {
	return k.BaseURL() + StreamPlaylistName
}

// ObjectKey 是流内文件在对象存储中的路径
func (k StreamKey) ObjectKey(fileName string) string {
	return k.dir() + "/" + fileName
}

// ParseStreamPath 解析 "/streams/[netease/]<id>/<file>"，返回流与文件名
func ParseStreamPath(urlPath string) (StreamKey, string, error) {
	parts := strings.Split(strings.TrimPrefix(urlPath, StreamURLPrefix), "/")
	switch {
	case len(parts) >= 3 && parts[0] == "netease":
		return StreamKey{ID: parts[1], Netease: true}, parts[2], nil
	case len(parts) >= 2:
		return StreamKey{ID: parts[0]}, parts[1], nil
	default:
		return StreamKey{}, "", fmt.Errorf("invalid stream path: %s", urlPath)
	}
}
