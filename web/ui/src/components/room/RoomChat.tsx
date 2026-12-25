import React, { useState, useRef, useEffect, useCallback } from 'react';
import { useRoom } from '../../contexts/RoomContext';
import { useAuth } from '../../contexts/AuthContext';
import { usePlayer } from '../../contexts/PlayerContext';
import { useToast } from '../../contexts/ToastContext';
import { Send, User, Music2, PlayCircle, Plus } from 'lucide-react';
import { formatDuration } from '../../utils/duration';
import { MAX_CHAT_MESSAGE_LENGTH } from '../../utils/socket';
import { SongCardData, songCardToTrack } from '../common/SongCard';
import { usePendingKeys } from '../../hooks/usePendingKeys';

// 服务端写入的消息类型只有 text 与 song_search（model.RoomMsgTypeText / RoomMsgTypeSongSearch）
interface ChatMessage {
  id: number;
  userId: number;
  username: string;
  content: string;
  timestamp: number;
  type: 'chat' | 'song_search';
  songs?: SongCardData[];
}

// 历史消息接口里的一条（服务端 model.RoomMessageWithUser）
interface HistoryMessage {
  id: number;
  userId: number;
  username: string;
  content: string;
  createdAt: string;
  messageType: string;
  songs?: SongCardData[];
}

const fromHistory = (msg: HistoryMessage): ChatMessage => ({
  id: msg.id,
  userId: msg.userId,
  username: msg.username || '未知用户',
  content: msg.content,
  timestamp: new Date(msg.createdAt).getTime(),
  type: msg.messageType === 'song_search' ? 'song_search' : 'chat',
  songs: msg.songs,
});

// mergeChat 把取回的聊天记录并进已显示的列表：按 id 去重（同一条以记录里的为准），按 id 排序（服务端的 id 随写入递增，
// 广播与记录里的相同）。记录之外的不丢：比这 50 条更早的、记录查完之后才广播来的都留着。
// 旧版后端的广播没有 id（RoomContext 给的是负数），排在最后、保持收到的先后
function mergeChat(shown: ChatMessage[], history: ChatMessage[]): ChatMessage[] {
  const byId = new Map<number, ChatMessage>();
  for (const message of [...shown, ...history]) byId.set(message.id, message);
  const all = [...byId.values()];
  const stored = all.filter((m) => m.id > 0).sort((a, b) => a.id - b.id);
  return [...stored, ...all.filter((m) => m.id <= 0)];
}

