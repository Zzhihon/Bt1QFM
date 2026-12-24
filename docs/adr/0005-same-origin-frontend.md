# ADR 0005：前端只用同源地址

- 状态：已采纳（2026-12-25，批次 133）
- 执行：`web/ui/scripts/check-conventions.mjs` 规则 7（`new WebSocket` 的参数只能是 `wsUrl(...)`），
  规则 2（流地址只由 `utils/stream.ts` 拼）；e2e 不注入后端地址，所有请求经 preview 代理发往同源

## 背景

前端访问后端有两套规则：

| 做法 | 用在哪里 |
|---|---|
| `getBackendUrl()` 拼绝对地址：取部署时注入的 `window.__ENV__.BACKEND_URL`，没有配置时回落到 `http://localhost:8080` | 5 个文件 15 处：个人播放列表、歌词、收藏页、元数据补全、聊天助手的 WebSocket |
| 相对地址 | 13 个文件 26 处：登录资料、房间、上传、专辑、公告，以及全部流地址与房间的 WebSocket |

结果：
- 聊天助手的 WebSocket 连 `BACKEND_URL`，房间的 WebSocket 连页面所在的源，两条连接可能连到不同的源；
- 运行时配置要部署目录里单独放一份 `config/env-config.js`，每个标签页每 30 秒轮询一次；
- `vite` 开发服务器没有代理 `/ws`，开发时两条 WebSocket 都连不上。

相对地址早已覆盖核心功能。生产能用，说明前端所在的域名下已经反代了后端。

## 决策

- 前端的接口、流与 WebSocket 一律发往页面所在的源。
  - 生产：nginx 在前端域名下把 `/api`、`/streams`、`/static`、`/ws` 反代到后端，`/ws` 要转发 `Upgrade` 头；
  - 开发：`vite.config.ts` 把这四个前缀代理到 `VITE_BACKEND_URL`。
- WebSocket 的构造函数要完整地址，只由 `utils/socket.ts` 的 `wsUrl(路径)` 按页面的协议与 host 拼出。
- 认证拦截器只给本站的请求附令牌，不存在“第二个后端源”。

## 后果

- 不再有运行时配置文件，部署目录里的 `config/env-config.js`、`poll-config.js` 已无人加载。
- 前后端拆到不同域名时，要么由前端域名反代，要么重新引入后端地址配置；后者要同时改 `wsUrl`、认证拦截器的同源判断，并让后端的 CORS 允许带凭据的请求。
- 部署核对项：生产 nginx 的 WebSocket 反代要覆盖整个 `/ws/` 前缀，见 TASKS.md `T-WEB-70`。
