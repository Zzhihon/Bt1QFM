package netease

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"Bt1QFM/logger"
)

// Client 是进程里唯一和网易云 API 代理通信的地方：在入口（server、cmd）按配置创建一次，再注入给各模块。
type Client struct {
	baseURL    string
	cookie     string
	httpClient *http.Client
}

// NewClient 创建客户端。cookie 是站点账号的 NETEASE_COOKIE，为空时以未登录身份请求
func NewClient(baseURL, cookie string) *Client {
	if cookie == "" {
		logger.Warn("未设置 NETEASE_COOKIE，网易云请求以未登录身份发送")
	}
	return &Client{
		baseURL: baseURL,
		cookie:  cookie,
		httpClient: &http.Client{
			// 超时在构造时确定：Client 被多个请求共享，运行中修改 Timeout 是数据竞争
			Timeout: 30 * time.Second,
		},
	}
}

// access 决定一次请求以什么身份发出
type access int

const (
	// asAccount：带浏览器请求头与站点账号的 cookie（搜索、歌曲详情、动态封面）
	asAccount access = iota
	// asPCAccount：在 asAccount 之上声明 PC 客户端（os=pc），播放地址接口据此返回正常码率
	asPCAccount
	// anonymous：什么都不带。按任意 uid 或歌单 id 查询用户数据时必须如此，
	// 否则任何人都能借站点账号的身份看到它的私密歌单；歌词接口历来也不带
	anonymous
)

// getJSON 请求 path 并把响应体解析到 out；ctx 结束（如浏览器断开）时请求随之取消。代理报告失败（HTTP 状态或响应体里的业务码 code 不是 200）时返回错误，
// 不解析：失败的响应也是带 code 的 JSON，解析成功后字段全空，见 upstreamFailure。
func (c *Client) getJSON(ctx context.Context, acc access, path string, query url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path+"?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("创建 %s 请求失败: %w", path, err)
	}
	if acc != anonymous {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/91.0.4472.124 Safari/537.36")
		req.Header.Set("Referer", "http://music.163.com/")
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
		if c.cookie != "" {
			req.Header.Set("Cookie", c.cookie)
		}
	}
	if acc == asPCAccount {
		req.AddCookie(&http.Cookie{Name: "os", Value: "pc"})
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求 %s 失败: %w", path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("读取 %s 响应失败: %w", path, err)
	}
	if err := upstreamFailure(path, resp.StatusCode, body); err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("解析 %s 响应失败: %w", path, err)
	}
	return nil
}

// upstreamFailure 检查代理是否报告了失败：HTTP 状态不是 200，或响应里的业务码 code 不是 200
// （代理把网易云的业务码同时放进 HTTP 状态与响应体，限流、风控时是 -460、405 等）。
// 原来只在响应解析不了时看 HTTP 状态：失败的响应也是 JSON，解析成功后字段全空，
// 搜索、用户歌单、歌单详情把它当成“没有结果”，前端提示“没有找到”，不提示失败
func upstreamFailure(path string, status int, body []byte) error {
	var reply struct {
		Code    *int   `json:"code"`
		Msg     string `json:"msg"`
		Message string `json:"message"`
	}
	// 只为读出业务码：响应不是对象（或不是 JSON）时 code 为空，按 HTTP 状态判断，解析失败由调用方报告
	_ = json.Unmarshal(body, &reply)
	failed := status != http.StatusOK || reply.Code != nil && *reply.Code != http.StatusOK
	if !failed {
		return nil
	}
	code := status
	if reply.Code != nil {
		code = *reply.Code
	}
	return fmt.Errorf("%s 返回失败: HTTP %d, code %d, %s", path, status, code, cmp.Or(reply.Msg, reply.Message))
}
