package repository

import (
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"Bt1QFM/internal/testmysql"
	"Bt1QFM/model"
)

func neteaseSong(id int64, title string) *model.NeteaseSongDB {
	return &model.NeteaseSongDB{ID: id, Title: title, Artist: "周杰伦", HLSPlaylistPath: model.NeteaseStream(id).PlaylistURL()}
}

// 同一首歌在同一秒内写两次：原来先 UPDATE、改了 0 行再 INSERT，updated_at 只精确到秒，
// 第二次 UPDATE 改 0 行，接着的 INSERT 撞主键（Error 1062）
func TestSaveNeteaseSongTwiceInTheSameSecond(t *testing.T) {
	testmysql.Use(t)
	repo := NewNeteaseSongRepository()
	for i := range 2 {
		if err := repo.SaveNeteaseSong(neteaseSong(186016, "晴天")); err != nil {
			t.Fatalf("第 %d 次写入：%v", i+1, err)
		}
	}
	if err := repo.SaveNeteaseSong(neteaseSong(186016, "晴天（Live）")); err != nil {
		t.Fatal(err)
	}
	got, err := repo.getNeteaseSong(186016)
	if err != nil || got.Title != "晴天（Live）" {
		t.Fatalf("已有的歌应按最新详情更新：%+v, %v", got, err)
	}
}

// 加入歌单时库里已有这首（播放时按歌曲详情写入）就用库里的，没有才按请求里的信息建档
func TestEnsureNeteaseSongKeepsTheExistingRecord(t *testing.T) {
	testmysql.Use(t)
	repo := NewNeteaseSongRepository()
	if err := repo.SaveNeteaseSong(neteaseSong(1, "详情里的标题")); err != nil {
		t.Fatal(err)
	}
	got, err := repo.EnsureNeteaseSong(neteaseSong(1, "请求里的标题"))
	if err != nil || got.Title != "详情里的标题" {
		t.Fatalf("已有的歌不应被请求里的信息覆盖：%+v, %v", got, err)
	}
	got, err = repo.EnsureNeteaseSong(neteaseSong(2, "请求里的标题"))
	if err != nil || got.Title != "请求里的标题" || got.HLSPlaylistPath != "/streams/netease/2/playlist.m3u8" {
		t.Fatalf("库里没有时应按请求建档：%+v, %v", got, err)
	}
}

// 加入歌单与播放时的后台写入同时到达：原来加入歌单先查、没有再 INSERT，两边都插时一边撞主键，加入歌单回 500
func TestConcurrentNeteaseSongWritesDoNotCollide(t *testing.T) {
	testmysql.Use(t)
	repo := NewNeteaseSongRepository()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				_, err := repo.EnsureNeteaseSong(neteaseSong(3, "请求"))
				errs <- err
				return
			}
			errs <- repo.SaveNeteaseSong(neteaseSong(3, "详情"))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("并发写入出错：%v", err)
		}
	}
}

// 列宽按字符计（utf8mb4 VARCHAR(255)）：超长的文字截断到 255 个字符，中文不被切开。
// 两个写入方都经过这里：原来只有 RecordSong 截断，加入歌单按请求原样写，超长时 MySQL 拒绝（Error 1406）
func TestNeteaseSongTextIsTruncatedByCharacters(t *testing.T) {
	testmysql.Use(t)
	repo := NewNeteaseSongRepository()
	long := strings.Repeat("晴", 300)
	if err := repo.SaveNeteaseSong(neteaseSong(4, long)); err != nil {
		t.Fatal(err)
	}
	got, err := repo.EnsureNeteaseSong(neteaseSong(5, long))
	if err != nil {
		t.Fatal(err)
	}
	saved, err := repo.getNeteaseSong(4)
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{saved.Title, got.Title} {
		if !utf8.ValidString(title) || utf8.RuneCountInString(title) != NeteaseSongColumnChars || !strings.HasSuffix(title, "...") {
			t.Fatalf("截断结果应为 %d 个字符、以 ... 结尾的合法 UTF-8，实际 %d 个字符", NeteaseSongColumnChars, utf8.RuneCountInString(title))
		}
	}
	short := strings.Repeat("晴", NeteaseSongColumnChars) // 超过 255 字节但没超过 255 个字符
	if err := repo.SaveNeteaseSong(neteaseSong(6, short)); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.getNeteaseSong(6); got.Title != short {
		t.Fatal("未超出列宽的文字不应被截断")
	}
}
