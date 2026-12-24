package repository

import (
	"database/sql"
	"fmt"
	"time"

	"Bt1QFM/db"
	"Bt1QFM/logger"
	"Bt1QFM/model"
)

// TrackRepository defines the interface for track data operations.
type TrackRepository interface {
	CreateTrack(track *model.Track) (int64, error)
	GetTrackByID(id int64) (*model.Track, error)
	GetAllTracksByUserID(userID int64) ([]*model.Track, error)
	UpdateTrackHLSPath(trackID int64, hlsPath string, duration float32) error
	UpdateTrackCoverArtPath(trackID int64, coverPath string) error
	UpdateTrackStatus(trackID int64, status string) error
	UpdateTrackState(trackID int64, state int8) error
}

// mysqlTrackRepository implements TrackRepository for MySQL.
type mysqlTrackRepository struct {
	DB *sql.DB
}

// NewMySQLTrackRepository creates a new instance of mysqlTrackRepository.
func NewMySQLTrackRepository() TrackRepository {
	return &mysqlTrackRepository{DB: db.DB}
}

// CreateTrack adds a new track to the database.
func (r *mysqlTrackRepository) CreateTrack(track *model.Track) (int64, error) {
	query := `INSERT INTO tracks (title, artist, album, cover_art_path, hls_playlist_path, duration, user_id, source, created_at, updated_at)
	           VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	stmt, err := r.DB.Prepare(query)
	if err != nil {
		return 0, fmt.Errorf("failed to prepare statement for CreateTrack: %w", err)
	}
	defer stmt.Close()

	now := time.Now()
	// 如果没有设置source，默认为library
	if track.Source == "" {
		track.Source = "library"
	}
	res, err := stmt.Exec(track.Title, track.Artist, track.Album, track.CoverArtPath, track.HLSPlaylistPath, track.Duration, track.UserID, track.Source, now, now)
	if err != nil {
		return 0, fmt.Errorf("failed to execute CreateTrack: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("failed to get last insert ID for CreateTrack: %w", err)
	}
	logger.Info("Track created", logger.Int64("trackId", id), logger.String("title", track.Title), logger.String("source", track.Source))
	return id, nil
}

// GetTrackByID 按 ID 取曲目。已删除（软删除）的与不存在的一样返回 nil：
// 调用方（加进播放列表、补全播放列表、删除）都不该看到删掉的歌
func (r *mysqlTrackRepository) GetTrackByID(id int64) (*model.Track, error) {
	query := `SELECT id, user_id, title, artist, album, cover_art_path, hls_playlist_path, duration, state, source, created_at, updated_at
	           FROM tracks WHERE id = ? AND state = ?`
	row := r.DB.QueryRow(query, id, model.TrackActive)

	track := &model.Track{}
	err := row.Scan(&track.ID, &track.UserID, &track.Title, &track.Artist, &track.Album, &track.CoverArtPath, &track.HLSPlaylistPath, &track.Duration, &track.State, &track.Source, &track.CreatedAt, &track.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // Track not found
		}
		return nil, fmt.Errorf("failed to scan track by ID %d: %w", id, err)
	}
	return track, nil
}

// GetAllTracksByUserID 取用户的全部曲目（不含已删除的），新上传的在前
func (r *mysqlTrackRepository) GetAllTracksByUserID(userID int64) ([]*model.Track, error) {
	query := `SELECT id, user_id, title, artist, album, cover_art_path, hls_playlist_path, duration, state, source, created_at, updated_at
	           FROM tracks WHERE user_id = ? AND state = ? ORDER BY created_at DESC`
	rows, err := r.DB.Query(query, userID, model.TrackActive)
	if err != nil {
		return nil, fmt.Errorf("failed to query tracks for user ID %d: %w", userID, err)
	}
	defer rows.Close()

	tracks := make([]*model.Track, 0)
	for rows.Next() {
		track := &model.Track{}
		err := rows.Scan(&track.ID, &track.UserID, &track.Title, &track.Artist, &track.Album, &track.CoverArtPath, &track.HLSPlaylistPath, &track.Duration, &track.State, &track.Source, &track.CreatedAt, &track.UpdatedAt)
		if err != nil {
			return nil, fmt.Errorf("failed to scan track in GetAllTracksByUserID: %w", err)
		}
		tracks = append(tracks, track)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error during rows iteration in GetAllTracksByUserID: %w", err)
	}

	return tracks, nil
}

// UpdateTrackHLSPath updates the HLS playlist path and duration for a given track ID.
func (r *mysqlTrackRepository) UpdateTrackHLSPath(trackID int64, hlsPath string, duration float32) error {
	query := `UPDATE tracks SET hls_playlist_path = ?, duration = ?, updated_at = ? WHERE id = ?`
	stmt, err := r.DB.Prepare(query)
	if err != nil {
		return fmt.Errorf("failed to prepare statement for UpdateTrackHLSPath: %w", err)
	}
	defer stmt.Close()

	_, err = stmt.Exec(hlsPath, duration, time.Now(), trackID)
	if err != nil {
		return fmt.Errorf("failed to execute UpdateTrackHLSPath for track ID %d: %w", trackID, err)
	}
	logger.Info("HLS path updated", logger.Int64("trackId", trackID), logger.String("path", hlsPath))
	return nil
}

// UpdateTrackCoverArtPath updates the cover art path for a given track ID.
func (r *mysqlTrackRepository) UpdateTrackCoverArtPath(trackID int64, coverPath string) error {
	query := `UPDATE tracks SET cover_art_path = ?, updated_at = ? WHERE id = ?`
	stmt, err := r.DB.Prepare(query)
	if err != nil {
		return fmt.Errorf("failed to prepare statement for UpdateTrackCoverArtPath: %w", err)
	}
	defer stmt.Close()

	_, err = stmt.Exec(coverPath, time.Now(), trackID)
	if err != nil {
		return fmt.Errorf("failed to execute UpdateTrackCoverArtPath for track ID %d: %w", trackID, err)
	}
	logger.Info("Cover art path updated", logger.Int64("trackId", trackID), logger.String("path", coverPath))
	return nil
}

// UpdateTrackStatus updates the processing status for a given track ID.
func (r *mysqlTrackRepository) UpdateTrackStatus(trackID int64, status string) error {
	query := `UPDATE tracks SET status = ?, updated_at = ? WHERE id = ?`
	stmt, err := r.DB.Prepare(query)
	if err != nil {
		return fmt.Errorf("failed to prepare statement for UpdateTrackStatus: %w", err)
	}
	defer stmt.Close()

	_, err = stmt.Exec(status, time.Now(), trackID)
	if err != nil {
		return fmt.Errorf("failed to execute UpdateTrackStatus for track ID %d: %w", trackID, err)
	}
	logger.Info("Track status updated", logger.Int64("trackId", trackID), logger.String("status", status))
	return nil
}

// UpdateTrackState updates the state for a given track ID (0=deleted, 1=normal).
func (r *mysqlTrackRepository) UpdateTrackState(trackID int64, state int8) error {
	query := `UPDATE tracks SET state = ?, updated_at = ? WHERE id = ?`
	stmt, err := r.DB.Prepare(query)
	if err != nil {
		return fmt.Errorf("failed to prepare statement for UpdateTrackState: %w", err)
	}
	defer stmt.Close()

	_, err = stmt.Exec(state, time.Now(), trackID)
	if err != nil {
		return fmt.Errorf("failed to execute UpdateTrackState for track ID %d: %w", trackID, err)
	}
	logger.Info("Track state updated", logger.Int64("trackId", trackID), logger.Int("state", int(state)))
	return nil
}
