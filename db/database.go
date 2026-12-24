package db

import (
	"database/sql"
	"fmt"

	"Bt1QFM/config"
	"Bt1QFM/logger"

	_ "github.com/go-sql-driver/mysql" // MySQL driver
)

var DB *sql.DB

// ConnectDB establishes a connection to the database.
func ConnectDB(cfg *config.Config) error {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%s)/%s?parseTime=true",
		cfg.DBUser, cfg.DBPassword, cfg.DBHost, cfg.DBPort, cfg.DBName)

	var err error
	DB, err = sql.Open("mysql", dsn)
	if err != nil {
		return fmt.Errorf("failed to open database connection: %w", err)
	}

	if err = DB.Ping(); err != nil {
		DB.Close()
		return fmt.Errorf("failed to ping database: %w", err)
	}

	logger.Info("已连接数据库")
	return nil
}

// InitDB initializes the database schema, creating tables if they don't exist,
// and performs necessary data migrations.
func InitDB() error {
	// 按顺序创建表（如果不存在）
	if err := createUsersTable(); err != nil {
		return err
	}
	if err := createTracksTable(); err != nil {
		return err
	}
	if err := createAlbumsTable(); err != nil {
		return err
	}
	if err := createAlbumTracksTable(); err != nil {
		return err
	}
	if err := createNeteaseSongTable(); err != nil {
		return err
	}

	logger.Info("数据库表初始化完成")
	return nil
}

func createUsersTable() error {
	query := `
	CREATE TABLE IF NOT EXISTS users (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		username VARCHAR(100) NOT NULL UNIQUE,
		email VARCHAR(255) NOT NULL UNIQUE,
		password_hash VARCHAR(255) NOT NULL,
		phone VARCHAR(20),
		preferences TEXT,
		-- 用户仓库从 2025 年 6 月起读写这两列，但没有任何建表语句或迁移加过它们，
		-- 新建的库上注册直接报 Error 1054。生产库的列类型待核对（T-DB-04）
		netease_username VARCHAR(255),
		netease_uid VARCHAR(64),
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
	`
	_, err := DB.Exec(query)
	if err != nil {
		return fmt.Errorf("failed to create users table: %w", err)
	}
	logger.Debug("表已就绪", logger.String("table", "users"))
	return nil
}

// 批次 105 之前这里还有 file_path VARCHAR(255) NOT NULL 与 UNIQUE (user_id, file_path)：上传自 2025-06 起
// 不再写这一列（原始音频不落盘，只留 HLS），新建的库在 MySQL 8 默认的 strict 模式下每次上传都报
// Error 1364 "Field 'file_path' doesn't have a default value"。CREATE TABLE IF NOT EXISTS 不改已有的表
func createTracksTable() error {
	query := `
	CREATE TABLE IF NOT EXISTS tracks (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		title VARCHAR(255) NOT NULL,
		artist VARCHAR(255),
		album VARCHAR(255),
		cover_art_path VARCHAR(255),
		hls_playlist_path VARCHAR(255),
		duration FLOAT,
		user_id BIGINT,
		status VARCHAR(50) DEFAULT 'processing',
		state TINYINT DEFAULT 1,
		source VARCHAR(20) DEFAULT 'library',
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
		CONSTRAINT fk_user_tracks FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
	`
	_, err := DB.Exec(query)
	if err != nil {
		return fmt.Errorf("failed to create tracks table: %w", err)
	}
	logger.Debug("表已就绪", logger.String("table", "tracks"))
	return nil
}

// createAlbumsTable 创建专辑表
func createAlbumsTable() error {
	query := `
	CREATE TABLE IF NOT EXISTS albums (
		id BIGINT PRIMARY KEY AUTO_INCREMENT,
		user_id BIGINT NOT NULL,
		artist VARCHAR(255) NOT NULL,
		name VARCHAR(255) NOT NULL,
		cover_path VARCHAR(255),
		release_time DATETIME,
		genre VARCHAR(100),
		description TEXT,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL,
		FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
		INDEX idx_user_id (user_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
	`
	_, err := DB.Exec(query)
	if err != nil {
		return fmt.Errorf("failed to create albums table: %w", err)
	}
	logger.Debug("表已就绪", logger.String("table", "albums"))
	return nil
}

// createAlbumTracksTable 创建专辑歌曲关联表
func createAlbumTracksTable() error {
	query := `
	CREATE TABLE IF NOT EXISTS album_tracks (
		id BIGINT PRIMARY KEY AUTO_INCREMENT,
		album_id BIGINT NOT NULL,
		track_id BIGINT NOT NULL,
		position INT NOT NULL DEFAULT 0,
		created_at DATETIME NOT NULL,
		updated_at DATETIME NOT NULL,
		FOREIGN KEY (album_id) REFERENCES albums(id) ON DELETE CASCADE,
		FOREIGN KEY (track_id) REFERENCES tracks(id) ON DELETE CASCADE,
		UNIQUE KEY unique_album_track (album_id, track_id),
		INDEX idx_album_id (album_id),
		INDEX idx_track_id (track_id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
	`
	_, err := DB.Exec(query)
	if err != nil {
		return fmt.Errorf("failed to create album_tracks table: %w", err)
	}
	logger.Debug("表已就绪", logger.String("table", "album_tracks"))
	return nil
}

func createNeteaseSongTable() error {
	query := `
	CREATE TABLE IF NOT EXISTS netease_song (
		id BIGINT AUTO_INCREMENT PRIMARY KEY,
		title VARCHAR(255) NOT NULL,
		artist VARCHAR(255),
		album VARCHAR(255),
		file_path VARCHAR(255),
		cover_art_path VARCHAR(255),
		hls_playlist_path VARCHAR(255),
		duration FLOAT,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
	`
	_, err := DB.Exec(query)
	if err != nil {
		return fmt.Errorf("failed to create netease_song table: %w", err)
	}
	logger.Debug("表已就绪", logger.String("table", "netease_song"))
	return nil
}
