package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"Bt1QFM/cache"
	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testffmpeg"
	"Bt1QFM/internal/testminio"
	"Bt1QFM/internal/testredis"
	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// recordingTrackRepo 记录新建的曲目、写入的播放列表地址与状态；其余方法来自嵌入的 nil 接口，被调用即 panic
type recordingTrackRepo struct {
	repository.TrackRepository
	mu        sync.Mutex
	created   []*model.Track
	hlsPaths  map[int64]string
	durations map[int64]float32
	statuses  map[int64]string
	deleted   map[int64]bool
	// failTitles 里的标题建曲目时失败（模拟数据库出错）
	failTitles map[string]bool
}

func newRecordingTrackRepo() *recordingTrackRepo {
	return &recordingTrackRepo{hlsPaths: map[int64]string{}, durations: map[int64]float32{}, statuses: map[int64]string{}, deleted: map[int64]bool{}}
}

// CreateTrack 按建立的先后从 42 起编号
func (r *recordingTrackRepo) CreateTrack(track *model.Track) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failTitles[track.Title] {
		return 0, errors.New("db down")
	}
	r.created = append(r.created, track)
	return int64(41 + len(r.created)), nil
}

func (r *recordingTrackRepo) UpdateTrackHLSPath(trackID int64, hlsPath string, duration float32) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hlsPaths[trackID] = hlsPath
	r.durations[trackID] = duration
	return nil
}

func (r *recordingTrackRepo) UpdateTrackStatus(trackID int64, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses[trackID] = status
	return nil
}

func (r *recordingTrackRepo) UpdateTrackState(trackID int64, state int8) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deleted[trackID] = state == model.TrackDeleted
	return nil
}

