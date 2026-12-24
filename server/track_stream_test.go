package server

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/core/auth"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// recordingTrackRepo 记录新建的曲目、写入的播放列表地址与状态；其余方法来自嵌入的 nil 接口，被调用即 panic
type recordingTrackRepo struct {
	repository.TrackRepository
	mu       sync.Mutex
	created  []*model.Track
	hlsPaths map[int64]string
	statuses map[int64]string
}

func newRecordingTrackRepo() *recordingTrackRepo {
	return &recordingTrackRepo{hlsPaths: map[int64]string{}, statuses: map[int64]string{}}
}

// CreateTrack 按建立的先后从 42 起编号
func (r *recordingTrackRepo) CreateTrack(track *model.Track) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.created = append(r.created, track)
	return int64(41 + len(r.created)), nil
}

func (r *recordingTrackRepo) UpdateTrackHLSPath(trackID int64, hlsPath string, _ float32) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hlsPaths[trackID] = hlsPath
	return nil
}

func (r *recordingTrackRepo) UpdateTrackStatus(trackID int64, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses[trackID] = status
	return nil
}

func (r *recordingTrackRepo) status(trackID int64) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statuses[trackID]
}

// waitStreamDone 等流处理器处理完 trackID 的流（空文件转码很快失败），之后临时文件应已删除
func waitStreamDone(t *testing.T, sp *audio.StreamProcessor, trackID int64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for sp.IsProcessing(model.LocalStream(trackID)) {
		if time.Now().After(deadline) {
			t.Fatal("30 秒内没有处理完")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// postTrack 以前端 UploadForm 的表单形状调用 POST /api/upload
func postTrack(t *testing.T, h *APIHandler, audioBytes []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("title", "稻香")
	form.WriteField("artist", "周杰伦")
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="trackFile"; filename="daoxiang.mp3"`)
	header.Set("Content-Type", "audio/mpeg")
	part, err := form.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(audioBytes)
	form.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/upload", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{UserID: 9, Username: "e2e"}))
	rec := httptest.NewRecorder()
	h.UploadTrackHandler(rec, req)
	return rec
}

// 上传的曲目按曲目 ID 存放流（model.LocalStream），数据库里记的地址必须是同一个：
// 前端按 ID 拼出 /streams/<id>/playlist.m3u8，曲库与专辑接口返回的 hlsPlaylistPath 也应能打开。
// 临时文件交给流处理器后由它在处理结束时删除。
func TestUploadedTrackStreamIsAddressedByTrackID(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	repo := newRecordingTrackRepo()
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

	if status := repo.status(42); status != "completed" {
		t.Fatalf("交给流处理器后曲目状态 = %q，应为 completed", status)
	}

	waitStreamDone(t, sp, 42)
	if leftovers, _ := filepath.Glob(filepath.Join(tmp, "upload-*")); len(leftovers) != 0 {
		t.Fatalf("处理结束后留下了临时文件: %v", leftovers)
	}
}

// 上传的音频在回应之前就交给了流处理器：回应时播放列表地址与状态都已写好。
// 原来先回 201，再把整个文件复制进内存、另起 goroutine 处理，回应时什么都还没写
func TestUploadedTrackIsHandedToStreamBeforeResponse(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	repo := newRecordingTrackRepo()
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(repo, nil, nil, sp, &config.Config{})

	rec := postTrack(t, h, []byte("not really mp3"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("上传应回 201，实际 %d：%s", rec.Code, rec.Body)
	}
	repo.mu.Lock()
	hlsPath := repo.hlsPaths[42]
	repo.mu.Unlock()
	if hlsPath != "/streams/42/playlist.m3u8" || repo.status(42) != "completed" {
		t.Fatalf("回应时应已记下播放列表地址与状态，实际 %q、%q", hlsPath, repo.status(42))
	}
	waitStreamDone(t, sp, 42)
}

// 音频没能交给流处理器（这里是临时目录不存在）时回 500、曲目记为 failed：原来已经回了 201，客户端以为上传成功
func TestUploadReportsAudioProcessingFailure(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	repo := newRecordingTrackRepo()
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(repo, nil, nil, sp, &config.Config{})

	rec := postTrack(t, h, []byte("not really mp3"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("处理失败应回 500，实际 %d：%s", rec.Code, rec.Body)
	}
	if status := repo.status(42); status != "failed" {
		t.Fatalf("曲目状态 = %q，应为 failed", status)
	}
}
