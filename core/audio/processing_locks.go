package audio

import (
	"sync"
	"time"

	"Bt1QFM/logger"
	"Bt1QFM/model"
)

// processingLocks 是进程内唯一的"正在处理"表：覆盖一首歌从下载到转码结束的全程，
// 保证同一路流同一时刻只处理一次。按来源与 ID 区分：本地曲目 N 与网易云歌曲 N 是两路流。只由 StreamProcessor 持有；
// 每个持有者都在有超时的 ctx 内运行并用 defer 释放，所以不需要"过期强制释放"兜底。
type processingLocks struct {
	mu      sync.Mutex
	holders map[model.StreamKey]time.Time // 流 -> 开始处理的时间
}

func newProcessingLocks() *processingLocks {
	return &processingLocks{holders: make(map[model.StreamKey]time.Time)}
}

// tryLock 尝试占用 key；已被占用时返回 false
func (l *processingLocks) tryLock(key model.StreamKey) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if since, busy := l.holders[key]; busy {
		logger.Info("歌曲正在处理中，无法获取锁",
			logger.String("stream", key.Dir()),
			logger.Duration("processingDuration", time.Since(since)))
		return false
	}
	l.holders[key] = time.Now()
	return true
}

// release 释放 key
func (l *processingLocks) release(key model.StreamKey) {
	l.mu.Lock()
	defer l.mu.Unlock()

	since, busy := l.holders[key]
	if !busy {
		logger.Warn("尝试释放不存在的处理锁", logger.String("stream", key.Dir()))
		return
	}
	delete(l.holders, key)
	logger.Info("处理结束，释放处理锁",
		logger.String("stream", key.Dir()),
		logger.Duration("processingTime", time.Since(since)))
}

// isProcessing 检查 key 是否正在处理
func (l *processingLocks) isProcessing(key model.StreamKey) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, busy := l.holders[key]
	return busy
}

// whenIdle 仅在 key 未被处理时执行 fn。
// fn 在表锁内执行：执行期间不会有新一轮处理占用这路流。
func (l *processingLocks) whenIdle(key model.StreamKey, fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, busy := l.holders[key]; !busy {
		fn()
	}
}
