package server

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// recordingTrackRepo 记录写入的播放列表地址；其余方法来自嵌入的 nil 接口，被调用即 panic
type recordingTrackRepo struct {
	repository.TrackRepository
	mu       sync.Mutex
	hlsPaths map[int64]string
}

func (r *recordingTrackRepo) UpdateTrackHLSPath(trackID int64, hlsPath string, _ float32) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hlsPaths[trackID] = hlsPath
	return nil
}

// 上传的曲目按曲目 ID 存放流（model.LocalStream），数据库里记的地址必须是同一个：
// 前端按 ID 拼出 /streams/<id>/playlist.m3u8，曲库与专辑接口返回的 hlsPlaylistPath 也应能打开。
// 临时文件交给流处理器后由它在处理结束时删除。
func TestUploadedTrackStreamIsAddressedByTrackID(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	repo := &recordingTrackRepo{hlsPaths: map[int64]string{}}
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(repo, nil, nil, sp, &config.Config{})

	if err := h.startTrackStream(42, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	repo.mu.Lock()
	got := repo.hlsPaths[42]
	repo.mu.Unlock()
	if got != "/streams/42/playlist.m3u8" {
		t.Fatalf("记录的播放列表地址 = %q，应为 /streams/42/playlist.m3u8", got)
	}

	deadline := time.Now().Add(30 * time.Second)
	for sp.IsProcessing(model.LocalStream(42)) {
		if time.Now().After(deadline) {
			t.Fatal("30 秒内没有处理完")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(tmp, "upload-*")); len(leftovers) != 0 {
		t.Fatalf("处理结束后留下了临时文件: %v", leftovers)
	}
}
