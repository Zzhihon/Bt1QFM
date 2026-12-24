package model

import (
	"time"
)

// User represents a user in the system.
type User struct {
	ID              int64      `json:"id"`
	Username        string     `json:"username"`
	Email           string     `json:"email"`
	PasswordHash    string     `json:"-"`                         // Not exposed in API responses
	Phone           NullString `json:"phone,omitempty"`           // 支持NULL值
	Preferences     NullString `json:"preferences,omitempty"`     // 支持NULL值
	NeteaseUsername NullString `json:"neteaseUsername,omitempty"` // 网易云用户名
	NeteaseUID      NullString `json:"neteaseUID,omitempty"`      // 网易云用户UID
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}
