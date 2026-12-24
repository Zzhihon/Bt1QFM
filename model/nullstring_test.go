package model

import (
	"encoding/json"
	"testing"
)

// 可为 NULL 的列写成 JSON 是字符串或 null，不是 sql.NullString 的 {"String":…,"Valid":…}
func TestNullStringMarshalsAsStringOrNull(t *testing.T) {
	for _, tc := range []struct {
		value NullString
		want  string
	}{
		{NewNullString("简介"), `{"description":"简介"}`},
		{NewNullString(""), `{"description":null}`},
		{NullString{}, `{"description":null}`},
	} {
		got, err := json.Marshal(struct {
			Description NullString `json:"description"`
		}{tc.value})
		if err != nil || string(got) != tc.want {
			t.Errorf("%+v 写成 %s（%v），应为 %s", tc.value, got, err, tc.want)
		}
	}
}

// 读写数据库仍按 sql.NullString：驱动给的 []byte 与 nil 都能读进来，写出去是字符串或 nil
func TestNullStringScansAndValuesLikeSQLNullString(t *testing.T) {
	var n NullString
	if err := n.Scan([]byte("x")); err != nil || !n.Valid || n.String != "x" {
		t.Fatalf("Scan([]byte) = %+v, %v", n, err)
	}
	if v, err := n.Value(); err != nil || v != "x" {
		t.Fatalf("Value() = %v, %v，应为 \"x\"", v, err)
	}
	if err := n.Scan(nil); err != nil || n.Valid {
		t.Fatalf("Scan(nil) = %+v, %v，应为 NULL", n, err)
	}
	if v, err := n.Value(); err != nil || v != nil {
		t.Fatalf("NULL 的 Value() = %v, %v，应为 nil", v, err)
	}
}
