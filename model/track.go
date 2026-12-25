package model

import "time"

// Track.State 的取值：删除曲目只是把它置为 TrackDeleted（软删除），曲库只列出 TrackActive 的
const (
	TrackDeleted int8 = 0
	TrackActive  int8 = 1
)

// Track.Status 的取值。只有上传流程写它，没有代码按它判断能不能播放。
// 此外还有 status 列的默认值 "processing"：批次 187 之前新建的曲目都是它，2025-06 加这一列时已有的曲目也被填成它
// （db/migrations/000003），所以它说明不了转码有没有结束，不能按它收拾
const (
	// TrackStatusTranscoding 由 CreateTrack 写入，转码结束前一直是它。转码只在进程里跑，
	// 进程重启时还是它的曲目，转码已经随上一个进程中断（见 server 的 recoverInterruptedTracks）
	TrackStatusTranscoding = "transcoding"
	TrackStatusCompleted   = "completed"
	TrackStatusFailed      = "failed"
)

// Track represents an audio track in the music library.
type Track struct {
	ID              int64     `json:"id"`
	UserID          int64     `json:"userId"`
	Title           string    `json:"title"`
	Artist          string    `json:"artist"`
	Album           string    `json:"album"`
	CoverArtPath    string    `json:"coverArtPath"`    // Relative path to cover art, served via static server
	HLSPlaylistPath string    `json:"hlsPlaylistPath"` // Relative path to HLS playlist, served via static server
	Duration        float32   `json:"duration"`        // Duration in seconds
	Status          string    `json:"status"`          // TrackStatusTranscoding、TrackStatusCompleted、TrackStatusFailed，或旧的 "processing"
	State           int8      `json:"state"`           // TrackActive 或 TrackDeleted
	Source          string    `json:"source"`          // library=直接上传, album=通过专辑上传
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}
