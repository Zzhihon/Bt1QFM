package model

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
)

// NullString 是数据库里可为 NULL 的字符串列。读写数据库与 sql.NullString 相同（嵌入它），
// 写成 JSON 时是字符串或 null：sql.NullString 会写成 {"String":…,"Valid":…}，前端拿到的是一个对象
// （专辑页因此把简介显示成 "[object Object]"）
type NullString struct {
	sql.NullString
}

// database/sql 经这两个接口读写它（Scan 与 Value 来自嵌入的 sql.NullString）
var (
	_ sql.Scanner   = (*NullString)(nil)
	_ driver.Valuer = NullString{}
)

// NewNullString 把空串记为 NULL
func NewNullString(s string) NullString {
	return NullString{sql.NullString{String: s, Valid: s != ""}}
}

// MarshalJSON 把 NULL 写成 null，其余写成字符串
func (n NullString) MarshalJSON() ([]byte, error) {
	if !n.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(n.String)
}
