package model

import (
	"time"
)

// User represents a user in the system.
type User struct {
	ID              int64      `json:"id"`
	Username        string     `json:"username"`
	Email           string     `json:"email"`
	PasswordHash    string     `json:"-"`     // 不出现在任何响应里
	Phone           NullString `json:"phone"` // 可为 NULL 的四列在 JSON 里是字符串或 null（见 NullString）
	Preferences     NullString `json:"preferences"`
	NeteaseUsername NullString `json:"neteaseUsername"` // 网易云用户名
	NeteaseUID      NullString `json:"neteaseUID"`      // 网易云用户 UID
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}
