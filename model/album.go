package model

import (
	"time"
)

// Album 表示一张专辑
type Album struct {
	ID          int64      `json:"id"`
	UserID      int64      `json:"userId"`
	Artist      string     `json:"artist"`
	Name        string     `json:"name"`
	CoverPath   string     `json:"coverPath"`
	ReleaseTime time.Time  `json:"releaseTime"`
	Genre       string     `json:"genre"`
	Description NullString `json:"description"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}
