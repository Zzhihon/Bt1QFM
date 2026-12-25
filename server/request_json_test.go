package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"Bt1QFM/core/auth"
	"Bt1QFM/internal/testrepo"
)

// sameByte 读出无穷多个同一字节
type sameByte byte

func (b sameByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

// countedReader 记下读出了多少字节
type countedReader struct {
	r    io.Reader
	read int64
}

func (c *countedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += int64(n)
	return n, err
}

// 不登录的登录接口收到一个不闭合的超长字符串：读到 maxJSONBody 就停，回 413。
// 原来 json.Decoder 一直读到请求体结束才报错：这里的 32 MiB 全部读进内存，回 400（T-SEC-19）
func TestLoginStopsReadingAtTheJSONLimit(t *testing.T) {
	h := NewAuthHandler(testrepo.NewUsers(), auth.NewTokens("test-secret"))
	body := &countedReader{r: io.MultiReader(strings.NewReader(`{"username":"`), io.LimitReader(sameByte('x'), 32<<20))}
	w := httptest.NewRecorder()
	h.LoginHandler(w, httptest.NewRequest(http.MethodPost, "/api/auth/login", body))

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("请求体超过 %d 字节应回 413，实际 %d：%s", maxJSONBody, w.Code, w.Body.String())
	}
	if body.read > maxJSONBody+1 {
		t.Errorf("应读到 %d 字节就停，实际读了 %d 字节", maxJSONBody, body.read)
	}
}