const RoomChat: React.FC = () => {
  const { currentUser, authToken } = useAuth();
  const { sendMessage, isConnected, currentRoom, addSongToRoom } = useRoom();
  // 正在加进房间的搜歌卡片（按歌曲 id）：请求期间“+”禁用，双击不会加两份（房间歌单不查重，见 T-ROOM-D3）
  const adding = usePendingKeys<string>();
  const { playTrack } = usePlayer();
  const { addToast } = useToast();
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [inputValue, setInputValue] = useState('');
  const messagesEndRef = useRef<HTMLDivElement>(null);

  // 滚动到底部
  const scrollToBottom = useCallback(() => {
    messagesEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  }, []);

  useEffect(() => {
    scrollToBottom();
  }, [messages, scrollToBottom]);

  // 换了房间：清空列表
  useEffect(() => {
    setMessages([]);
  }, [currentRoom?.id]);

  // 服务端把这条连接注册进房间之后（进房、每次断线重连）取最近 50 条聊天记录，并进列表（mergeChat）。
  // 连上之后的发言都会广播过来，连上之前的在记录里：断线期间别人说的话重连后补上。原来只在进房时取一次，
  // 断线期间的消息要离开房间再回来才看得到；更早用记录直接替换整个列表，记录回来之前收到的广播会消失
  useEffect(() => {
    const roomId = currentRoom?.id;
    if (!roomId || !authToken || !isConnected) return;
    let stale = false;
    (async () => {
      try {
        const response = await fetch(`/api/rooms/${roomId}/messages?limit=50`);
        if (!response.ok) return;
        const historyMessages = await response.json();
        if (stale || !Array.isArray(historyMessages)) return;
        const history: ChatMessage[] = historyMessages.map(fromHistory);
        setMessages((shown) => mergeChat(shown, history));
      } catch (err) {
        console.error('加载历史消息失败:', err);
      }
    })();
    return () => {
      stale = true;
    };
  }, [currentRoom?.id, authToken, isConnected]);

  // 监听 WebSocket 消息（通过全局事件）。自己发的也以服务端广播回来的为准：服务端把聊天广播给房间里所有人，含发送者。
  // 原来先在本地显示、再滤掉自己的广播：以 / 开头的消息不在本地显示（服务端只把 /netease 当命令），自己永远看不到；
  // 同一账号在另一个标签页发的也被滤掉
  useEffect(() => {
    const handleRoomMessage = (event: CustomEvent<ChatMessage>) => {
      const message = event.detail;
      // 广播晚于取回的记录到达时，记录里已经有它：按 id 去重
      setMessages((prev) => (prev.some((m) => m.id === message.id) ? prev : [...prev, message]));
    };

    window.addEventListener('room-chat-message', handleRoomMessage as EventListener);
    return () => {
      window.removeEventListener('room-chat-message', handleRoomMessage as EventListener);
    };
  }, []);

  // 我的一条聊天没发出去（服务端存不下，没有广播）：原文放回输入框；输入框里已经有字（正在打的下一条、
  // 或者上一条没发出去的）时接在后面，不覆盖也不丢
  useEffect(() => {
    const restoreDraft = (event: CustomEvent<string>) => {
      setInputValue((current) => (current.trim() ? `${current}\n${event.detail}` : event.detail));
    };
    window.addEventListener('room-chat-draft', restoreDraft as EventListener);
    return () => window.removeEventListener('room-chat-draft', restoreDraft as EventListener);
  }, []);

  // 发送消息
  const handleSend = async () => {
    if (!inputValue.trim() || !isConnected) return;

    const content = inputValue.trim();
    setInputValue('');
    // 包括 /netease 命令：消息与搜歌结果都由服务端广播回来
    sendMessage(content);
  };

  // 播放歌曲：等播放结果再提示成功；放不了时 playTrack 自己提示失败
  const handlePlay = async (song: SongCardData) => {
    addToast({ type: 'info', message: `正在准备播放: ${song.name}`, duration: 2000 });
    if (await playTrack(songCardToTrack(song))) {
      addToast({ type: 'success', message: `开始播放: ${song.name}`, duration: 2000 });
    }
  };

  // 添加到房间歌单（服务端随后把新歌单发给所有人），不影响个人播放列表；按服务端的结果提示
  const handleAddToRoom = async (song: SongCardData) => {
    if (!currentRoom) return;
    const roomId = currentRoom.id;
    const added = await adding.run(song.id, () => addSongToRoom(roomId, songCardToTrack(song)));
    if (added === undefined) return; // 这首正在加
    addToast(added
      ? { type: 'success', message: `已添加《${song.name}》到房间歌单`, duration: 2000 }
      : { type: 'error', message: `添加《${song.name}》失败，请重试`, duration: 3000 });
  };

  // 处理回车发送
  const handleKeyPress = (e: React.KeyboardEvent) => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      handleSend();
    }
  };

  // 格式化时间
  const formatTime = (timestamp: number) => {
    const date = new Date(timestamp);
    return date.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
  };

  // 渲染歌曲卡片
  const renderSongCard = (song: SongCardData) => (
    <div key={song.id} className="mt-2 p-2 bg-cyber-bg/50 rounded-lg border border-cyber-secondary/30">
      <div className="flex items-center gap-2">
        {/* 封面 */}
        <div className="w-10 h-10 sm:w-12 sm:h-12 flex-shrink-0 rounded-lg overflow-hidden bg-cyber-bg">
          {song.coverUrl ? (
            <img
              loading="lazy"
              src={song.coverUrl}
              alt={song.name}
              className="w-full h-full object-cover"
            />
          ) : (
            <div className="w-full h-full flex items-center justify-center">
              <Music2 className="h-5 w-5 sm:h-6 sm:w-6 text-cyber-primary" />
            </div>
          )}
        </div>

        {/* 歌曲信息 */}
        <div className="flex-1 min-w-0">
          <h4 className="font-bold text-cyber-text truncate text-xs">{song.name}</h4>
          <p className="text-xs text-cyber-primary truncate">
            {song.artists.join(', ')}
          </p>
          <div className="flex items-center gap-2">
            <p className="text-xs text-cyber-secondary/70 truncate hidden sm:block">{song.album}</p>
            {song.duration > 0 && (
              <span className="text-xs text-cyber-secondary/70">{formatDuration(song.duration / 1000)}</span>
            )}
          </div>
        </div>

        {/* 操作按钮 */}
        <div className="flex flex-row sm:flex-col gap-1 flex-shrink-0">
          <button
            onClick={() => handlePlay(song)}
            className="p-1.5 rounded-full bg-cyber-primary hover:bg-cyber-hover-primary transition-all"
            title="播放"
          >
            <PlayCircle className="h-3 w-3 text-cyber-bg" />
          </button>
          <button
            onClick={() => handleAddToRoom(song)}
            disabled={adding.isPending(song.id)}
            className="p-1.5 rounded-full bg-cyber-primary/20 hover:bg-cyber-primary/40 transition-all disabled:opacity-50 disabled:cursor-wait"
            title="添加到房间歌单"
          >
            <Plus className="h-3 w-3 text-cyber-primary" />
          </button>
        </div>
      </div>
    </div>
  );

  return (
    <div className="flex flex-col h-full">
      {/* 消息列表 */}
      <div className="flex-1 overflow-y-auto p-3 sm:p-4 space-y-3">
        {messages.length === 0 && (
          <div className="flex flex-col items-center justify-center h-full text-cyber-secondary/50">
            <User className="w-12 h-12 mb-2" />
            <p className="text-sm">还没有消息，发一条吧～</p>
            <p className="text-xs mt-1">输入 /netease 歌曲名 搜索音乐</p>
          </div>
        )}

        {messages.map((msg) => {
          const isMe = msg.userId === currentUser?.id;
          const hasSongs = msg.type === 'song_search' && msg.songs && msg.songs.length > 0;

          return (
            <div
              key={msg.id}
              className={`flex ${isMe ? 'flex-row-reverse' : 'flex-row'} items-start gap-2 group`}
            >
              {/* 头像 */}
              <div
                className={`w-8 h-8 rounded-full flex items-center justify-center flex-shrink-0 ${
                  isMe
                    ? 'bg-cyber-primary'
                    : 'bg-cyber-secondary/20'
                }`}
              >
                <span className={`text-xs font-semibold ${isMe ? 'text-white' : 'text-cyber-secondary'}`}>
                  {isMe
                    ? (currentUser?.username?.charAt(0).toUpperCase() || 'U')
                    : (msg.username?.charAt(0)?.toUpperCase() || '?')
                  }
                </span>
              </div>

              {/* 消息气泡 */}
              <div className={`flex flex-col ${isMe ? 'items-end' : 'items-start'} max-w-[90%] sm:max-w-[85%]`}>
                {/* 用户名 */}
                {!isMe && msg.username && (
                  <span className="text-xs text-cyber-secondary/60 mb-1 ml-1">{msg.username}</span>
                )}

                {/* 气泡主体 - Telegram 风格纯色 */}
                <div
                  className={`relative px-3 py-2 ${
                    isMe
                      ? 'bg-cyber-primary text-white rounded-2xl rounded-tr-sm'
                      : 'bg-cyber-bg-darker/80 text-cyber-text rounded-2xl rounded-tl-sm'
                  }`}
                >
                  <p className="text-sm whitespace-pre-wrap break-words leading-relaxed">{msg.content}</p>

                  {/* 歌曲卡片 */}
                  {hasSongs && msg.songs && msg.songs.map(song => renderSongCard(song))}
                </div>

                {/* 时间戳 */}
                <span
                  className={`text-[10px] mt-1 opacity-0 group-hover:opacity-100 transition-opacity ${
                    isMe ? 'text-cyber-secondary/50 mr-1' : 'text-cyber-secondary/50 ml-1'
                  }`}
                >
                  {formatTime(msg.timestamp)}
                </span>
              </div>
            </div>
          );
        })}

        <div ref={messagesEndRef} />
      </div>

      {/* 输入区域 - 更紧凑的设计 */}
      <div className="px-2 sm:px-3 py-2 bg-cyber-bg-darker/80 backdrop-blur-md border-t border-cyber-secondary/10">
        <div className="flex items-center gap-2">
          <div className="flex-1 flex items-center bg-cyber-bg/60 rounded-full border border-cyber-secondary/15 focus-within:border-cyber-primary/50 transition-colors">
            <textarea
              value={inputValue}
              onChange={(e) => setInputValue(e.target.value)}
              onKeyPress={handleKeyPress}
              placeholder="发送消息..."
              maxLength={MAX_CHAT_MESSAGE_LENGTH}
              className="flex-1 px-3 sm:px-4 py-1.5 text-sm bg-transparent text-cyber-text placeholder:text-cyber-secondary/40 focus:outline-none resize-none"
              rows={1}
              disabled={!isConnected}
            />
            <button
              onClick={handleSend}
              disabled={!inputValue.trim() || !isConnected}
              className="p-2 mr-1 text-cyber-primary hover:bg-cyber-primary/10 disabled:opacity-40 disabled:cursor-not-allowed transition-all rounded-full"
            >
              <Send className="w-4 h-4" />
            </button>
          </div>
        </div>

        {!isConnected && (
          <p className="text-[10px] text-red-400/80 mt-1 text-center">连接已断开，正在重连...</p>
        )}
      </div>
    </div>
  );
};

export default RoomChat;
