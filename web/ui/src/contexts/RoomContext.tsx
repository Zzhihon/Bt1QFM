import React, { createContext, useContext, useState, useCallback, useRef, useEffect, ReactNode } from 'react';
import { useAuth } from './AuthContext';
import { useToast } from './ToastContext';
import { closeQuietly } from '../utils/socket';
import { useListenSync } from './roomListenSync';
import {
  Room,
  RoomMember,
  RoomMemberOnline,
  RoomInfo,
  RoomPlaylistItem,
  RoomPlaylistUpdate,
  RoomWSMessage,
  RoomWSMessageType,
  MasterSyncData,
  SongChangeData,
  ConnectionStatus,
  DisconnectReason,
  ConnectionStateData,
} from '../types';

// HTTP 添加歌曲请求参数
interface AddSongToRoomParams {
  songId: string;
  name: string;
  artist: string;
  cover?: string;
  duration?: number;
  source?: string;
  hlsUrl?: string;
}

interface RoomContextType {
  // 状态
  currentRoom: RoomInfo | null;
  members: RoomMemberOnline[];
  playlist: RoomPlaylistItem[];
  myMember: RoomMember | null;
  isConnected: boolean;
  isLoading: boolean;
  error: string | null;
  reconnectAttempt: number; // 重连尝试次数
  isOwner: boolean; // 是否是房主
  isSyncing: boolean; // 一起听正在跟随房主切歌或调整进度

  // 新增：详细的连接状态
  connectionStatus: ConnectionStatus;
  disconnectReason: DisconnectReason | null;
  lastHeartbeat: number | null; // 最后心跳时间
  serverTimeDiff: number; // 服务器时间差（毫秒）
  reconnectCountdown: number | null; // 重连倒计时（秒）

  // 房间操作
  createRoom: (name: string) => Promise<Room | null>;
  joinRoom: (roomId: string) => Promise<boolean>;
  leaveRoom: () => Promise<void>;
  disbandRoom: () => Promise<void>; // 解散房间（仅房主）

  // 切换我在房间里的模式：播放器立即切换，再通知服务端，失败时撤销并提示；服务端确认后才更新 myMember，返回是否成功
  switchMode: (mode: 'chat' | 'listen') => Promise<boolean>;

  // 歌单操作
  addSong: (song: Omit<RoomPlaylistItem, 'position' | 'addedBy' | 'addedAt'>) => void;
  addSongToRoom: (roomId: string, song: AddSongToRoomParams) => Promise<boolean>; // HTTP API 添加歌曲到指定房间
  removeSong: (item: RoomPlaylistItem) => void;
  reorderPlaylist: (fromIndex: number, toIndex: number) => void; // 拖拽排序歌单

  // 聊天
  sendMessage: (content: string) => void;

  // 权限管理
  transferOwner: (targetUserId: number) => void;
  grantControl: (targetUserId: number, canControl: boolean) => void;

  // 房主同步上报
  reportMasterPlayback: (data: Omit<MasterSyncData, 'serverTime' | 'masterId' | 'masterName'>) => void;
  // 请求房主播放状态
  requestMasterPlayback: () => void;
  // 切歌同步（有权限用户切歌后发送）
  sendSongChange: (data: Omit<SongChangeData, 'changedBy' | 'changedByName' | 'timestamp'>) => void;
}

const RoomContext = createContext<RoomContextType | undefined>(undefined);

// applyMemberEvent 把一条成员增量（上线、离开、角色与权限变化）应用到成员列表上；不是成员增量时原样返回。
// 纯函数：重连后取成员快照期间收到的增量，要按收到的顺序在快照上重放一遍
function applyMemberEvent(members: RoomMemberOnline[], message: RoomWSMessage): RoomMemberOnline[] {
  const data = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
  switch (message.type) {
    case 'join': {
      // 有人上线（他在这个房间的第一条连接接入）：服务端带上他的成员信息；旧版后端只带用户名，按普通成员显示
      if (!message.userId || !message.username) return members;
      const joined: RoomMemberOnline = data
        ? data as RoomMemberOnline
        : { userId: message.userId, username: message.username, role: 'member', mode: 'chat', canControl: false, joinedAt: message.timestamp };
      return [...members.filter(m => m.userId !== joined.userId), joined];
    }
    case 'leave':
      return message.userId ? members.filter(m => m.userId !== message.userId) : members;
    case 'role_update': {
      if (!data) return members;
      const { userId, role } = data as { userId: number; role: string };
      return members.map(m => m.userId === userId ? { ...m, role: role as 'owner' | 'admin' | 'member' } : m);
    }
    case 'grant_control': {
      if (!data) return members;
      const { userId, canControl } = data as { userId: number; canControl: boolean };
      return members.map(m => m.userId === userId ? { ...m, canControl } : m);
    }
    default:
      return members;
  }
}

