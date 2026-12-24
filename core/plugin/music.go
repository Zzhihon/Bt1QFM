package plugin

import "Bt1QFM/model"

// MusicPlugin 是 AI 推荐用的音乐来源：按搜索词返回歌曲卡片
type MusicPlugin interface {
	// Search 按 query 搜索，最多返回 limit 张歌曲卡片
	Search(query string, limit int) ([]model.SongCard, error)
}
