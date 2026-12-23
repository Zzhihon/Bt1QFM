package audio

import (
	"sync"
	"time"

	"Bt1QFM/logger"
)

// ProcessingLocks 记录哪些歌曲正在被下载转码，保证同一首歌同一时刻只处理一次。
//
// 流请求据此决定走渐进式播放列表还是直接读存储；预热与重新处理据此避免重复下载。
// 进程内唯一实例由 server 创建并注入。
type ProcessingLocks struct {
	mu      sync.Mutex
	holders map[string]lockHolder
}

type lockHolder struct {
	since     time.Time
	isNetease bool
}

// NewProcessingLocks 创建空的锁表
func NewProcessingLocks() *ProcessingLocks {
	return &ProcessingLocks{holders: make(map[string]lockHolder)}
}

// TryLock 尝试占用 songID；已被占用时返回 false
func (l *ProcessingLocks) TryLock(songID string, isNetease bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if holder, busy := l.holders[songID]; busy {
		logger.Info("歌曲正在处理中，无法获取锁",
			logger.String("songId", songID),
			logger.Duration("processingDuration", time.Since(holder.since)))
		return false
	}
	l.holders[songID] = lockHolder{since: time.Now(), isNetease: isNetease}
	logger.Info("成功获取歌曲处理锁",
		logger.String("songId", songID),
		logger.Bool("isNetease", isNetease))
	return true
}

// Release 释放 songID（未被占用时只记日志）
func (l *ProcessingLocks) Release(songID string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	holder, busy := l.holders[songID]
	if !busy {
		logger.Warn("尝试释放不存在的处理锁", logger.String("songId", songID))
		return
	}
	delete(l.holders, songID)
	logger.Info("成功释放歌曲处理锁",
		logger.String("songId", songID),
		logger.Bool("isNetease", holder.isNetease),
		logger.Duration("processingTime", time.Since(holder.since)))
}

// IsProcessing 检查 songID 是否正在处理
func (l *ProcessingLocks) IsProcessing(songID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, busy := l.holders[songID]
	return busy
}

// CleanupExpired 强制释放占用超过 maxAge 的锁（处理协程异常退出时的兜底）
func (l *ProcessingLocks) CleanupExpired(maxAge time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for songID, holder := range l.holders {
		if age := time.Since(holder.since); age > maxAge {
			delete(l.holders, songID)
			logger.Warn("清理过期的处理锁",
				logger.String("songId", songID),
				logger.Duration("age", age),
				logger.Bool("isNetease", holder.isNetease))
		}
	}
}
