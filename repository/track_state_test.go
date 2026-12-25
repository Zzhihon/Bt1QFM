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

// 专辑仓库的一轮读写：列出用户的专辑（新建的在前）、移出一首、删除专辑后取不到，曲目本身仍在
func TestAlbumRepositoryRoundTrip(t *testing.T) {
	conn := testmysql.Use(t)
	ctx := context.Background()
	userID := insertUser(t, conn, "carol")
	tracks, albums := NewMySQLTrackRepository(), NewMySQLAlbumRepository(conn)
	older, err := albums.CreateAlbum(ctx, &model.Album{UserID: userID, Artist: "a", Name: "older", ReleaseTime: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	// created_at 精确到秒：隔开一秒，“新建的在前”才确定
	if _, err := conn.Exec("UPDATE albums SET created_at = created_at - INTERVAL 1 MINUTE WHERE id = ?", older); err != nil {
		t.Fatal(err)
	}
	newer, err := albums.CreateAlbum(ctx, &model.Album{UserID: userID, Artist: "a", Name: "newer", ReleaseTime: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	list, err := albums.GetAlbumsByUserID(ctx, userID)
	if err != nil || len(list) != 2 || list[0].ID != newer || list[1].ID != older {
		t.Fatalf("应按新建先后列出 newer、older，实际 %+v（%v）", list, err)
	}

	first, second := createTrack(t, tracks, userID, "first"), createTrack(t, tracks, userID, "second")
	if err := albums.AddTracksToAlbum(ctx, newer, []int64{first, second}); err != nil {
		t.Fatal(err)
	}
	if err := albums.RemoveTrackFromAlbum(ctx, newer, first); err != nil {
		t.Fatal(err)
	}
	left, err := albums.GetAlbumTracks(ctx, newer)
	if err != nil || len(left) != 1 || left[0].ID != second {
		t.Fatalf("移出 first 后专辑里应只剩 second，实际 %+v（%v）", left, err)
	}

	if err := albums.DeleteAlbum(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if album, err := albums.GetAlbumByID(ctx, newer); err != nil || album != nil {
		t.Fatalf("删除后应取不到专辑，实际 %+v（%v）", album, err)
	}
	if track, err := tracks.GetTrackByID(second); err != nil || track == nil {
		t.Fatalf("删除专辑不应删除曲目，实际 %+v（%v）", track, err)
	}
}

// 新建的曲目记为 transcoding（原来不写 status 列，取默认值 processing，与加这一列之前的曲目分不开），
// 按状态列出时不含已删除的
func TestNewTrackIsTranscodingUntilFinished(t *testing.T) {
	conn := testmysql.Use(t)
	tracks := NewMySQLTrackRepository()
	userID := insertUser(t, conn, "bob")
	busy, finished, dropped := createTrack(t, tracks, userID, "busy"), createTrack(t, tracks, userID, "finished"), createTrack(t, tracks, userID, "dropped")
	if err := tracks.UpdateTrackStatus(finished, model.TrackStatusCompleted); err != nil {
		t.Fatal(err)
	}
	if err := tracks.UpdateTrackState(dropped, model.TrackDeleted); err != nil {
		t.Fatal(err)
	}

	// 新建时不写 status 的话 busy 是 processing，这里就列不出来
	ids, err := tracks.GetTrackIDsByStatus(model.TrackStatusTranscoding)
	if err != nil || len(ids) != 1 || ids[0] != busy {
		t.Fatalf("还在转码的应只有 %d，实际 %v（%v）", busy, ids, err)
	}
}