// GetTrackIDsByStatus 与 MySQL 的实现一样，只列出没删除的
func (r *recordingTrackRepo) GetTrackIDsByStatus(status string) ([]int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []int64
	for id, s := range r.statuses {
		if s == status && !r.deleted[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

func (r *recordingTrackRepo) isDeleted(trackID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deleted[trackID]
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

// silentWAV 是一段 0.1 秒、8 kHz 单声道 16 位的静音 wav：合上传规则的真实音频，不需要 ffmpeg 就能生成
func silentWAV() []byte {
	const sampleRate, samples = 8000, 800
	header := struct {
		Riff       [4]byte
		Size       uint32
		Wave, Fmt  [4]byte
		FmtSize    uint32
		Format     uint16
		Channels   uint16
		SampleRate uint32
		ByteRate   uint32
		BlockAlign uint16
		Bits       uint16
		Data       [4]byte
		DataSize   uint32
	}{
		[4]byte{'R', 'I', 'F', 'F'}, 36 + samples*2, [4]byte{'W', 'A', 'V', 'E'}, [4]byte{'f', 'm', 't', ' '},
		16, 1, 1, sampleRate, sampleRate * 2, 2, 16, [4]byte{'d', 'a', 't', 'a'}, samples * 2,
	}
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, header)
	b.Write(make([]byte, samples*2))
	return b.Bytes()
}

// postTrack 以前端 UploadForm 的表单形状调用 POST /api/upload；contentType 是浏览器按扩展名声明的类型
func postTrack(t *testing.T, h *APIHandler, contentType string, audioBytes []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("title", "稻香")
	form.WriteField("artist", "周杰伦")
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="trackFile"; filename="daoxiang.mp3"`)
	header.Set("Content-Type", contentType)
	part, err := form.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(audioBytes)
	form.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/upload", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{UserID: 9}))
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

	waitStreamDone(t, sp, 42)
	if leftovers, _ := filepath.Glob(filepath.Join(tmp, "upload-*")); len(leftovers) != 0 {
		t.Fatalf("处理结束后留下了临时文件: %v", leftovers)
	}
	// 空文件转码失败：结束时曲目作废（原来交接后立即记为 completed，失败了也一直是 completed）
	if status := repo.status(42); status != "failed" || !repo.isDeleted(42) {
		t.Fatalf("转码失败后曲目状态 = %q（删除：%v），应为 failed 且已删除", status, repo.isDeleted(42))
	}
}

// 上传的音频在回应之前就交给了流处理器：回应时播放列表地址已写好（转码期间就能边转边放）。
// 原来先回 201，再把整个文件复制进内存、另起 goroutine 处理，回应时什么都还没写
func TestUploadedTrackIsHandedToStreamBeforeResponse(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	repo := newRecordingTrackRepo()
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(repo, nil, nil, sp, &config.Config{})

	rec := postTrack(t, h, "audio/wav", silentWAV())
	if rec.Code != http.StatusCreated {
		t.Fatalf("上传应回 201，实际 %d：%s", rec.Code, rec.Body)
	}
	repo.mu.Lock()
	hlsPath := repo.hlsPaths[42]
	repo.mu.Unlock()
	if hlsPath != "/streams/42/playlist.m3u8" {
		t.Fatalf("回应时应已记下播放列表地址，实际 %q", hlsPath)
	}
	waitStreamDone(t, sp, 42)
}

// 转码结束时写回时长并记为 completed：原来时长一律写 0，上传的歌在房间歌单里都显示 --:--，
// GET /api/tracks 的时长也全是 0
func TestUploadedTrackGetsDurationWhenTranscoded(t *testing.T) {
	ffmpegPath := testffmpeg.Require(t)
	testredis.Use(t, &cache.RedisClient)
	cfg := testminio.Use(t)
	cfg.FFmpegPath, cfg.StaticDir = ffmpegPath, t.TempDir()
	sp := audio.NewStreamProcessor(cfg, nil)
	repo := newRecordingTrackRepo()
	h := NewAPIHandler(repo, nil, nil, sp, &config.Config{})

	trackID := time.Now().UnixNano() // TEST_MINIO_ENDPOINT 可能指向一个保留了旧对象的 MinIO
	sine, err := os.Open(testffmpeg.SineWave(t, ffmpegPath, 6, ".wav"))
	if err != nil {
		t.Fatal(err)
	}
	defer sine.Close()
	if err := h.startTrackStream(trackID, sine); err != nil {
		t.Fatal(err)
	}
	waitStreamDone(t, sp, trackID)

	repo.mu.Lock()
	duration := repo.durations[trackID]
	repo.mu.Unlock()
	if duration < 5.5 || duration > 6.5 || repo.status(trackID) != "completed" || repo.isDeleted(trackID) {
		t.Fatalf("应写回约 6 秒的时长、记为 completed，实际 %v、%q（删除：%v）", duration, repo.status(trackID), repo.isDeleted(trackID))
	}
}

// 音频没能交给流处理器（这里是临时目录不存在）时回 500，曲目记为 failed 并软删除：
// 原来已经回了 201，客户端以为上传成功；曲库只按 state 过滤，不删就会多出一首放不了的歌
func TestUploadReportsAudioProcessingFailure(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	repo := newRecordingTrackRepo()
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(repo, nil, nil, sp, &config.Config{})

	rec := postTrack(t, h, "audio/wav", silentWAV())
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("处理失败应回 500，实际 %d：%s", rec.Code, rec.Body)
	}
	if status := repo.status(42); status != "failed" || !repo.isDeleted(42) {
		t.Fatalf("曲目状态 = %q（删除：%v），应为 failed 且已删除", status, repo.isDeleted(42))
	}
}

// albumTracks 是只有一张专辑（ID 7，属于用户 9）的专辑仓库，记下加进专辑的曲目
type albumTracks struct {
	repository.AlbumRepository
	added []int64
}

func (r *albumTracks) GetAlbumByID(_ context.Context, id int64) (*model.Album, error) {
	if id != 7 {
		return nil, nil
	}
	return &model.Album{ID: 7, UserID: 9, Name: "叶惠美", Artist: "周杰伦"}, nil
}

func (r *albumTracks) AddTracksToAlbum(_ context.Context, _ int64, trackIDs []int64) error {
	r.added = append(r.added, trackIDs...)
	return nil
}

// uploadFile 是表单里的一个文件
type uploadFile struct {
	name    string
	content []byte
}

// audioFile 是一个合上传规则的音频文件（silentWAV）
func audioFile(name string) uploadFile { return uploadFile{name, silentWAV()} }

// postAlbumTracks 以前端 AlbumTrackUploadForm 的表单形状调用 POST /api/albums/upload-tracks
func postAlbumTracks(t *testing.T, h *APIHandler, files ...uploadFile) *httptest.ResponseRecorder {
	t.Helper()
	return postAlbumTracksWithContext(t, context.Background(), h, files...)
}

// postAlbumTracksWithContext 同 postAlbumTracks，请求带着 ctx（用来模拟客户端断开）
func postAlbumTracksWithContext(t *testing.T, ctx context.Context, h *APIHandler, files ...uploadFile) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("albumId", "7")
	for _, file := range files {
		part, err := form.CreateFormFile("files", file.name)
		if err != nil {
			t.Fatal(err)
		}
		part.Write(file.content)
	}
	form.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/albums/upload-tracks", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req = req.WithContext(auth.WithIdentity(ctx, auth.Identity{UserID: 9}))
	rec := httptest.NewRecorder()
	h.UploadTracksToAlbumHandler(rec, req)
	return rec
}

// 专辑上传的文件一首都没处理成时回 500，失败的曲目被删除、不加进专辑：原来回 200、count 为 0，前端提示上传成功
func TestAlbumUploadFailsWhenNoTrackCouldBeProcessed(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	tracks, albums := newRecordingTrackRepo(), &albumTracks{}
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(tracks, nil, albums, sp, &config.Config{})

	rec := postAlbumTracks(t, h, audioFile("a.wav"), audioFile("b.wav"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("全部处理失败应回 500，实际 %d：%s", rec.Code, rec.Body)
	}
	if len(albums.added) != 0 || !tracks.isDeleted(42) || !tracks.isDeleted(43) {
		t.Fatalf("失败的曲目应删除且不加进专辑：加进专辑 %v，删除 42=%v 43=%v", albums.added, tracks.isDeleted(42), tracks.isDeleted(43))
	}
}

// 专辑上传里一个文件建曲目失败，只记这一首失败，其余的照常加进专辑：
// 原来直接回 500，同一请求里已处理好的曲目不再加进专辑，只留在曲库里
func TestAlbumUploadSkipsFileWhoseTrackCannotBeSaved(t *testing.T) {
	tracks, albums := newRecordingTrackRepo(), &albumTracks{}
	tracks.failTitles = map[string]bool{"bad": true}
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(tracks, nil, albums, sp, &config.Config{})

	rec := postAlbumTracks(t, h, audioFile("good.wav"), audioFile("bad.wav"))
	waitStreamDone(t, sp, 42)
	if rec.Code != http.StatusOK {
		t.Fatalf("部分文件失败应回 200，实际 %d：%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"count":1`) || !strings.Contains(rec.Body.String(), `"failed":1`) {
		t.Fatalf("响应应为 count 1、failed 1，实际 %s", rec.Body)
	}
	if len(albums.added) != 1 || albums.added[0] != 42 {
		t.Fatalf("建成的曲目 42 应加进专辑，实际 %v", albums.added)
	}
}

// clientLeavesAfterUpload 在查过专辑之后取消请求的 ctx：模拟文件已经传完、服务端还在处理时客户端断开（前端点了“取消”）。
// AddTracksToAlbum 与 MySQL 仓库一样，ctx 已取消时失败
type clientLeavesAfterUpload struct {
	albumTracks
	leave context.CancelFunc
}

func (r *clientLeavesAfterUpload) GetAlbumByID(ctx context.Context, id int64) (*model.Album, error) {
	defer r.leave()
	return r.albumTracks.GetAlbumByID(ctx, id)
}

func (r *clientLeavesAfterUpload) AddTracksToAlbum(ctx context.Context, albumID int64, trackIDs []int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.albumTracks.AddTracksToAlbum(ctx, albumID, trackIDs)
}

// 文件传完后客户端断开，已经建好的曲目照样加进专辑：原来用请求的 ctx 加，断开后失败，曲目只留在曲库里、不在专辑里
func TestAlbumUploadFinishesAfterClientLeaves(t *testing.T) {
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	tracks, albums := newRecordingTrackRepo(), &clientLeavesAfterUpload{leave: leave}
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(tracks, nil, albums, sp, &config.Config{})

	rec := postAlbumTracksWithContext(t, ctx, h, audioFile("a.wav"))
	waitStreamDone(t, sp, 42)
	if rec.Code != http.StatusOK || len(albums.added) != 1 || albums.added[0] != 42 {
		t.Fatalf("客户端断开后曲目 42 仍应加进专辑：状态 %d，加进专辑 %v，响应 %s", rec.Code, albums.added, rec.Body)
	}
}

// 重启时收拾上一个进程里没转完的曲目：原来它们永远停在 processing，曲库里照样列出、播放列表永远 404。
// 播放列表已存进 MinIO 的记为完成，没有的作废；查不了 MinIO 的先留着。
// 旧的 "processing" 不碰：加 status 列时已有的曲目都被填成它，说明不了转码有没有结束
func TestRestartRecoversInterruptedTracks(t *testing.T) {
	cfg := testminio.Use(t)
	base := time.Now().UnixNano() // TEST_MINIO_ENDPOINT 可能指向一个保留了旧对象的 MinIO
	persisted, interrupted, legacy, done := base, base+1, base+2, base+3
	testminio.Put(t, model.LocalStream(persisted).ObjectKey(model.StreamPlaylistName), []byte("#EXTM3U\n"), "application/vnd.apple.mpegurl")

	repo := newRecordingTrackRepo()
	repo.statuses[persisted] = model.TrackStatusTranscoding
	repo.statuses[interrupted] = model.TrackStatusTranscoding
	repo.statuses[legacy] = "processing"
	repo.statuses[done] = model.TrackStatusCompleted
	NewAPIHandler(repo, nil, nil, audio.NewStreamProcessor(cfg, nil), cfg).recoverInterruptedTracks()

	for _, c := range []struct {
		name    string
		id      int64
		status  string
		deleted bool
	}{
		{"播放列表已存好的", persisted, model.TrackStatusCompleted, false},
		{"没转完的", interrupted, model.TrackStatusFailed, true},
		{"旧的 processing", legacy, "processing", false},
		{"早已完成的", done, model.TrackStatusCompleted, false},
	} {
		if status, deleted := repo.status(c.id), repo.isDeleted(c.id); status != c.status || deleted != c.deleted {
			t.Errorf("%s：状态 %q、删除 %v，want %q、%v", c.name, status, deleted, c.status, c.deleted)
		}
	}

	// MinIO 查不了（这里是桶不存在）：不知道播放列表在不在，不作废
	unknown := base + 4
	repo.statuses[unknown] = model.TrackStatusTranscoding
	broken := *cfg
	broken.MinioBucket = "no-such-bucket"
	NewAPIHandler(repo, nil, nil, audio.NewStreamProcessor(&broken, nil), &broken).recoverInterruptedTracks()
	if status, deleted := repo.status(unknown), repo.isDeleted(unknown); status != model.TrackStatusTranscoding || deleted {
		t.Errorf("查不了 MinIO 时应先留着，实际状态 %q、删除 %v", status, deleted)
	}
}
