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
	"unicode/utf8"

	"Bt1QFM/config"
	"Bt1QFM/core/audio"
	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testrepo"
)

// 创建专辑：各字段到列宽为止照常保存，超出的回 400、不交给仓库。简介是 TEXT，按字节计。
// 原来不查长度，超长的值交给 MySQL，严格模式下 Error 1406 回 500（T-API-07）
func TestCreateAlbumChecksColumnWidths(t *testing.T) {
	repo := &createdAlbums{}
	h := NewAPIHandler(nil, nil, repo, nil, nil)
	create := func(fields map[string]string) *httptest.ResponseRecorder {
		body := map[string]string{"artist": "a", "name": "n", "genre": "g", "description": "", "coverPath": ""}
		for k, v := range fields {
			body[k] = v
		}
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, "/api/albums", bytes.NewReader(raw))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{UserID: 9}))
		w := httptest.NewRecorder()
		h.CreateAlbumHandler(w, r)
		return w
	}

	full := map[string]string{
		"artist":      strings.Repeat("周", maxMediaTextLength),
		"name":        strings.Repeat("周", maxMediaTextLength),
		"coverPath":   strings.Repeat("c", maxMediaTextLength),
		"genre":       strings.Repeat("流", maxGenreLength),
		"description": strings.Repeat("a", maxDescriptionBytes),
	}
	if w := create(full); w.Code != http.StatusCreated {
		t.Fatalf("各字段正好到列宽时应创建成功，实际 %d：%s", w.Code, w.Body)
	}
	for field, value := range map[string]string{
		"artist":      strings.Repeat("周", maxMediaTextLength+1),
		"name":        strings.Repeat("周", maxMediaTextLength+1),
		"coverPath":   strings.Repeat("c", maxMediaTextLength+1),
		"genre":       strings.Repeat("流", maxGenreLength+1),
		"description": strings.Repeat("周", maxDescriptionBytes/3+1), // 21846 个汉字是 65538 字节
	} {
		before := len(repo.got)
		w := create(map[string]string{field: value})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), field+" is too long") {
			t.Errorf("%s 超长时应为 400 且说明是哪个字段，实际 %d：%s", field, w.Code, w.Body)
		}
		if len(repo.got) != before {
			t.Errorf("%s 超长时不应交给仓库", field)
		}
	}
}

// 上传曲目：标题、歌手、专辑超出列宽时回 400，不建曲目记录（T-API-07）
func TestUploadTrackRejectsTooLongMetadata(t *testing.T) {
	repo := newRecordingTrackRepo()
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(repo, nil, nil, sp, &config.Config{})
	for _, field := range []string{"title", "artist", "album"} {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		values := map[string]string{"title": "稻香", "artist": "周杰伦", "album": "魔杰座"}
		values[field] = strings.Repeat("稻", maxMediaTextLength+1)
		for k, v := range values {
			form.WriteField(k, v)
		}
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", `form-data; name="trackFile"; filename="daoxiang.wav"`)
		header.Set("Content-Type", "audio/wav")
		part, err := form.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		part.Write(silentWAV())
		form.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/upload", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{UserID: 9}))
		rec := httptest.NewRecorder()
		h.UploadTrackHandler(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), field+" is too long") {
			t.Errorf("%s 超长时应为 400 且说明是哪个字段，实际 %d：%s", field, rec.Code, rec.Body)
		}
	}
	repo.mu.Lock()
	defer repo.mu.Unlock()
	if len(repo.created) != 0 {
		t.Fatalf("元数据超长时不应建曲目记录，实际建了 %d 条", len(repo.created))
	}
}

// 建房：房间名超出 rooms.name 的列宽回 400；不带房间名时默认“用户名的房间”，
// 用户名长到加上后缀会超出列宽时截断用户名。原来用户名 98 个字符以上，默认房间名就超出列宽（T-API-07）
func TestCreateRoomNameFitsTheColumn(t *testing.T) {
	rr := newRoomRoutes(t, testrepo.NewRooms())
	longName := strings.Repeat("周", maxUsernameLength)
	token := rr.token(t, 1, longName)

	if status, body := rr.do(t, token, http.MethodPost, "/api/rooms", `{"name":"`+strings.Repeat("房", maxRoomNameLength+1)+`"}`); status != http.StatusBadRequest || !strings.Contains(body, "name is too long") {
		t.Fatalf("房间名超长时应为 400，实际 %d：%s", status, body)
	}

	status, body := rr.do(t, token, http.MethodPost, "/api/rooms", `{}`)
	if status != http.StatusOK {
		t.Fatalf("不带房间名建房应成功，实际 %d：%s", status, body)
	}
	var resp CreateRoomResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil || resp.Room == nil {
		t.Fatalf("响应应带房间：%s（%v）", body, err)
	}
	if n := utf8.RuneCountInString(resp.Room.Name); n != maxRoomNameLength || !strings.HasSuffix(resp.Room.Name, "的房间") || !strings.HasPrefix(resp.Room.Name, "周") {
		t.Fatalf("默认房间名应是截断的用户名加“的房间”、共 %d 个字符，实际 %d 个：%q", maxRoomNameLength, n, resp.Room.Name)
	}
}

// 专辑上传用文件名当标题：文件名长到超出 tracks.title 的列宽时截断（按字符，不截断汉字），这一首照常建成（T-API-07）
func TestAlbumUploadTruncatesLongFileNameTitle(t *testing.T) {
	tracks, albums := newRecordingTrackRepo(), &albumTracks{}
	sp := audio.NewStreamProcessor(&config.Config{StaticDir: t.TempDir()}, nil)
	h := NewAPIHandler(tracks, nil, albums, sp, &config.Config{})

	name := strings.Repeat("稻", maxMediaTextLength+20)
	rec := postAlbumTracks(t, h, audioFile(name+".wav"))
	waitStreamDone(t, sp, 42)
	if rec.Code != http.StatusOK {
		t.Fatalf("文件名很长时这一首也应建成，实际 %d：%s", rec.Code, rec.Body)
	}
	tracks.mu.Lock()
	defer tracks.mu.Unlock()
	if len(tracks.created) != 1 || tracks.created[0].Title != strings.Repeat("稻", maxMediaTextLength) {
		t.Fatalf("标题应截到 %d 个字符，实际建了 %d 条", maxMediaTextLength, len(tracks.created))
	}
}
