package server

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/internal/testffmpeg"
)

// 上传规则按文件内容判断格式：ffmpeg 生成的五种格式都认得，图片与文本不认；读完文件指针回到开头。
func TestSniffAudioRecognisesSupportedFormats(t *testing.T) {
	ffmpegPath := testffmpeg.Require(t)
	for ext, format := range map[string]string{".mp3": "mp3", ".wav": "wav", ".flac": "flac", ".aac": "aac", ".m4a": "m4a"} {
		content, err := os.ReadFile(testffmpeg.SineWave(t, ffmpegPath, 1, ext))
		if err != nil {
			t.Fatal(err)
		}
		assertSniffed(t, ext, content, format)
	}
	for name, content := range map[string][]byte{
		"png":   {0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 0, 0, 0, 0x0D},
		"jpeg":  {0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1},
		"svg":   svgWithScript,
		"text":  []byte("not really mp3"),
		"empty": {},
	} {
		assertSniffed(t, name, content, "")
	}
}

func assertSniffed(t *testing.T, name string, content []byte, want string) {
	t.Helper()
	file := bytes.NewReader(content)
	got, err := sniffAudio(file)
	if err != nil || got != want {
		t.Errorf("%s：sniffAudio = %q, %v，want %q", name, got, err, want)
	}
	if rest, _ := io.ReadAll(file); !bytes.Equal(rest, content) {
		t.Errorf("%s：判断后文件指针没有回到开头", name)
	}
}

// 曲库上传看文件内容，不看浏览器声明的类型：macOS 上 .m4a 声明为 audio/x-m4a，原来被拒为 400；
// 声明为 audio/mpeg 的图片原来被收下，建成一首放不出来的曲目。
func TestTrackUploadIsCheckedByContent(t *testing.T) {
	ffmpegPath := testffmpeg.Require(t)
	t.Setenv("TMPDIR", t.TempDir())
	m4a, err := os.ReadFile(testffmpeg.SineWave(t, ffmpegPath, 1, ".m4a"))
	if err != nil {
		t.Fatal(err)
	}
	repo := newRecordingTrackRepo()
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(repo, nil, nil, sp, &config.Config{})

	if rec := postTrack(t, h, "audio/mpeg", []byte("<html>not audio</html>")); rec.Code != http.StatusBadRequest {
		t.Fatalf("声明为 audio/mpeg 的文本：%d %s，want 400", rec.Code, rec.Body)
	}
	if len(repo.created) != 0 {
		t.Fatalf("被拒的文件不应建曲目，实际建了 %d 首", len(repo.created))
	}
	if rec := postTrack(t, h, "audio/x-m4a", m4a); rec.Code != http.StatusCreated {
		t.Fatalf("声明为 audio/x-m4a 的 m4a：%d %s，want 201", rec.Code, rec.Body)
	}
	waitStreamDone(t, sp, 42)
}

// 专辑上传与曲库上传用同一套规则：不是音频的文件不建曲目、计入 failed；全部不合规则回 400。
// 原来专辑上传什么都不查，文本文件也回 count:1、failed:0。
func TestAlbumUploadRejectsFilesThatAreNotAudio(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	tracks, albums := newRecordingTrackRepo(), &albumTracks{}
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(tracks, nil, albums, sp, &config.Config{})
	notes := uploadFile{"notes.mp3", []byte("not really mp3")}

	rec := postAlbumTracks(t, h, notes, audioFile("song.wav"))
	waitStreamDone(t, sp, 42)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"count":1`) || !strings.Contains(rec.Body.String(), `"failed":1`) {
		t.Fatalf("一个文本一个音频：%d %s，want 200、count 1、failed 1", rec.Code, rec.Body)
	}
	if len(tracks.created) != 1 || tracks.created[0].Title != "song" {
		t.Fatalf("只应为 song.wav 建曲目，实际 %d 首", len(tracks.created))
	}

	if rec := postAlbumTracks(t, h, notes); rec.Code != http.StatusBadRequest {
		t.Fatalf("全是文本：%d %s，want 400", rec.Code, rec.Body)
	}
}

// 两个上传接口共用并发名额：占满后两个都回 503。原来只有曲库上传有上限。
func TestUploadsShareTheConcurrencyLimit(t *testing.T) {
	for range maxConcurrentUploads {
		uploadSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range maxConcurrentUploads {
			<-uploadSlots
		}
	})
	h := NewAPIHandler(newRecordingTrackRepo(), nil, &albumTracks{}, nil, &config.Config{})

	if rec := postTrack(t, h, "audio/wav", silentWAV()); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("曲库上传：%d，want 503", rec.Code)
	}
	if rec := postAlbumTracks(t, h, audioFile("song.wav")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("专辑上传：%d，want 503", rec.Code)
	}
}
