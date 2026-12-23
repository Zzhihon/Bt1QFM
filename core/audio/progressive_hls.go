package audio

import (
	"fmt"
	"strings"
	"sync"

	"Bt1QFM/logger"
)

// 开始播放所需的最小连续分片数：转码完成时 1 个即可，转码中留 2 个作为缓冲。
const (
	MinSegmentsWhenComplete   = 1
	MinSegmentsWhenProcessing = 2
)

// ProgressiveHLSState 渐进式 HLS 状态：转码还在进行时就能下发播放列表。
//
// 分片由多个 worker 并行登记，完成顺序不确定；而 EVENT 播放列表只允许在末尾追加。
// 因此播放列表与"可播放分片数"都只认从 0 开始的连续前缀——中间的空洞会让播放器跳段或错位。
type ProgressiveHLSState struct {
	streamID        string
	baseURL         string
	segmentDuration float64

	mu            sync.RWMutex
	durations     map[int]float64 // 已登记分片索引 -> 时长（秒）
	complete      bool
	totalDuration float64 // 转码完成后才有
}

// ProgressiveHLSManager 管理所有渐进式 HLS 会话
type ProgressiveHLSManager struct {
	states map[string]*ProgressiveHLSState
	mu     sync.RWMutex
}

// NewProgressiveHLSManager 创建管理器
func NewProgressiveHLSManager() *ProgressiveHLSManager {
	return &ProgressiveHLSManager{states: make(map[string]*ProgressiveHLSState)}
}

// CreateState 创建新的渐进式 HLS 状态（覆盖同一 streamID 的旧状态）
func (m *ProgressiveHLSManager) CreateState(streamID string, isNetease bool, segmentDuration float64) *ProgressiveHLSState {
	state := &ProgressiveHLSState{
		streamID:        streamID,
		baseURL:         streamBaseURL(streamID, isNetease),
		segmentDuration: segmentDuration,
		durations:       make(map[int]float64),
	}

	m.mu.Lock()
	m.states[streamID] = state
	m.mu.Unlock()

	logger.Info("创建渐进式HLS状态",
		logger.String("streamId", streamID),
		logger.Bool("isNetease", isNetease))
	return state
}

// GetState 获取状态
func (m *ProgressiveHLSManager) GetState(streamID string) *ProgressiveHLSState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.states[streamID]
}

// RemoveState 移除状态
func (m *ProgressiveHLSManager) RemoveState(streamID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.states, streamID)
}

// streamBaseURL 是播放列表里分片 URL 的前缀，与 ffmpeg 的 -hls_base_url 保持一致。
func streamBaseURL(streamID string, isNetease bool) string {
	if isNetease {
		return fmt.Sprintf("/streams/netease/%s/", streamID)
	}
	return fmt.Sprintf("/streams/%s/", streamID)
}

// AddSegment 登记一个已可读取的分片
func (s *ProgressiveHLSState) AddSegment(segmentIndex int, duration float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.durations[segmentIndex] = duration
}

// MarkComplete 标记转码完成
func (s *ProgressiveHLSState) MarkComplete(totalDuration float64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.complete = true
	s.totalDuration = totalDuration

	logger.Info("渐进式HLS转码完成",
		logger.String("streamId", s.streamID),
		logger.Int("totalSegments", len(s.durations)),
		logger.Int("contiguousSegments", s.contiguousLocked()),
		logger.Float64("totalDuration", totalDuration))
}

// contiguousLocked 返回从 0 开始连续登记的分片数（调用方持有锁）
func (s *ProgressiveHLSState) contiguousLocked() int {
	n := 0
	for {
		if _, ok := s.durations[n]; !ok {
			return n
		}
		n++
	}
}

// GetCompletedSegmentCount 获取可播放（连续）分片数
func (s *ProgressiveHLSState) GetCompletedSegmentCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.contiguousLocked()
}

// segmentDurationLocked 返回第 idx 个分片的时长；转码完成后最后一个分片按总时长修正。
func (s *ProgressiveHLSState) segmentDurationLocked(idx, count int) float64 {
	d := s.durations[idx]
	if d <= 0 {
		d = s.segmentDuration
	}
	if !s.complete || idx != count-1 || s.totalDuration <= 0 {
		return d
	}
	if last := s.totalDuration - float64(idx)*s.segmentDuration; last > 0 && last < d {
		return last
	}
	return d
}

// GenerateM3U8 动态生成 m3u8 播放列表
func (s *ProgressiveHLSState) GenerateM3U8() string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#EXT-X-VERSION:3\n")
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", int(s.segmentDuration)+1)
	b.WriteString("#EXT-X-MEDIA-SEQUENCE:0\n")
	if s.complete {
		b.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")
	} else {
		b.WriteString("#EXT-X-PLAYLIST-TYPE:EVENT\n")
	}
	b.WriteString("\n")

	count := s.contiguousLocked()
	for idx := 0; idx < count; idx++ {
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n", s.segmentDurationLocked(idx, count))
		fmt.Fprintf(&b, "%s%s\n", s.baseURL, segmentFileName(idx))
	}

	if s.complete {
		b.WriteString("#EXT-X-ENDLIST\n")
	}
	return b.String()
}

// IsProcessing 检查是否正在处理中
func (s *ProgressiveHLSState) IsProcessing() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.complete
}

// GetMinimumSegmentsForPlayback 动态获取开始播放所需的最小分片数
func (s *ProgressiveHLSState) GetMinimumSegmentsForPlayback() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.minimumLocked()
}

func (s *ProgressiveHLSState) minimumLocked() int {
	if s.complete {
		return MinSegmentsWhenComplete
	}
	return MinSegmentsWhenProcessing
}

// HasEnoughSegmentsToPlay 检查连续分片是否足够开始播放
func (s *ProgressiveHLSState) HasEnoughSegmentsToPlay() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.contiguousLocked() >= s.minimumLocked()
}

// 全局管理器实例
var globalProgressiveHLSManager = NewProgressiveHLSManager()

// GetProgressiveHLSManager 获取全局管理器
func GetProgressiveHLSManager() *ProgressiveHLSManager {
	return globalProgressiveHLSManager
}
