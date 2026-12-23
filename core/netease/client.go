package netease

import (
	"encoding/json"
	"fmt"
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

// getJSON 请求 path 并把响应体解析到 out。业务状态码（响应体里的 code）由调用方检查：
// 有的接口要原样转给前端，代理也常在 HTTP 非 200 时仍返回带 code 的 JSON。
func (c *Client) getJSON(acc access, path string, query url.Values, out any) error {
	req, err := http.NewRequest(http.MethodGet, c.baseURL+path+"?"+query.Encode(), nil)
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

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s 返回 HTTP %d", path, resp.StatusCode)
		}
		return fmt.Errorf("解析 %s 响应失败: %w", path, err)
	}
	return nil
}
