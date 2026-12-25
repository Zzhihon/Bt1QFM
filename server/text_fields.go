package server

import (
	"fmt"
	"unicode/utf8"
)

// 专辑、曲目、房间表里由用户填写的列的宽度（db/database.go 的建表语句、model/room.go；VARCHAR 按字符计）。
// users 表的见 user_fields.go。前端输入框的 maxLength 与这里一致（web/ui/src/utils/mediaFields.ts）
const (
	maxMediaTextLength  = 255   // tracks 的 title、artist、album，albums 的 artist、name、cover_path
	maxGenreLength      = 100   // albums.genre
	maxDescriptionBytes = 65535 // albums.description 是 TEXT，按字节计
	maxRoomNameLength   = 100   // rooms.name
)

// textField 是请求里要写进某个 VARCHAR 列的一个字段
type textField struct {
	name  string // 请求里的字段名（JSON 键或表单字段），原样写进提示
	value string
	max   int // 列宽，按字符计
}

// tooLongField 返回第一个超出列宽的字段的提示，都不超时返回 ""。
// 原来超长的值直接交给 MySQL：严格模式下报 Error 1406，接口回 500；非严格模式下截断后保存
func tooLongField(fields ...textField) string {
	for _, f := range fields {
		if utf8.RuneCountInString(f.value) > f.max {
			return fmt.Sprintf("%s is too long (at most %d characters)", f.name, f.max)
		}
	}
	return ""
}

// truncateRunes 把 s 截成最多 n 个字符，用于服务端生成的值（文件名当标题、默认房间名），不截断多字节字符
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
