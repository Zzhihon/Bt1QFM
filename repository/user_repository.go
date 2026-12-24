package repository

import (
	"database/sql"
	"errors"
	"fmt"

	"Bt1QFM/model"

	"github.com/go-sql-driver/mysql"
)

// UserRepository defines the interface for user data operations.
type UserRepository interface {
	CreateUser(user *model.User) (int64, error)
	GetUserByID(id int64) (*model.User, error)
	GetUserByUsername(username string) (*model.User, error)
	GetUserByEmail(email string) (*model.User, error)
	UpdateNeteaseInfo(userID int64, neteaseUsername, neteaseUID string) error
	UpdateUserProfile(userID int64, profile ProfileUpdate) error
}

// ProfileUpdate 是用户自己能改的资料；手机号与网易云信息为空串时写成 NULL
type ProfileUpdate struct {
	Username        string
	Email           string
	Phone           string
	NeteaseUsername string
	NeteaseUID      string
}

// mysqlUserRepository implements UserRepository for MySQL.
type mysqlUserRepository struct {
	db *sql.DB
}

// NewMySQLUserRepository creates a new mysqlUserRepository.
func NewMySQLUserRepository(db *sql.DB) UserRepository {
	return &mysqlUserRepository{db: db}
}

// ErrDuplicateUser 表示用户名或邮箱已存在
var ErrDuplicateUser = errors.New("username or email already exists")

// CreateUser adds a new user to the database.
func (r *mysqlUserRepository) CreateUser(user *model.User) (int64, error) {
	query := "INSERT INTO users (username, email, password_hash, phone, preferences, netease_username, netease_uid) VALUES (?, ?, ?, ?, ?, ?, ?)"
	stmt, err := r.db.Prepare(query)
	if err != nil {
		return 0, fmt.Errorf("failed to prepare create user statement: %w", err)
	}
	defer stmt.Close()

	res, err := stmt.Exec(user.Username, user.Email, user.PasswordHash, user.Phone, user.Preferences, user.NeteaseUsername, user.NeteaseUID)
	if isDuplicateKey(err) {
		return 0, ErrDuplicateUser
	}
	if err != nil {
		return 0, fmt.Errorf("failed to execute create user statement: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("failed to get last insert ID for user: %w", err)
	}
	return id, nil
}

// GetUserByID retrieves a user by their ID.
func (r *mysqlUserRepository) GetUserByID(id int64) (*model.User, error) {
	query := "SELECT id, username, email, password_hash, phone, preferences, netease_username, netease_uid, created_at, updated_at FROM users WHERE id = ?"
	row := r.db.QueryRow(query, id)
	user := &model.User{}
	err := row.Scan(&user.ID, &user.Username, &user.Email, &user.PasswordHash, &user.Phone, &user.Preferences, &user.NeteaseUsername, &user.NeteaseUID, &user.CreatedAt, &user.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // User not found
		}
		return nil, fmt.Errorf("failed to scan user row for ID %d: %w", id, err)
	}
	return user, nil
}

// GetUserByUsername retrieves a user by their username.
func (r *mysqlUserRepository) GetUserByUsername(username string) (*model.User, error) {
	query := "SELECT id, username, email, password_hash, phone, preferences, netease_username, netease_uid, created_at, updated_at FROM users WHERE username = ?"
	row := r.db.QueryRow(query, username)
	user := &model.User{}
	err := row.Scan(&user.ID, &user.Username, &user.Email, &user.PasswordHash, &user.Phone, &user.Preferences, &user.NeteaseUsername, &user.NeteaseUID, &user.CreatedAt, &user.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // User not found
		}
		return nil, fmt.Errorf("failed to scan user row for username %s: %w", username, err)
	}
	return user, nil
}

// GetUserByEmail retrieves a user by their email address.
func (r *mysqlUserRepository) GetUserByEmail(email string) (*model.User, error) {
	query := "SELECT id, username, email, password_hash, phone, preferences, netease_username, netease_uid, created_at, updated_at FROM users WHERE email = ?"
	row := r.db.QueryRow(query, email)
	user := &model.User{}
	err := row.Scan(&user.ID, &user.Username, &user.Email, &user.PasswordHash, &user.Phone, &user.Preferences, &user.NeteaseUsername, &user.NeteaseUID, &user.CreatedAt, &user.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil // User not found
		}
		return nil, fmt.Errorf("failed to scan user row for email %s: %w", email, err)
	}
	return user, nil
}

// UpdateNeteaseInfo updates user's netease username and UID.
func (r *mysqlUserRepository) UpdateNeteaseInfo(userID int64, neteaseUsername, neteaseUID string) error {
	query := "UPDATE users SET netease_username = ?, netease_uid = ?, updated_at = NOW() WHERE id = ?"
	stmt, err := r.db.Prepare(query)
	if err != nil {
		return fmt.Errorf("failed to prepare update netease info statement: %w", err)
	}
	defer stmt.Close()

	_, err = stmt.Exec(model.NewNullString(neteaseUsername), model.NewNullString(neteaseUID), userID)
	if err != nil {
		return fmt.Errorf("failed to execute update netease info statement: %w", err)
	}
	return nil
}

// UpdateUserProfile 一条语句写完资料的五个字段：原来基本信息与网易云信息分两次更新，
// 第二次失败时只改了一半。用户名或邮箱与别人重复时返回 ErrDuplicateUser
func (r *mysqlUserRepository) UpdateUserProfile(userID int64, p ProfileUpdate) error {
	_, err := r.db.Exec("UPDATE users SET username = ?, email = ?, phone = ?, netease_username = ?, netease_uid = ?, updated_at = NOW() WHERE id = ?",
		p.Username, p.Email, model.NewNullString(p.Phone), model.NewNullString(p.NeteaseUsername), model.NewNullString(p.NeteaseUID), userID)
	if isDuplicateKey(err) {
		return ErrDuplicateUser
	}
	if err != nil {
		return fmt.Errorf("update profile of user %d: %w", userID, err)
	}
	return nil
}

// isDuplicateKey 判断是不是唯一键冲突（MySQL 错误码 1062）
func isDuplicateKey(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1062
}
