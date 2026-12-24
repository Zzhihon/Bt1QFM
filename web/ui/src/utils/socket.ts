// 后端与页面同源：生产由 nginx 把 /api、/streams、/static、/ws 反代到后端，开发时由 vite 代理（vite.config.ts）。
// 接口与流一律用相对地址；WebSocket 的构造函数要完整地址，只由这里按页面地址拼。
export const wsUrl = (pathAndQuery: string): string =>
  `${window.location.protocol === 'https:' ? 'wss:' : 'ws:'}//${window.location.host}${pathAndQuery}`;

// 一条聊天消息最多的字符数（房间聊天与聊天助手的输入框）。服务端两条聊天 WebSocket 的读上限按它定
// （model/chat.go 的 ChatMessageMaxLength），超过上限的一帧会让连接以 1009 断开、消息丢掉
export const MAX_CHAT_MESSAGE_LENGTH = 2000;

// 主动关闭一条不再需要的 WebSocket（离开房间、换成新连接、组件卸载）：先摘掉回调再关闭。
// close() 之后 onclose 要等握手结束才异步触发，那时调用方往往已经换上新连接或已经卸载；
// 不摘掉的话，迟到的 onclose 会被当成意外断线去重连，或改写新连接的状态（连接标志、心跳定时器）。
// 想让 onclose 照常处理的关闭（如心跳超时后主动断开以触发重连）直接调用 ws.close()。
export function closeQuietly(ws: WebSocket): void {
  ws.onopen = null;
  ws.onmessage = null;
  ws.onerror = null;
  ws.onclose = null;
  ws.close();
}
