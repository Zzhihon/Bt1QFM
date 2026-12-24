package model

import (
	"fmt"
	"regexp"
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

// Dir 是流的目录 "streams/[netease/]<id>"（不以 "/" 开头）：URL、对象存储路径与本地临时目录都在它下面
func (k StreamKey) Dir() string {
	if k.Netease {
		return "streams/netease/" + k.ID
	}
	return "streams/" + k.ID
}

// BaseURL 是流内文件的 URL 前缀（以 "/" 结尾），即 ffmpeg 的 -hls_base_url
func (k StreamKey) BaseURL() string {
	return "/" + k.Dir() + "/"
}

// PlaylistURL 是流的播放列表 URL
func (k StreamKey) PlaylistURL() string {
	return k.BaseURL() + StreamPlaylistName
}

// ObjectKey 是流内文件在对象存储中的路径
func (k StreamKey) ObjectKey(fileName string) string {
	return k.Dir() + "/" + fileName
}

// streamName 是流 ID 与文件名允许的形式：不含路径分隔符，不以 "." 开头（排除 "."、".." 与隐藏文件）。
// 两者会被拼进本地临时目录与对象存储的路径，ParseStreamPath 是外部输入进入存储层的唯一关口。
var streamName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

// ParseStreamPath 解析 "/streams/[netease/]<id>/<file>"，返回流与文件名；
// 段数不对，或 ID、文件名不是简单名字时报错。
func ParseStreamPath(urlPath string) (StreamKey, string, error) {
	invalid := fmt.Errorf("invalid stream path: %s", urlPath)
	rest, ok := strings.CutPrefix(urlPath, StreamURLPrefix)
	if !ok {
		return StreamKey{}, "", invalid
	}

	var key StreamKey
	var fileName string
	switch parts := strings.Split(rest, "/"); {
	case len(parts) == 3 && parts[0] == "netease":
		key, fileName = StreamKey{ID: parts[1], Netease: true}, parts[2]
	case len(parts) == 2:
		key, fileName = StreamKey{ID: parts[0]}, parts[1]
	default:
		return StreamKey{}, "", invalid
	}
	if !streamName.MatchString(key.ID) || !streamName.MatchString(fileName) {
		return StreamKey{}, "", invalid
	}
	return key, fileName, nil
}
