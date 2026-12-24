package plugin

import (
	"Bt1QFM/core/netease"
	"Bt1QFM/model"
)

// NeteasePlugin 网易云音乐插件实现
type NeteasePlugin struct {
	client *netease.Client
}

// NewNeteasePlugin 创建网易云音乐插件
func NewNeteasePlugin(client *netease.Client) *NeteasePlugin {
	return &NeteasePlugin{client: client}
}

// Search 搜索歌曲
func (p *NeteasePlugin) Search(query string, limit int) ([]model.SongCard, error) {
	return p.client.SearchSongCards(query, limit)
}
