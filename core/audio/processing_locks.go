package audio

import (
	"sync"
	"time"

	"Bt1QFM/logger"
)

// processingLocks 是进程内唯一的"正在处理"表：覆盖一首歌从下载到转码结束的全程，
// 保证同一 streamID 同一时刻只处理一次。只由 StreamProcessor 持有；
// 每个持有者都在有超时的 ctx 内运行并用 defer 释放，所以不需要"过期强制释放"兜底。
type processingLocks struct {
	mu      sync.Mutex
	holders map[string]lockHolder
}

type lockHolder struct {
	since     time.Time
	isNetease bool
}

func newProcessingLocks() *processingLocks {
	return &processingLocks{holders: make(map[string]lockHolder)}
}

// tryLock 尝试占用 streamID；已被占用时返回 false
func (l *processingLocks) tryLock(streamID string, isNetease bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if holder, busy := l.holders[streamID]; busy {
		logger.Info("歌曲正在处理中，无法获取锁",
			logger.String("streamId", streamID),
			logger.Duration("processingDuration", time.Since(holder.since)))
		return false
	}
	l.holders[streamID] = lockHolder{since: time.Now(), isNetease: isNetease}
	return true
}

// release 释放 streamID
func (l *processingLocks) release(streamID string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	holder, busy := l.holders[streamID]
	if !busy {
		logger.Warn("尝试释放不存在的处理锁", logger.String("streamId", streamID))
		return
	}
	delete(l.holders, streamID)
	logger.Info("处理结束，释放处理锁",
		logger.String("streamId", streamID),
		logger.Bool("isNetease", holder.isNetease),
		logger.Duration("processingTime", time.Since(holder.since)))
}

// isProcessing 检查 streamID 是否正在处理
func (l *processingLocks) isProcessing(streamID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, busy := l.holders[streamID]
	return busy
}

// whenIdle 仅在 streamID 未被处理时执行 fn。
// fn 在表锁内执行：执行期间不会有新一轮处理占用该 streamID。
func (l *processingLocks) whenIdle(streamID string, fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, busy := l.holders[streamID]; !busy {
		fn()
	}
}
