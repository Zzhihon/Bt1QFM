package server

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"Bt1QFM/internal/testminio"
)

// uploadCover 以前端 AlbumsView 的表单形状调用 POST /api/upload/cover，返回响应里的 coverPath
func uploadCover(t *testing.T, h *APIHandler, artist, album string, image []byte) string {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("artist", artist)
	form.WriteField("album", album)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="cover"; filename="cover.png"`)
	header.Set("Content-Type", "image/png")
	part, err := form.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(image)
	form.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/upload/cover", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	h.UploadCoverHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("上传封面返回 %d：%s", rec.Code, rec.Body)
	}
	var resp struct {
		CoverPath string `json:"coverPath"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是 JSON：%s", rec.Body)
	}
	return resp.CoverPath
}

// 两张中文元数据的封面各自保存：原来按歌手、专辑取名又滤掉了非 ASCII 字符，两张都叫 covers/_-__cover.png，后传的覆盖先传的
func TestCoversWithNonASCIIMetadataDoNotOverwriteEachOther(t *testing.T) {
	cfg := testminio.Use(t)
	h := NewAPIHandler(nil, nil, nil, nil, cfg)

	first := uploadCover(t, h, "周杰伦", "叶惠美", []byte("first cover"))
	second := uploadCover(t, h, "周杰伦", "七里香", []byte("second cover"))
	if first == second {
		t.Fatalf("两张封面得到同一个地址 %s", first)
	}
	for path, want := range map[string]string{first: "first cover", second: "second cover"} {
		key, ok := strings.CutPrefix(path, "/static/")
		if !ok || !strings.HasSuffix(path, ".png") {
			t.Fatalf("封面地址应为 /static/covers/<名字>.png，实际 %s", path)
		}
		got, ok := testminio.Read(t, key)
		if !ok || string(got) != want {
			t.Fatalf("%s 的内容应为 %q，实际 %q（存在：%v）", path, want, got, ok)
		}
	}
}
