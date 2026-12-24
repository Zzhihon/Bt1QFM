package server

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"Bt1QFM/config"
	"Bt1QFM/core/auth"
)

// zeros 是读不完的全零数据
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// countingReader 记下被读走了多少字节
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// formFile 是上传表单里的一个文件：字段名与字节数，内容全为零
type formFile struct {
	field string
	size  int64
}

// lazyUpload 是一个不占内存的上传请求（文件内容按需生成），Content-Length 如实填写
func lazyUpload(t *testing.T, path string, files ...formFile) (*http.Request, *countingReader) {
	t.Helper()
	var buf bytes.Buffer
	var parts []io.Reader
	var total int64
	flush := func() { // 把 multipart 写进 buf 的分隔行与字段收成一段
		parts = append(parts, bytes.NewReader(bytes.Clone(buf.Bytes())))
		total += int64(buf.Len())
		buf.Reset()
	}
	form := multipart.NewWriter(&buf)
	form.WriteField("title", "稻香")
	form.WriteField("artist", "周杰伦")
	form.WriteField("album", "魔杰座")
	for _, f := range files {
		if _, err := form.CreateFormFile(f.field, f.field+".bin"); err != nil {
			t.Fatal(err)
		}
		flush()
		parts = append(parts, io.LimitReader(zeros{}, f.size))
		total += f.size
	}
	form.Close()
	flush()

	body := &countingReader{r: io.MultiReader(parts...)}
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.ContentLength = total
	req.Header.Set("Content-Type", form.FormDataContentType())
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{UserID: 9}))
	return req, body
}

// 没有 Content-Length 的上传（分块传输）原来不受限：多大都读完，超出 32 MB 的部分写进临时文件，直到 ReadTimeout。
// 现在读到上限就停，回 413
func TestUploadBodyIsCappedWithoutContentLength(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	h := NewAPIHandler(newRecordingTrackRepo(), nil, nil, nil, &config.Config{})
	cases := []struct {
		name, path, field string
		limit             int64
		handle            http.HandlerFunc
	}{
		{"曲库上传", "/api/upload", "trackFile", maxTrackFormSize, h.UploadTrackHandler},
		{"封面上传", "/api/upload/cover", "cover", maxCoverFormSize, h.UploadCoverHandler},
	}
	for _, c := range cases {
		req, body := lazyUpload(t, c.path, formFile{c.field, c.limit + 16<<20})
		req.ContentLength = -1
		rec := httptest.NewRecorder()
		c.handle(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s：%d %s，want 413", c.name, rec.Code, rec.Body)
		}
		// MaxBytesReader 最多多读 1 字节，multipart 的缓冲再多读几 KB
		if body.n > c.limit+64<<10 {
			t.Errorf("%s：读了 %d MB，上限 %d MB", c.name, body.n>>20, c.limit>>20)
		}
	}
}

// 曲库上传按单个文件的上限检查音频与封面，整个请求另留余量：原来按音频的上限卡整个请求，
// 100 MB 的音频带一张 2 MB 的封面直接回 413。全零的“音频”过了大小检查，被内容检查拒为 400
func TestTrackUploadLimitLeavesRoomForCover(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	h := NewAPIHandler(newRecordingTrackRepo(), nil, nil, nil, &config.Config{})
	req, _ := lazyUpload(t, "/api/upload", formFile{"trackFile", maxAudioFileSize}, formFile{"coverFile", 2 << 20})
	rec := httptest.NewRecorder()
	h.UploadTrackHandler(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.HasPrefix(rec.Body.String(), "Invalid file type") {
		t.Fatalf("满额音频带封面：%d %s，want 400（内容不是音频）", rec.Code, rec.Body)
	}
}
