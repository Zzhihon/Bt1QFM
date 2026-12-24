package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"Bt1QFM/model"
)

// AlbumRepository 定义专辑相关的数据库操作接口
type AlbumRepository interface {
	// CreateAlbum 创建新专辑
	CreateAlbum(ctx context.Context, album *model.Album) (int64, error)

	// GetAlbumByID 根据ID获取专辑信息
	GetAlbumByID(ctx context.Context, id int64) (*model.Album, error)

	// GetAlbumsByUserID 获取用户的所有专辑
	GetAlbumsByUserID(ctx context.Context, userID int64) ([]*model.Album, error)

	// DeleteAlbum 删除专辑
	DeleteAlbum(ctx context.Context, id int64) error

	// RemoveTrackFromAlbum 从专辑中移除歌曲
	RemoveTrackFromAlbum(ctx context.Context, albumID, trackID int64) error

	// GetAlbumTracks 获取专辑中的所有歌曲
	GetAlbumTracks(ctx context.Context, albumID int64) ([]*model.Track, error)

	// AddTracksToAlbum 批量添加歌曲到专辑
	AddTracksToAlbum(ctx context.Context, albumID int64, trackIDs []int64) error
}

// MySQLAlbumRepository MySQL实现的专辑仓库
type MySQLAlbumRepository struct {
	db *sql.DB
}

// NewMySQLAlbumRepository 创建新的MySQL专辑仓库实例
func NewMySQLAlbumRepository(db *sql.DB) *MySQLAlbumRepository {
	return &MySQLAlbumRepository{db: db}
}

// albumColumns 与 scanAlbum 的字段一一对应
const albumColumns = `id, user_id, artist, name, cover_path, release_time, genre, description, created_at, updated_at`

func scanAlbum(row interface{ Scan(...any) error }) (*model.Album, error) {
	album := &model.Album{}
	err := row.Scan(&album.ID, &album.UserID, &album.Artist, &album.Name, &album.CoverPath,
		&album.ReleaseTime, &album.Genre, &album.Description, &album.CreatedAt, &album.UpdatedAt)
	return album, err
}

// CreateAlbum 创建新专辑，返回它的 ID
func (r *MySQLAlbumRepository) CreateAlbum(ctx context.Context, album *model.Album) (int64, error) {
	query := `
		INSERT INTO albums (user_id, artist, name, cover_path, release_time, genre, description, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	now := time.Now()
	result, err := r.db.ExecContext(ctx, query, album.UserID, album.Artist, album.Name, album.CoverPath,
		album.ReleaseTime, album.Genre, album.Description, now, now)
	if err != nil {
		return 0, fmt.Errorf("create album %q: %w", album.Name, err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("create album %q: last insert id: %w", album.Name, err)
	}
	return id, nil
}

// GetAlbumByID 按 ID 取专辑；不存在时返回 nil, nil
func (r *MySQLAlbumRepository) GetAlbumByID(ctx context.Context, id int64) (*model.Album, error) {
	album, err := scanAlbum(r.db.QueryRowContext(ctx, `SELECT `+albumColumns+` FROM albums WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get album %d: %w", id, err)
	}
	return album, nil
}

// GetAlbumsByUserID 取用户的全部专辑，新建的在前
func (r *MySQLAlbumRepository) GetAlbumsByUserID(ctx context.Context, userID int64) ([]*model.Album, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+albumColumns+` FROM albums WHERE user_id = ? ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list albums of user %d: %w", userID, err)
	}
	defer rows.Close()

	albums := make([]*model.Album, 0)
	for rows.Next() {
		album, err := scanAlbum(rows)
		if err != nil {
			return nil, fmt.Errorf("list albums of user %d: %w", userID, err)
		}
		albums = append(albums, album)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list albums of user %d: %w", userID, err)
	}
	return albums, nil
}

// DeleteAlbum 删除专辑（专辑与曲目的关联随外键级联删除，曲目本身不动）
func (r *MySQLAlbumRepository) DeleteAlbum(ctx context.Context, id int64) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM albums WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete album %d: %w", id, err)
	}
	return nil
}

// RemoveTrackFromAlbum 把曲目移出专辑（曲目本身不动）
func (r *MySQLAlbumRepository) RemoveTrackFromAlbum(ctx context.Context, albumID, trackID int64) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM album_tracks WHERE album_id = ? AND track_id = ?`, albumID, trackID); err != nil {
		return fmt.Errorf("remove track %d from album %d: %w", trackID, albumID, err)
	}
	return nil
}

// GetAlbumTracks 按专辑里的顺序取歌曲；已从曲库删除的不算在内
func (r *MySQLAlbumRepository) GetAlbumTracks(ctx context.Context, albumID int64) ([]*model.Track, error) {
	query := `
		SELECT t.id, t.user_id, t.title, t.artist, t.album, t.cover_art_path,
			   t.hls_playlist_path, t.duration, t.created_at, t.updated_at
		FROM tracks t
		JOIN album_tracks at ON t.id = at.track_id
		WHERE at.album_id = ? AND t.state = ?
		ORDER BY at.position, at.id
	`
	rows, err := r.db.QueryContext(ctx, query, albumID, model.TrackActive)
	if err != nil {
		return nil, fmt.Errorf("list tracks of album %d: %w", albumID, err)
	}
	defer rows.Close()

	tracks := make([]*model.Track, 0)
	for rows.Next() {
		track := &model.Track{}
		err := rows.Scan(&track.ID, &track.UserID, &track.Title, &track.Artist, &track.Album,
			&track.CoverArtPath, &track.HLSPlaylistPath, &track.Duration, &track.CreatedAt, &track.UpdatedAt)
		if err != nil {
			return nil, fmt.Errorf("list tracks of album %d: %w", albumID, err)
		}
		tracks = append(tracks, track)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tracks of album %d: %w", albumID, err)
	}
	return tracks, nil
}

// AddTracksToAlbum 把曲目按给定顺序接在专辑现有曲目之后，一个事务写完
func (r *MySQLAlbumRepository) AddTracksToAlbum(ctx context.Context, albumID int64, trackIDs []int64) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("add tracks to album %d: %w", albumID, err)
	}
	defer tx.Rollback()

	var maxPosition int
	err = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(position), 0) FROM album_tracks WHERE album_id = ?", albumID).Scan(&maxPosition)
	if err != nil {
		return fmt.Errorf("add tracks to album %d: max position: %w", albumID, err)
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO album_tracks (album_id, track_id, position, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("add tracks to album %d: %w", albumID, err)
	}
	defer stmt.Close()

	now := time.Now()
	for i, trackID := range trackIDs {
		if _, err := stmt.ExecContext(ctx, albumID, trackID, maxPosition+i+1, now, now); err != nil {
			return fmt.Errorf("add track %d to album %d: %w", trackID, albumID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("add tracks to album %d: commit: %w", albumID, err)
	}
	return nil
}
