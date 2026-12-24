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

// pngImage 是以 PNG 文件头开头的内容：服务端按内容判断封面类型
func pngImage(rest string) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), rest...)
}

// svgWithScript 是一张带脚本的 SVG：按 image/svg+xml 返回时，打开它就会在本站执行
var svgWithScript = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(localStorage.authToken)</script></svg>`)

// postCover 以前端 AlbumsView 的表单形状调用 POST /api/upload/cover；filename 与 contentType 是客户端自填的
func postCover(t *testing.T, h *APIHandler, filename, contentType string, image []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("artist", "周杰伦")
	form.WriteField("album", "叶惠美")
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="cover"; filename="`+filename+`"`)
	header.Set("Content-Type", contentType)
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
	return rec
}

// uploadCover 上传一张封面（cover.png，image/png），返回响应里的 coverPath
func uploadCover(t *testing.T, h *APIHandler, image []byte) string {
	t.Helper()
	rec := postCover(t, h, "cover.png", "image/png", image)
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

// 同一组中文元数据的两张封面各自保存：原来按歌手、专辑取名又滤掉了非 ASCII 字符，两张都叫 covers/_-__cover.png，后传的覆盖先传的
func TestCoversWithNonASCIIMetadataDoNotOverwriteEachOther(t *testing.T) {
	cfg := testminio.Use(t)
	h := NewAPIHandler(nil, nil, nil, nil, cfg)

	first := uploadCover(t, h, pngImage("first cover"))
	second := uploadCover(t, h, pngImage("second cover"))
	if first == second {
		t.Fatalf("两张封面得到同一个地址 %s", first)
	}
	for path, want := range map[string]string{first: string(pngImage("first cover")), second: string(pngImage("second cover"))} {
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

// 不是位图的封面一律拒收，无论客户端自填的类型与文件名是什么：
// 原来只看自填的 Content-Type 是不是 image/*，SVG 照收，/static 又按 image/svg+xml 返回，打开封面地址就执行其中的脚本
func TestNonRasterCoverIsRejected(t *testing.T) {
	h := NewAPIHandler(nil, nil, nil, nil, testminio.Use(t))
	for _, claimed := range []string{"image/svg+xml", "image/png"} {
		if rec := postCover(t, h, "x.png", claimed, svgWithScript); rec.Code != http.StatusBadRequest {
			t.Fatalf("自称 %s 的 SVG 应回 400，实际 %d：%s", claimed, rec.Code, rec.Body)
		}
	}
}

// 封面的类型与扩展名按内容判断：自称 image/jpeg、没有扩展名的 PNG 存成 .png，按 image/png 返回
func TestCoverTypeComesFromContent(t *testing.T) {
	cfg := testminio.Use(t)
	rec := postCover(t, NewAPIHandler(nil, nil, nil, nil, cfg), "cover", "image/jpeg", pngImage("png bytes"))
	if rec.Code != http.StatusOK {
		t.Fatalf("上传封面返回 %d：%s", rec.Code, rec.Body)
	}
	var resp struct {
		CoverPath string `json:"coverPath"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if !strings.HasSuffix(resp.CoverPath, ".png") {
		t.Fatalf("PNG 内容应存成 .png，实际 %s", resp.CoverPath)
	}
	if ct := getStatic(NewStaticHandler(cfg), resp.CoverPath).Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("应按内容返回 image/png，实际 %q", ct)
	}
}
