package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"Bt1QFM/internal/testmysql"
	"Bt1QFM/model"
)

func insertUser(t *testing.T, conn *sql.DB, name string) int64 {
	t.Helper()
	res, err := conn.Exec("INSERT INTO users (username, email, password_hash) VALUES (?, ?, 'x')", name, name+"@example.invalid")
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

func createTrack(t *testing.T, tracks TrackRepository, userID int64, title string) int64 {
	t.Helper()
	id, err := tracks.CreateTrack(&model.Track{UserID: userID, Title: title})
	if err != nil {
		t.Fatalf("建曲目 %s 失败: %v", title, err)
	}
	return id
}

// 从曲库删掉（软删除）的歌按 ID 取不到，也不再出现在专辑里：原来只有曲库列表过滤 state，
// 删掉的歌仍出现在专辑页，个人播放列表仍补全它的详情，加进播放列表要靠调用方自己再查 state
func TestDeletedTrackIsNotReturned(t *testing.T) {
	conn := testmysql.Use(t)
	ctx := context.Background()
	userID := insertUser(t, conn, "alice")
	tracks, albums := NewMySQLTrackRepository(), NewMySQLAlbumRepository(conn)
	kept, deleted := createTrack(t, tracks, userID, "kept"), createTrack(t, tracks, userID, "deleted")
	// 与前端一样带上发行时间：零值会被 strict 模式拒绝（见 TASKS 的 T-REL-23）
	albumID, err := albums.CreateAlbum(ctx, &model.Album{UserID: userID, Artist: "a", Name: "album", ReleaseTime: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := albums.AddTracksToAlbum(ctx, albumID, []int64{deleted, kept}); err != nil {
		t.Fatal(err)
	}
	if err := tracks.UpdateTrackState(deleted, model.TrackDeleted); err != nil {
		t.Fatal(err)
	}

	if track, err := tracks.GetTrackByID(deleted); err != nil || track != nil {
		t.Fatalf("已删除的曲目按 ID 应取不到，实际 %+v（%v）", track, err)
	}
	if track, err := tracks.GetTrackByID(kept); err != nil || track == nil || track.Title != "kept" {
		t.Fatalf("没删的曲目应能取到，实际 %+v（%v）", track, err)
	}
	inAlbum, err := albums.GetAlbumTracks(ctx, albumID)
	if err != nil || len(inAlbum) != 1 || inAlbum[0].ID != kept {
		t.Fatalf("专辑里应只剩没删的曲目 %d，实际 %+v（%v）", kept, inAlbum, err)
	}
	library, err := tracks.GetAllTracksByUserID(userID)
	if err != nil || len(library) != 1 || library[0].ID != kept {
		t.Fatalf("曲库里应只剩没删的曲目 %d，实际 %+v（%v）", kept, library, err)
	}
}

// 用服务自己的建表语句新建的库上，上传（CreateTrack）能成功，同一用户传两首同名的歌也行：
// 原来建表时 file_path 是 NOT NULL 且与 user_id 联合唯一，而 INSERT 不写这一列，
// MySQL 8 默认的 strict 模式下每次都报 Error 1364
func TestCreateTrackOnFreshSchema(t *testing.T) {
	conn := testmysql.Use(t)
	userID := insertUser(t, conn, "bob")
	tracks := NewMySQLTrackRepository()
	first, second := createTrack(t, tracks, userID, "same title"), createTrack(t, tracks, userID, "same title")
	if first == second {
		t.Fatalf("两首歌的 ID 不应相同：%d", first)
	}
}
