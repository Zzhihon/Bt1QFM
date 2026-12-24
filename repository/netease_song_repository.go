package repository

import (
	"Bt1QFM/db"
	"Bt1QFM/model"
	"database/sql"
	"errors"
	"time"
	"unicode/utf8"
)

// NeteaseSongColumnChars 是 netease_song 文本列（utf8mb4 VARCHAR(255)）按字符计的宽度。
// 写入前超长的文字截断到这个宽度；地址截断后没用，调用方应先换成占位（见 netease.RecordSong）
const NeteaseSongColumnChars = 255

type NeteaseSongRepository struct {
	DB *sql.DB
}

func NewNeteaseSongRepository() *NeteaseSongRepository {
	return &NeteaseSongRepository{DB: db.DB}
}

// netease_song 的写入只有下面两种，都是一条语句：原来先 UPDATE、改了 0 行再 INSERT（updated_at 只精确到秒，
// 同一秒内同样的内容再写一次改 0 行，接着的 INSERT 撞主键），加入歌单先查、没有再 INSERT（与后台写入并发时撞主键）
const neteaseSongInsert = `INSERT INTO netease_song (id, title, artist, album, file_path, cover_art_path, hls_playlist_path, duration, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// SaveNeteaseSong 写入一首歌的元数据，已有就整条更新（以歌曲详情为准）
func (repo *NeteaseSongRepository) SaveNeteaseSong(song *model.NeteaseSongDB) error {
	_, err := repo.DB.Exec(neteaseSongInsert+`
		ON DUPLICATE KEY UPDATE title = VALUES(title), artist = VALUES(artist), album = VALUES(album),
			file_path = VALUES(file_path), cover_art_path = VALUES(cover_art_path),
			hls_playlist_path = VALUES(hls_playlist_path), duration = VALUES(duration), updated_at = VALUES(updated_at)`,
		insertArgs(song)...)
	return err
}

// EnsureNeteaseSong 库里没有这首歌时按 song 建一条，已有就不动；返回库里的那条
func (repo *NeteaseSongRepository) EnsureNeteaseSong(song *model.NeteaseSongDB) (*model.NeteaseSongDB, error) {
	if _, err := repo.DB.Exec(neteaseSongInsert+` ON DUPLICATE KEY UPDATE id = id`, insertArgs(song)...); err != nil {
		return nil, err
	}
	return repo.getNeteaseSong(song.ID)
}

// insertArgs 是 neteaseSongInsert 的参数，文字截断到列宽：按字节切会把中文从中间切开，超长时 MySQL 直接拒绝
func insertArgs(song *model.NeteaseSongDB) []any {
	now := time.Now()
	return []any{
		song.ID, fitColumn(song.Title), fitColumn(song.Artist), fitColumn(song.Album),
		fitColumn(song.FilePath), fitColumn(song.CoverArtPath), fitColumn(song.HLSPlaylistPath),
		song.Duration, now, now,
	}
}

// fitColumn 按字符截断到 NeteaseSongColumnChars，截掉的部分以 "..." 表示
func fitColumn(s string) string {
	if utf8.RuneCountInString(s) <= NeteaseSongColumnChars {
		return s
	}
	return string([]rune(s)[:NeteaseSongColumnChars-3]) + "..."
}

func (repo *NeteaseSongRepository) getNeteaseSong(id int64) (*model.NeteaseSongDB, error) {
	// 这几列可为 NULL（早先的写入方可能没写），读成空串与 0
	query := `SELECT id, title, COALESCE(artist, ''), COALESCE(album, ''), COALESCE(file_path, ''), COALESCE(cover_art_path, ''),
			COALESCE(hls_playlist_path, ''), COALESCE(duration, 0), created_at, updated_at
		FROM netease_song WHERE id = ?`

	var song model.NeteaseSongDB
	err := repo.DB.QueryRow(query, id).Scan(
		&song.ID,
		&song.Title,
		&song.Artist,
		&song.Album,
		&song.FilePath,
		&song.CoverArtPath,
		&song.HLSPlaylistPath,
		&song.Duration,
		&song.CreatedAt,
		&song.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("netease song vanished right after it was ensured")
	}
	if err != nil {
		return nil, err
	}
	return &song, nil
}