export const RoomProvider: React.FC<{ children: ReactNode }> = ({ children }) => {
  const { currentUser, authToken } = useAuth();
  const { addToast } = useToast();

  // 状态
  const [currentRoom, setCurrentRoom] = useState<RoomInfo | null>(null);
  const [members, setMembers] = useState<RoomMemberOnline[]>([]);
  const [playlist, setPlaylist] = useState<RoomPlaylistItem[]>([]);
  const [myMember, setMyMember] = useState<RoomMember | null>(null);
  const [isConnected, setIsConnected] = useState(false);
  const [isLoading, setIsLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [reconnectAttempt, setReconnectAttempt] = useState(0);

  // 新增：详细的连接状态
  const [connectionStatus, setConnectionStatus] = useState<ConnectionStatus>('disconnected');
  const [disconnectReason, setDisconnectReason] = useState<DisconnectReason | null>(null);
  const [lastHeartbeat, setLastHeartbeat] = useState<number | null>(null);
  const [serverTimeDiff, setServerTimeDiff] = useState(0);
  const [reconnectCountdown, setReconnectCountdown] = useState<number | null>(null);

  // WebSocket 引用
  const wsRef = useRef<WebSocket | null>(null);
  const reconnectTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const pingIntervalRef = useRef<ReturnType<typeof setInterval> | null>(null);
  const pongTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const countdownIntervalRef = useRef<ReturnType<typeof setInterval> | null>(null);
  const reconnectAttemptsRef = useRef(0);
  const maxReconnectAttempts = 10;
  const currentRoomIdRef = useRef<string | null>(null);
  // 正在取的成员快照之后收到的成员增量；没有在取快照时为 null。只有最近一次发起的快照会被采用
  const memberEventsSinceSnapshotRef = useRef<RoomWSMessage[] | null>(null);
  const lastPongTimeRef = useRef<number>(Date.now());
  const isManualDisconnectRef = useRef(false); // 标记是否为手动断开（离开房间等）
  // 当前连接断开的原因（服务端的 connection_state 通知或心跳超时），供 onclose 判断要不要重连。
  // onclose 是建连时创建的闭包，读 disconnectReason 状态只能读到建连那一刻的值
  const closeReasonRef = useRef<DisconnectReason | null>(null);

  // 清理函数
  const cleanup = useCallback(() => {
    if (pingIntervalRef.current) {
      clearInterval(pingIntervalRef.current);
      pingIntervalRef.current = null;
    }
    if (reconnectTimeoutRef.current) {
      clearTimeout(reconnectTimeoutRef.current);
      reconnectTimeoutRef.current = null;
    }
    if (pongTimeoutRef.current) {
      clearTimeout(pongTimeoutRef.current);
      pongTimeoutRef.current = null;
    }
    if (countdownIntervalRef.current) {
      clearInterval(countdownIntervalRef.current);
      countdownIntervalRef.current = null;
    }
    if (wsRef.current) {
      closeQuietly(wsRef.current);
      wsRef.current = null;
    }
    setIsConnected(false);
    setConnectionStatus('disconnected');
    setReconnectCountdown(null);
    reconnectAttemptsRef.current = 0;
    setReconnectAttempt(0);
    currentRoomIdRef.current = null;
    isManualDisconnectRef.current = false;
  }, []);

  // 不在房间了（自己离开或解散、房间被房主解散、登出）：断开连接、清空房间状态。
  // PlayerContext 随后收到"不在房间"的 room-playlist-update，退出听歌模式（不论当前在哪个页面）
  const resetRoom = useCallback(() => {
    cleanup();
    setCurrentRoom(null);
    setMembers([]);
    setPlaylist([]);
    setMyMember(null);
  }, [cleanup]);

  // 登出（含 401 被动登出）时离开房间：令牌已清除，不再通知服务端，只断开连接（服务端随连接断开把我标为离线）。
  // 否则连接仍以上一个账号的身份留在房间里，播放器也停在听歌模式、拿着上一个账号的个人播放快照
  useEffect(() => {
    if (!currentUser && currentRoom) resetRoom();
  }, [currentUser, currentRoom, resetRoom]);

  // 发送 WebSocket 消息
  const sendWSMessage = useCallback((type: RoomWSMessageType, data?: unknown) => {
    if (wsRef.current && wsRef.current.readyState === WebSocket.OPEN) {
      const message: RoomWSMessage = {
        type,
        roomId: currentRoom?.id,
        userId: currentUser?.id as number,
        username: currentUser?.username,
        data: data ? JSON.stringify(data) : undefined,
        timestamp: Date.now(),
      };
      wsRef.current.send(JSON.stringify(message));
    }
  }, [currentRoom?.id, currentUser]);

  // 取服务端的房间歌单（位置从 0 连续编号），以它为准
  // 取房间歌单；失败返回 null。由调用方决定要不要采用（取的期间可能已换了房间）
  const fetchRoomPlaylist = useCallback(async (roomId: string): Promise<RoomPlaylistItem[] | null> => {
    const response = await fetch(`/api/rooms/${roomId}/playlist`, {
      headers: {
        'Authorization': `Bearer ${authToken}`,
      },
    });
    return response.ok ? ((await response.json()) || []) : null;
  }, [authToken]);

  // 重新取房间歌单，取回时仍在这个房间才采用
  const refreshRoomPlaylist = useCallback((roomId: string) => {
    fetchRoomPlaylist(roomId)
      .then((list) => { if (list && currentRoomIdRef.current === roomId) setPlaylist(list); })
      .catch((err) => console.error('[RoomContext] 重新获取房间歌单失败:', err));
  }, [fetchRoomPlaylist]);

  // 取房间信息（含此刻在线的成员：服务端以连着的 WebSocket 为准）；失败返回 null
  const fetchRoomInfo = useCallback(async (roomId: string): Promise<RoomInfo | null> => {
    const response = await fetch(`/api/rooms/${roomId}`, {
      headers: {
        'Authorization': `Bearer ${authToken}`,
      },
    });
    return response.ok ? response.json() : null;
  }, [authToken]);

  // 处理 WebSocket 消息
  const handleWSMessage = useCallback((event: MessageEvent) => {
    try {
      const message: RoomWSMessage = JSON.parse(event.data);

      switch (message.type) {
        case 'join':
        case 'leave':
        case 'role_update':
        case 'grant_control':
          memberEventsSinceSnapshotRef.current?.push(message);
          setMembers(prev => applyMemberEvent(prev, message));
          break;

        case 'chat':
          // 聊天消息 - 通过自定义事件分发给 RoomChat 组件
          if (message.userId && message.username && message.data) {
            const chatData = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
            const chatMessage = {
              id: message.timestamp,
              userId: message.userId,
              username: message.username,
              content: chatData.content,
              timestamp: message.timestamp,
              type: 'chat' as const,
            };
            window.dispatchEvent(new CustomEvent('room-chat-message', { detail: chatMessage }));
          }
          break;

        case 'playlist':
          // 歌单每次增删、排序后，服务端发来写入的完整歌单（位置从 0 连续编号），以它为准
          if (message.data) {
            const data = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
            setPlaylist(data as RoomPlaylistItem[]);
          }
          break;

        case 'song_add':
        case 'song_del':
        case 'playlist_reorder':
          // 旧版后端只广播这三种增量消息、不发完整歌单（前端先于后端上线的这段时间）：按服务端歌单重新取一次。
          // 新版后端不再发送它们，后端上线后可删除（T-ROOM-04）
          if (message.roomId) {
            refreshRoomPlaylist(message.roomId);
          }
          break;

        case 'song_search':
          // 歌曲搜索结果 - 通过自定义事件分发给 RoomChat 组件
          if (message.userId && message.username && message.data) {
            const searchData = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
            const chatMessage = {
              id: message.timestamp || Date.now(),
              userId: message.userId,
              username: message.username,
              content: `搜索「${searchData.query}」的结果：`,
              timestamp: message.timestamp || Date.now(),
              type: 'song_search' as const,
              songs: searchData.songs?.map((song: { id: number; name: string; artists: string[]; album: string; duration: number; coverUrl: string; hlsUrl: string; source: string }) => ({
                id: song.id,
                name: song.name,
                artists: song.artists,
                album: song.album,
                duration: song.duration,
                coverUrl: song.coverUrl,
                hlsUrl: song.hlsUrl,
                source: song.source,
              })),
            };
            window.dispatchEvent(new CustomEvent('room-chat-message', { detail: chatMessage }));
          }
          break;

        case 'pong':
          // 心跳响应 - 记录最后收到 pong 的时间
          lastPongTimeRef.current = Date.now();
          setLastHeartbeat(Date.now());
          // 清除 pong 超时定时器
          if (pongTimeoutRef.current) {
            clearTimeout(pongTimeoutRef.current);
            pongTimeoutRef.current = null;
          }
          // 解析服务器时间差
          if (message.data) {
            const pongData = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
            if (pongData.serverTime) {
              const diff = Date.now() - pongData.serverTime;
              setServerTimeDiff(diff);
            }
          }
          break;

        case 'connection_state':
          // 服务器发送的连接状态通知
          if (message.data) {
            const stateData = typeof message.data === 'string'
              ? JSON.parse(message.data) as ConnectionStateData
              : message.data as ConnectionStateData;

            if (stateData.state === 'connected') {
              // 服务端把这条连接注册进房间之后才算连上：之前切模式、上报，服务端找不到这条连接，模式会丢
              setIsConnected(true);
              setConnectionStatus('connected');
              setDisconnectReason(null);
              setError(null);
              // 服务端注册好这条连接后，在线成员里才有自己；断线期间错过的成员与歌单变化也在这里补上
              // 取快照期间收到的上线、离开不能被快照盖掉：记下来，快照到了在它上面重放
              const roomId = currentRoomIdRef.current;
              if (roomId) {
                const events: RoomWSMessage[] = [];
                memberEventsSinceSnapshotRef.current = events;
                fetchRoomInfo(roomId)
                  .then((info) => {
                    if (info && memberEventsSinceSnapshotRef.current === events && currentRoomIdRef.current === roomId) {
                      setMembers(events.reduce(applyMemberEvent, info.members || []));
                    }
                  })
                  .catch((err) => console.error('刷新房间成员失败:', err))
                  .finally(() => {
                    if (memberEventsSinceSnapshotRef.current === events) memberEventsSinceSnapshotRef.current = null;
                  });
                refreshRoomPlaylist(roomId);
              }
            } else if (stateData.state === 'disconnected') {
              // 服务器主动断开连接
              const reason = stateData.reason as DisconnectReason || 'unknown';
              closeReasonRef.current = reason;
              setDisconnectReason(reason);

              // 根据断线原因设置错误消息
              const reasonMessages: Record<string, string> = {
                'heartbeat_timeout': '心跳超时，连接已断开',
                'replaced_by_new_connection': '您在其他地方登录，连接已断开',
                'server_error': '服务器错误',
              };
              setError(reasonMessages[reason] || '连接已断开');
            }
          }
          break;

        case 'error':
          // 错误消息
          if (message.data) {
            const data = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
            setError((data as { message: string }).message || '发生错误');
          }
          break;

        case 'master_sync':
          // 房主播放同步 - 通过自定义事件分发给播放器同步
          if (message.data) {
            const syncData = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
            window.dispatchEvent(new CustomEvent('room-master-sync', { detail: syncData }));
          }
          break;

        case 'master_request':
          // 收到请求房主播放状态的消息 - 通过自定义事件通知房主立即上报
          window.dispatchEvent(new CustomEvent('room-master-request'));
          break;

        case 'master_mode':
          // 房主模式变更通知 - 通过自定义事件通知
          if (message.data) {
            const modeData = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
            window.dispatchEvent(new CustomEvent('room-master-mode-change', { detail: modeData }));
          }
          break;

        case 'song_change':
          // 有权限用户切歌后的同步消息：听歌模式的成员与房主在 useListenSync 里跟着切歌
          if (message.data) {
            const songChangeData = typeof message.data === 'string' ? JSON.parse(message.data) : message.data;
            window.dispatchEvent(new CustomEvent('room-song-change', { detail: songChangeData }));
          }
          break;

        case 'room_disband': {
          // 房间被解散：自己解散时 disbandRoom 已标记手动断开，不再提示
          const disbandedByMe = isManualDisconnectRef.current;
          resetRoom();
          if (!disbandedByMe) addToast({ type: 'warning', message: '房间已被房主解散', duration: 4000 });
          break;
        }
      }
    } catch (err) {
      console.error('解析 WebSocket 消息失败:', err);
    }
  }, [resetRoom, addToast, fetchRoomInfo, refreshRoomPlaylist]);

  // 计算重连延迟（指数退避）
  const getReconnectDelay = useCallback((attempt: number): number => {
    // 指数退避: 1s, 2s, 4s, 8s, 16s, 最大30s
    const baseDelay = 1000;
    const maxDelay = 30000;
    const delay = Math.min(baseDelay * Math.pow(2, attempt), maxDelay);
    // 添加随机抖动 (±10%)
    const jitter = delay * 0.2 * (Math.random() - 0.5);
    return Math.floor(delay + jitter);
  }, []);

  // 重连定时器到点时调用最新的 connectWebSocket：attemptReconnect 只创建一次，直接引用会拿到首次渲染时的版本，
  // 那时 AuthProvider 还没把登录态写进来（在 effect 里才写），一调用就返回，永远连不回去
  const connectWebSocketRef = useRef<(roomId: string) => void>(() => {});

  // 尝试重连
  const attemptReconnect = useCallback((roomId: string, reason?: DisconnectReason) => {
    // 如果是手动断开，不重连
    if (isManualDisconnectRef.current) {
      console.log('手动断开连接，不进行重连');
      return;
    }

    // 如果是被新连接替换，不重连
    if (reason === 'replaced_by_new_connection') {
      console.log('被新连接替换，不进行重连');
      setConnectionStatus('disconnected');
      return;
    }

    if (reconnectAttemptsRef.current >= maxReconnectAttempts) {
      console.log('已达到最大重连次数，停止重连');
      setConnectionStatus('failed');
      setError('连接失败，请刷新页面重试');
      return;
    }

    // 检查网络状态
    if (!navigator.onLine) {
      console.log('网络离线，等待网络恢复...');
      setConnectionStatus('disconnected');
      setDisconnectReason('network_error');
      setError('网络已断开，等待恢复...');
      return;
    }

    reconnectAttemptsRef.current += 1;
    setReconnectAttempt(reconnectAttemptsRef.current);
    setConnectionStatus('reconnecting');

    const delay = getReconnectDelay(reconnectAttemptsRef.current - 1);
    const delaySeconds = Math.ceil(delay / 1000);
    console.log(`第 ${reconnectAttemptsRef.current} 次重连，${delay}ms 后尝试...`);
    setError(`连接断开，${delaySeconds}秒后重连 (${reconnectAttemptsRef.current}/${maxReconnectAttempts})`);

    // 启动倒计时
    let countdown = delaySeconds;
    setReconnectCountdown(countdown);

    // 清理之前的倒计时
    if (countdownIntervalRef.current) {
      clearInterval(countdownIntervalRef.current);
    }

    countdownIntervalRef.current = setInterval(() => {
      countdown -= 1;
      if (countdown > 0) {
        setReconnectCountdown(countdown);
      } else {
        setReconnectCountdown(null);
        if (countdownIntervalRef.current) {
          clearInterval(countdownIntervalRef.current);
          countdownIntervalRef.current = null;
        }
      }
    }, 1000);

    reconnectTimeoutRef.current = setTimeout(() => {
      if (currentRoomIdRef.current === roomId && !isManualDisconnectRef.current) {
        connectWebSocketRef.current(roomId);
      }
    }, delay);
  }, [getReconnectDelay]);

  // 连接 WebSocket
  const connectWebSocket = useCallback((roomId: string) => {
    if (!currentUser || !authToken) return;

    // 清理旧连接但保留重连计数
    if (pingIntervalRef.current) {
      clearInterval(pingIntervalRef.current);
      pingIntervalRef.current = null;
    }
    if (reconnectTimeoutRef.current) {
      clearTimeout(reconnectTimeoutRef.current);
      reconnectTimeoutRef.current = null;
    }
    if (pongTimeoutRef.current) {
      clearTimeout(pongTimeoutRef.current);
      pongTimeoutRef.current = null;
    }
    if (countdownIntervalRef.current) {
      clearInterval(countdownIntervalRef.current);
      countdownIntervalRef.current = null;
    }
    if (wsRef.current) {
      closeQuietly(wsRef.current);
      wsRef.current = null;
    }

    currentRoomIdRef.current = roomId;
    closeReasonRef.current = null;
    isManualDisconnectRef.current = false;
    setConnectionStatus('connecting');
    setReconnectCountdown(null);

    const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsUrl = `${protocol}//${window.location.host}/ws/room/${roomId}?userId=${currentUser.id}&username=${encodeURIComponent(currentUser.username)}&token=${authToken}`;

    console.log('正在连接 WebSocket...', reconnectAttemptsRef.current > 0 ? `(重连 #${reconnectAttemptsRef.current})` : '');

    const ws = new WebSocket(wsUrl);
    wsRef.current = ws;

    // 握手完成不等于连上：服务端随后查成员记录、注册进房间，发来 connection_state: connected 时才算连上
    ws.onopen = () => {
      console.log('WebSocket 握手完成，等待服务端注册');
      setDisconnectReason(null);
      setError(null);
      // 重连成功后重置计数器
      reconnectAttemptsRef.current = 0;
      setReconnectAttempt(0);
      lastPongTimeRef.current = Date.now();
      setLastHeartbeat(Date.now());

      // 启动智能心跳 - 每 20 秒发送一次 ping
      pingIntervalRef.current = setInterval(() => {
        if (wsRef.current?.readyState === WebSocket.OPEN) {
          sendWSMessage('ping');

          // 设置 pong 超时检测 - 如果 10 秒内没收到 pong，触发重连
          pongTimeoutRef.current = setTimeout(() => {
            const timeSinceLastPong = Date.now() - lastPongTimeRef.current;
            if (timeSinceLastPong > 30000) { // 30秒没收到 pong
              console.log('心跳超时，连接可能已断开，尝试重连...');
              closeReasonRef.current = 'heartbeat_timeout';
              setDisconnectReason('heartbeat_timeout');
              if (wsRef.current) {
                wsRef.current.close();
              }
            }
          }, 10000);
        }
      }, 20000);
    };

    ws.onmessage = handleWSMessage;

    ws.onclose = (event) => {
      console.log('WebSocket 连接关闭:', event.code, event.reason);
      setIsConnected(false);

      // 清理心跳
      if (pingIntervalRef.current) {
        clearInterval(pingIntervalRef.current);
        pingIntervalRef.current = null;
      }
      if (pongTimeoutRef.current) {
        clearTimeout(pongTimeoutRef.current);
        pongTimeoutRef.current = null;
      }

      // 非正常关闭且仍在当前房间时尝试重连（1000 = 正常关闭, 1001 = 页面离开）；被替换等原因由 attemptReconnect 判断
      if (event.code !== 1000 && event.code !== 1001 && currentRoomIdRef.current === roomId && !isManualDisconnectRef.current) {
        attemptReconnect(roomId, closeReasonRef.current ?? undefined);
      }
    };

    ws.onerror = (err) => {
      console.error('WebSocket 错误:', err);
      // 错误后会触发 onclose，在 onclose 中处理重连
    };
  }, [currentUser, authToken, handleWSMessage, sendWSMessage, attemptReconnect]);
  connectWebSocketRef.current = connectWebSocket;

  // 创建房间
  const createRoom = useCallback(async (name: string): Promise<Room | null> => {
    if (!authToken) {
      setError('请先登录');
      return null;
    }

    setIsLoading(true);
    setError(null);

    try {
      const response = await fetch('/api/rooms', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Authorization': `Bearer ${authToken}`,
        },
        body: JSON.stringify({ name }),
      });

      if (!response.ok) {
        const errorData = await response.text();
        throw new Error(errorData || '创建房间失败');
      }

      const data = await response.json();
      return data.room;
    } catch (err) {
      setError(err instanceof Error ? err.message : '创建房间失败');
      return null;
    } finally {
      setIsLoading(false);
    }
  }, [authToken]);

  // 加入房间
  const joinRoom = useCallback(async (roomId: string): Promise<boolean> => {
    if (!authToken) {
      setError('请先登录');
      return false;
    }

    setIsLoading(true);
    setError(null);

    try {
      const response = await fetch('/api/rooms/join', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Authorization': `Bearer ${authToken}`,
        },
        body: JSON.stringify({ roomId }),
      });

      if (!response.ok) {
        const errorData = await response.text();
        throw new Error(errorData || '加入房间失败');
      }

      const data = await response.json();
      setMyMember(data.member);

      // 获取房间详情
      const roomData = await fetchRoomInfo(roomId);
      if (roomData) {
        setCurrentRoom(roomData);
        setMembers(roomData.members || []);
      }

      const roomPlaylist = await fetchRoomPlaylist(roomId);
      if (roomPlaylist) setPlaylist(roomPlaylist);

      // 连接 WebSocket
      connectWebSocket(roomId);

      return true;
    } catch (err) {
      setError(err instanceof Error ? err.message : '加入房间失败');
      return false;
    } finally {
      setIsLoading(false);
    }
  }, [authToken, connectWebSocket, fetchRoomInfo, fetchRoomPlaylist]);

  // 离开房间（暂时离开，房间仍然存在）
  const leaveRoom = useCallback(async (): Promise<void> => {
    if (!authToken || !currentRoom) return;

    // 标记为手动断开，防止触发重连
    isManualDisconnectRef.current = true;

    try {
      await fetch('/api/rooms/leave', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Authorization': `Bearer ${authToken}`,
        },
        body: JSON.stringify({
          roomId: currentRoom.id,
        }),
      });
    } catch (err) {
      console.error('离开房间失败:', err);
    } finally {
      resetRoom();
    }
  }, [authToken, currentRoom, resetRoom]);

  // 解散房间（仅房主可操作，房间将被关闭）
  const disbandRoom = useCallback(async (): Promise<void> => {
    if (!authToken || !currentRoom) return;

    // 标记为手动断开，防止触发重连
    isManualDisconnectRef.current = true;

    try {
      const response = await fetch('/api/rooms/disband', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Authorization': `Bearer ${authToken}`,
        },
        body: JSON.stringify({
          roomId: currentRoom.id,
        }),
      });

      if (!response.ok) {
        const errorData = await response.text();
        throw new Error(errorData || '解散房间失败');
      }
    } catch (err) {
      console.error('解散房间失败:', err);
      throw err;
    } finally {
      resetRoom();
    }
  }, [authToken, currentRoom, resetRoom]);

  // 把我在房间里的模式告诉服务端（只走 HTTP：失败时调用方能撤销），服务端确认后才更新 myMember；
  // 播放器的切换由 useListenSync 的 switchMode 负责
  const postMode = useCallback(async (mode: 'chat' | 'listen'): Promise<boolean> => {
    if (!authToken || !currentRoom) return false;

    try {
      const response = await fetch('/api/rooms/mode', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Authorization': `Bearer ${authToken}`,
        },
        body: JSON.stringify({ roomId: currentRoom.id, mode }),
      });
      if (!response.ok) {
        console.error('切换模式失败:', response.status);
        return false;
      }
      setMyMember(prev => prev ? { ...prev, mode } : null);
      return true;
    } catch (err) {
      console.error('切换模式失败:', err);
      return false;
    }
  }, [authToken, currentRoom]);

  // 歌单操作
  const addSong = useCallback((song: Omit<RoomPlaylistItem, 'position' | 'addedBy' | 'addedAt'>) => {
    sendWSMessage('song_add', song);
  }, [sendWSMessage]);

  // 删歌与拖拽排序都带上这首歌的 songId：发出时看到的歌单若已被别人改过、这个位置上已是另一首，服务端不动
  const removeSong = useCallback((item: RoomPlaylistItem) => {
    sendWSMessage('song_del', { position: item.position, songId: item.songId });
  }, [sendWSMessage]);

  // 歌单拖拽排序：先在本地调整，服务端随后发来写入后的歌单
  const reorderPlaylist = useCallback((fromIndex: number, toIndex: number) => {
    const moved = playlist[fromIndex];
    if (fromIndex === toIndex || !moved) return;

    // 先在本地更新 UI
    setPlaylist(prev => {
      const newList = [...prev];
      const [removed] = newList.splice(fromIndex, 1);
      newList.splice(toIndex, 0, removed);
      // 更新 position 字段
      return newList.map((item, index) => ({ ...item, position: index }));
    });

    sendWSMessage('playlist_reorder', { fromIndex, toIndex, songId: moved.songId });
  }, [playlist, sendWSMessage]);

  // HTTP API 添加歌曲到指定房间（不需要 WebSocket 连接）
  const addSongToRoom = useCallback(async (roomId: string, song: AddSongToRoomParams): Promise<boolean> => {
    if (!authToken) {
      console.error('[RoomContext] addSongToRoom: 未登录');
      return false;
    }

    try {
      const response = await fetch(`/api/rooms/${roomId}/playlist`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Authorization': `Bearer ${authToken}`,
        },
        body: JSON.stringify(song),
      });

      if (!response.ok) {
        const errorText = await response.text();
        console.error('[RoomContext] addSongToRoom 失败:', response.status, errorText);
        return false;
      }

      await response.json();
      return true;
    } catch (err) {
      console.error('[RoomContext] addSongToRoom 异常:', err);
      return false;
    }
  }, [authToken]);

  // 聊天
  const sendMessage = useCallback((content: string) => {
    sendWSMessage('chat', { content });
  }, [sendWSMessage]);

  // 权限管理
  const transferOwner = useCallback((targetUserId: number) => {
    sendWSMessage('transfer_owner', { targetUserId });
  }, [sendWSMessage]);

  const grantControl = useCallback((targetUserId: number, canControl: boolean) => {
    sendWSMessage('grant_control', { targetUserId, canControl });
  }, [sendWSMessage]);

  // 房主同步上报
  const reportMasterPlayback = useCallback((data: Omit<MasterSyncData, 'serverTime' | 'masterId' | 'masterName'>) => {
    sendWSMessage('master_report', data);
  }, [sendWSMessage]);

  // 请求房主播放状态
  const requestMasterPlayback = useCallback(() => {
    sendWSMessage('master_request');
  }, [sendWSMessage]);

  // 切歌同步（有权限用户切歌后发送）
  const sendSongChange = useCallback((data: Omit<SongChangeData, 'changedBy' | 'changedByName' | 'timestamp'>) => {
    sendWSMessage('song_change', data);
  }, [sendWSMessage]);

  // 计算是否是房主（不在房间里时不是：未登录时 currentRoom?.ownerId 与 currentUser?.id 都是 undefined）
  const isOwner = !!currentRoom && currentRoom.ownerId === currentUser?.id;

  // 一起听的同步挂在这里而不是房间页：听歌模式跨页面保留，同步也要跨页面进行
  const { isSyncing, switchMode } = useListenSync({ currentRoom, myMember, isConnected, isOwner, postMode, reportMasterPlayback });

  // 房间、歌单、我的模式或权限变化时通知 PlayerContext（不在房间页时也要按房间歌单切歌）；
  // 不在房间时同样派发，PlayerContext 据此退出听歌模式
  useEffect(() => {
    const detail: RoomPlaylistUpdate = currentRoom
      ? { playlist, isOwner, isListenMode: myMember?.mode === 'listen', canControl: myMember?.canControl || false }
      : { playlist: [], isOwner: false, isListenMode: false, canControl: false };
    window.dispatchEvent(new CustomEvent('room-playlist-update', { detail }));
  }, [currentRoom, playlist, isOwner, myMember?.mode, myMember?.canControl]);

  // 监听 PlayerContext 派发的切歌事件，发送 WebSocket 消息给其他用户同步
  useEffect(() => {
    const handlePlayerSongChange = (event: CustomEvent<{
      songId: string;
      songName: string;
      artist: string;
      cover: string;
      duration: number;
      hlsUrl: string;
      position: number;
      isPlaying: boolean;
    }>) => {
      // 发送 WebSocket 切歌同步消息
      sendSongChange(event.detail);
    };

    window.addEventListener('player-song-change', handlePlayerSongChange as EventListener);
    return () => {
      window.removeEventListener('player-song-change', handlePlayerSongChange as EventListener);
    };
  }, [sendSongChange]);

  // 组件卸载时清理
  useEffect(() => {
    return () => {
      cleanup();
    };
  }, [cleanup]);

  // 网络状态监听 - 网络恢复时自动重连
  useEffect(() => {
    const handleOnline = () => {
      console.log('网络已恢复');
      if (currentRoomIdRef.current && !isConnected && !isManualDisconnectRef.current) {
        setError('网络已恢复，正在重连...');
        // 重置重连计数，给予新的机会
        reconnectAttemptsRef.current = 0;
        setReconnectAttempt(0);
        connectWebSocket(currentRoomIdRef.current);
      }
    };

    const handleOffline = () => {
      console.log('网络已断开');
      setError('网络已断开，等待恢复...');
    };

    window.addEventListener('online', handleOnline);
    window.addEventListener('offline', handleOffline);

    return () => {
      window.removeEventListener('online', handleOnline);
      window.removeEventListener('offline', handleOffline);
    };
  }, [isConnected, connectWebSocket]);

  // 页面可见性变化监听 - 页面重新可见时检查连接状态
  useEffect(() => {
    const handleVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        console.log('页面重新可见，检查 WebSocket 连接状态');

        // 检查是否需要重连
        if (currentRoomIdRef.current && !isManualDisconnectRef.current) {
          const ws = wsRef.current;

          // 检查 WebSocket 是否已断开或处于关闭状态
          if (!ws || ws.readyState === WebSocket.CLOSED || ws.readyState === WebSocket.CLOSING) {
            console.log('WebSocket 连接已断开，尝试重连...');
            setError('检测到连接断开，正在重连...');
            reconnectAttemptsRef.current = 0;
            setReconnectAttempt(0);
            connectWebSocket(currentRoomIdRef.current);
          } else if (ws.readyState === WebSocket.OPEN) {
            // 连接正常，发送一次心跳确认
            sendWSMessage('ping');
          }
        }
      }
    };

    document.addEventListener('visibilitychange', handleVisibilityChange);

    return () => {
      document.removeEventListener('visibilitychange', handleVisibilityChange);
    };
  }, [connectWebSocket, sendWSMessage]);

  const value: RoomContextType = {
    currentRoom,
    members,
    playlist,
    myMember,
    isConnected,
    isLoading,
    error,
    reconnectAttempt,
    isOwner,
    isSyncing,
    // 新增：详细的连接状态
    connectionStatus,
    disconnectReason,
    lastHeartbeat,
    serverTimeDiff,
    reconnectCountdown,
    // 操作方法
    createRoom,
    joinRoom,
    leaveRoom,
    disbandRoom,
    switchMode,
    addSong,
    addSongToRoom,
    removeSong,
    reorderPlaylist,
    sendMessage,
    transferOwner,
    grantControl,
    reportMasterPlayback,
    requestMasterPlayback,
    sendSongChange,
  };

  return (
    <RoomContext.Provider value={value}>
      {children}
    </RoomContext.Provider>
  );
};

export const useRoom = (): RoomContextType => {
  const context = useContext(RoomContext);
  if (!context) {
    throw new Error('useRoom must be used within a RoomProvider');
  }
  return context;
};
