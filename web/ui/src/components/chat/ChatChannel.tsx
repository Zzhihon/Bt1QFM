import React, { useState, useRef, useEffect, useCallback } from 'react';
import { useAuth } from '../../contexts/AuthContext';
import { useToast } from '../../contexts/ToastContext';
import { Bot, User, Send, Trash2, Loader2, MessageSquare, RefreshCw } from 'lucide-react';
import SongCard, { SongCardData } from '../common/SongCard';
import { MAX_CHAT_MESSAGE_LENGTH, closeQuietly, wsUrl } from '../../utils/socket';

interface ChatMessage {
  id: number;
  sessionId: number;
  role: 'user' | 'assistant' | 'system';
  content: string;
  createdAt: string;
  songs?: SongCardData[]; // AI 推荐的歌曲
}

interface WebSocketMessage {
  type: 'start' | 'content' | 'end' | 'error' | 'slow' | 'timeout' | 'songs';
  content: string;
  songs?: SongCardData[];
}

interface ChatChannelProps {
  className?: string;
}

// 聊天记录回来之前不能发送；等这么久还没回来就当没有记录，放开输入框
const HISTORY_TIMEOUT_MS = 5000;

// 取这个账号的聊天记录；取不到或超时时返回空列表，不影响继续聊
async function fetchChatHistory(): Promise<ChatMessage[]> {
  try {
    const response = await fetch('/api/chat/history', { signal: AbortSignal.timeout(HISTORY_TIMEOUT_MS) });
    if (!response.ok) return [];
    const data = await response.json();
    return data.messages ?? [];
  } catch (error) {
    console.error('Failed to load chat history:', error);
    return [];
  }
}

const ChatChannel: React.FC<ChatChannelProps> = ({ className = '' }) => {
  const { authToken } = useAuth();
  const { addToast } = useToast();

  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [inputValue, setInputValue] = useState('');
  const [isLoading, setIsLoading] = useState(false);
  const [isConnected, setIsConnected] = useState(false);
  const [historyLoaded, setHistoryLoaded] = useState(false);
  const [streamingContent, setStreamingContent] = useState(''); // 这条回复已经收到的正文；收到第一段之前一直显示等待提示
  const [slowHint, setSlowHint] = useState('');      // 慢响应提示
  const [showRetry, setShowRetry] = useState(false); // 显示重试按钮
  // 待附加到这条回复的歌曲卡片：只在 end 时读一次、不参与渲染，与 streamingContentRef 一样放在 ref 里。
  // 原来是一个没人读的 state，在它的更新函数里调用 setMessages：StrictMode 会调用两次更新函数，开发时每条回复出现两遍
  const pendingSongsRef = useRef<SongCardData[]>([]);

  const wsRef = useRef<WebSocket | null>(null);
  const messagesEndRef = useRef<HTMLDivElement>(null);
  const reconnectTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const isConnectingRef = useRef(false); // 防止重复连接

  // 滚动到底部
  const scrollToBottom = useCallback(() => {
    messagesEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  }, []);

  useEffect(() => {
    scrollToBottom();
  }, [messages, streamingContent, scrollToBottom]);

  // 用 ref 保存累积的流式内容，避免闭包问题
  const streamingContentRef = useRef('');
  // 是否在等一条回复：从发出消息到 end、error 或连接断开。onclose 在 connectWebSocket 的闭包里，读不到最新的 isLoading
  const awaitingReplyRef = useRef(false);

  // 这条回复结束（收完、出错或连接断开）：清掉流式内容与提示，输入框恢复可用
  const finishReply = useCallback(() => {
    awaitingReplyRef.current = false;
    streamingContentRef.current = '';
    pendingSongsRef.current = [];
    setStreamingContent('');
    setIsLoading(false);
    setSlowHint('');
    setShowRetry(false);
  }, []);

  // 连接WebSocket
  const connectWebSocket = useCallback(() => {
    // 防止重复连接
    if (!authToken) return;
    if (wsRef.current?.readyState === WebSocket.OPEN) return;
    if (wsRef.current?.readyState === WebSocket.CONNECTING) return;
    if (isConnectingRef.current) return;

    isConnectingRef.current = true;
    const ws = new WebSocket(wsUrl(`/ws/chat?token=${authToken}`));
    wsRef.current = ws;

    // 连上不弹提示：输入框旁的圆点已经显示连接状态，原来每次进页面、每次重连都弹一次“已连接到聊天助手”
    ws.onopen = () => {
      console.log('WebSocket connected');
      isConnectingRef.current = false;
      setIsConnected(true);
    };

    ws.onmessage = (event) => {
      try {
        const msg: WebSocketMessage = JSON.parse(event.data);

        switch (msg.type) {
          case 'start':
            setStreamingContent('');
            streamingContentRef.current = '';
            setSlowHint('');      // 清除慢响应提示
            setShowRetry(false);  // 隐藏重试按钮
            pendingSongsRef.current = [];
            break;
          case 'content':
            setSlowHint('');      // 收到内容后清除慢响应提示
            setShowRetry(false);  // 隐藏重试按钮
            streamingContentRef.current += msg.content;
            setStreamingContent(streamingContentRef.current);
            break;
          case 'songs':
            // 收到歌曲卡片，暂存等待 end 消息
            if (msg.songs && msg.songs.length > 0) {
              pendingSongsRef.current = msg.songs;
            }
            break;
          case 'end':
            // 将流式内容添加到消息列表（包含歌曲）
            const finalContent = streamingContentRef.current + (msg.content || '');
            const songs = pendingSongsRef.current;
            setMessages(prev => [...prev, {
              id: Date.now(),
              sessionId: 0,
              role: 'assistant',
              content: finalContent,
              createdAt: new Date().toISOString(),
              songs: songs.length > 0 ? songs : undefined,
            }]);
            finishReply();
            break;
          case 'slow':
            // 软超时：显示提示但继续等待
            setSlowHint(msg.content || 'AI正在思考中，请稍候...');
            break;
          case 'timeout':
            // 硬超时：显示重试按钮
            setSlowHint(msg.content || '响应时间较长');
            setShowRetry(true);
            break;
          case 'error':
            addToast({
              type: 'error',
              message: msg.content || '发生错误',
              duration: 4000,
            });
            finishReply();
            break;
        }
      } catch (error) {
        console.error('Failed to parse WebSocket message:', error);
      }
    };

    ws.onclose = () => {
      console.log('WebSocket disconnected');
      isConnectingRef.current = false;
      setIsConnected(false);
      wsRef.current = null;
      // 回复途中断线：剩下的回复不会经重连后的新连接发来，不收尾的话输入框一直禁用。
      // 服务端写失败也不停止生成，照样把这条回完、存进聊天记录：不提示“重新发送”，否则记录里会多一份
      if (awaitingReplyRef.current) {
        finishReply();
        addToast({ type: 'warning', message: '与聊天助手的连接断开，这条回复没有收完；完整的回复会存进聊天记录，重新打开聊天助手即可看到', duration: 5000 });
      }

      // 尝试重连，只有在有 authToken 且不在连接中时才重连
      if (authToken && !isConnectingRef.current) {
        reconnectTimeoutRef.current = setTimeout(() => {
          console.log('Attempting to reconnect...');
          connectWebSocket();
        }, 3000);
      }
    };

    ws.onerror = (error) => {
      console.error('WebSocket error:', error);
      isConnectingRef.current = false;
      setIsConnected(false);
    };
  }, [authToken, addToast, finishReply]);

  // 初始化：authToken 变化时换成这个账号的聊天记录并重连。
  // 记录回来之前不能发送：原来先发的消息会被晚到的记录冲掉；放到记录后面又可能显示两份
  // （服务端处理记录请求慢时，查出的记录里已经有这句和它的回复）。
  // 记录排在已收到的消息之前，不直接替换：记录回来之前用户发不出消息，列表里没有他的消息，不会重复；
  // 替换则会丢掉这期间经 WebSocket 收到的消息。过期的响应（StrictMode 下第一次的 effect、换账号前的请求）不用
  useEffect(() => {
    let stale = false;
    setMessages([]);
    setHistoryLoaded(false);
    if (authToken) {
      fetchChatHistory().then(history => {
        if (stale) return;
        setMessages(received => [...history, ...received]);
        setHistoryLoaded(true);
      });
      connectWebSocket();
    }

    return () => {
      stale = true;
      if (reconnectTimeoutRef.current) {
        clearTimeout(reconnectTimeoutRef.current);
      }
      // 先摘掉回调再关：close() 触发的 onclose 晚于这里执行，否则它会在卸载后按旧令牌重新连上
      if (wsRef.current) {
        closeQuietly(wsRef.current);
        wsRef.current = null;
      }
      isConnectingRef.current = false;
    };
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [authToken]);

  // 发送消息
  const handleSendMessage = useCallback(async () => {
    if (!inputValue.trim() || isLoading || !historyLoaded) return;
    // 没连上（断线后等重连的 3 秒里 wsRef 为空，或正在连接）：提示并留着输入，不把发不出去的消息加进列表。
    // 原来 wsRef 为空时点发送什么也不发生；正在连接时先加进列表、清空输入框，才提示连接已断开
    const ws = wsRef.current;
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      addToast({ type: 'error', message: '还没连上聊天助手，请稍后再发', duration: 3000 });
      return;
    }

    const content = inputValue.trim();
    setInputValue('');
    setIsLoading(true);
    awaitingReplyRef.current = true;
    setSlowHint('');
    setShowRetry(false);

    // 添加用户消息到列表
    const userMessage: ChatMessage = {
      id: Date.now(),
      sessionId: 0,
      role: 'user',
      content,
      createdAt: new Date().toISOString(),
    };
    setMessages(prev => [...prev, userMessage]);
    ws.send(JSON.stringify({ content }));
  }, [inputValue, isLoading, historyLoaded, addToast]);

  // 重试：服务端取消还没回完的那次，重新回答刚才那条消息（不再存一份）；那次已经回完时什么也不做
  const handleRetry = useCallback(() => {
    if (!wsRef.current || wsRef.current.readyState !== WebSocket.OPEN) {
      addToast({
        type: 'error',
        message: '无法重试，请重新发送消息',
        duration: 3000,
      });
      return;
    }

    // 只清掉这次等待的提示，不改等待状态：重试按钮只在等回复时显示；若原来那次恰好刚回完，服务端什么也不做，
    // 这里再置成等待的话输入框就一直禁用
    setSlowHint('');
    setShowRetry(false);
    setStreamingContent('');
    streamingContentRef.current = '';

    wsRef.current.send(JSON.stringify({ retry: true }));
  }, [addToast]);

  // 清除聊天历史
  const handleClearHistory = async () => {
    if (!authToken) return;

    try {
      const response = await fetch('/api/chat/clear', {
        method: 'DELETE',
      });

      if (!response.ok) throw new Error(`HTTP error ${response.status}`);
      setMessages([]);
      addToast({
        type: 'success',
        message: '聊天记录已清除',
        duration: 2000,
      });
    } catch (error) {
      console.error('Failed to clear chat history:', error);
      addToast({
        type: 'error',
        message: '清除失败',
        duration: 3000,
      });
    }
  };

  // 处理回车发送
  const handleKeyPress = (e: React.KeyboardEvent) => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      handleSendMessage();
    }
  };

  // 格式化时间
  const formatTime = (dateStr: string) => {
    const date = new Date(dateStr);
    return date.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
  };

  return (
    <div className={`flex flex-col h-full ${className}`}>
      {/* 消息显示区域 */}
      <div className="flex-1 relative bg-cyber-bg">
        <div className="absolute inset-0 overflow-y-auto messages-scroll-area">
          <div className="p-2 md:p-4 space-y-3 md:space-y-4">
            {/* 欢迎消息 */}
            {messages.length === 0 && (
              <div className="flex justify-center items-center h-full min-h-[200px]">
                <div className="text-center p-6 rounded-2xl bg-cyber-bg-darker/30 border border-cyber-secondary/20">
                  <MessageSquare className="w-12 h-12 text-cyber-primary mx-auto mb-4" />
                  <h3 className="text-lg font-semibold text-cyber-text mb-2">你好！我是小Q 🎵</h3>
                  <p className="text-sm text-cyber-secondary/70 max-w-md">
                    我是1QFM的AI音乐助手，可以和你聊聊音乐、推荐歌曲、分享音乐故事。
                    <br />
                    有什么想聊的吗？
                  </p>
                </div>
              </div>
            )}

            {/* 消息列表 */}
            {messages.map((message) => (
              <div
                key={message.id}
                className={`flex ${message.role === 'user' ? 'justify-end' : 'justify-start'} items-start space-x-2 md:space-x-3 animate-fade-in`}
              >
                {message.role === 'assistant' && (
                  <div className="w-8 h-8 md:w-10 md:h-10 rounded-full bg-cyber-primary/20 flex items-center justify-center flex-shrink-0">
                    <Bot className="w-4 h-4 md:w-6 md:h-6 text-cyber-primary" />
                  </div>
                )}

                <div
                  className={`max-w-[90%] md:max-w-[80%] rounded-2xl p-3 md:p-4 shadow-lg ${
                    message.role === 'user'
                      ? 'bg-cyber-primary text-cyber-bg'
                      : 'bg-cyber-bg-darker/50 backdrop-blur-sm text-cyber-text border border-cyber-secondary/20'
                  }`}
                >
                  <p className="text-xs md:text-sm whitespace-pre-wrap">{message.content}</p>
                  {/* 歌曲卡片 */}
                  {message.songs && message.songs.length > 0 && (
                    <div className="mt-3 space-y-2">
                      {message.songs.map((song) => (
                        <SongCard key={song.id} song={song} />
                      ))}
                    </div>
                  )}
                  <span className="text-xs opacity-50 mt-1 md:mt-2 block">
                    {formatTime(message.createdAt)}
                  </span>
                </div>

                {message.role === 'user' && (
                  <div className="w-8 h-8 md:w-10 md:h-10 rounded-full bg-cyber-secondary/20 flex items-center justify-center flex-shrink-0">
                    <User className="w-4 h-4 md:w-6 md:h-6 text-cyber-secondary" />
                  </div>
                )}
              </div>
            ))}

            {/* 流式输出显示 */}
            {streamingContent && (
              <div className="flex justify-start items-start space-x-2 md:space-x-3 animate-fade-in">
                <div className="w-8 h-8 md:w-10 md:h-10 rounded-full bg-cyber-primary/20 flex items-center justify-center flex-shrink-0">
                  <Bot className="w-4 h-4 md:w-6 md:h-6 text-cyber-primary" />
                </div>
                <div className="max-w-[90%] md:max-w-[80%] rounded-2xl p-3 md:p-4 shadow-lg bg-cyber-bg-darker/50 backdrop-blur-sm text-cyber-text border border-cyber-secondary/20">
                  <p className="text-xs md:text-sm whitespace-pre-wrap">{streamingContent}</p>
                  <span className="inline-block w-2 h-4 bg-cyber-primary animate-pulse ml-1" />
                </div>
              </div>
            )}

            {/* 等第一段回复：慢响应提示与重试按钮在这里。服务端开始回复时先发 start，原来按 start 藏起来，提示与重试从来显示不出 */}
            {isLoading && !streamingContent && (
              <div className="flex justify-start items-start space-x-2 md:space-x-3">
                <div className="w-8 h-8 md:w-10 md:h-10 rounded-full bg-cyber-primary/20 flex items-center justify-center flex-shrink-0">
                  <Bot className="w-4 h-4 md:w-6 md:h-6 text-cyber-primary" />
                </div>
                <div className="rounded-2xl p-3 md:p-4 bg-cyber-bg-darker/50 backdrop-blur-sm border border-cyber-secondary/20">
                  <div className="flex items-center space-x-2">
                    <Loader2 className="w-5 h-5 text-cyber-primary animate-spin" />
                    {slowHint && (
                      <span className="text-xs text-cyber-secondary/70">{slowHint}</span>
                    )}
                  </div>
                  {showRetry && (
                    <button
                      onClick={handleRetry}
                      className="mt-2 flex items-center space-x-1 px-3 py-1.5 text-xs bg-cyber-primary/20 hover:bg-cyber-primary/30 text-cyber-primary rounded-md transition-colors"
                    >
                      <RefreshCw className="w-3 h-3" />
                      <span>重试</span>
                    </button>
                  )}
                </div>
              </div>
            )}

            <div ref={messagesEndRef} />
          </div>
        </div>
      </div>

      {/* 输入区域 */}
      <div className="h-auto p-2 md:p-3 bg-cyber-bg-darker/60 backdrop-blur-md border-t border-cyber-secondary/20 flex-shrink-0">
        <div className="px-2 md:px-4">
          <div className="flex items-center space-x-2">
            {/* 清除历史按钮 */}
            <button
              onClick={handleClearHistory}
              className="p-2 rounded-lg hover:bg-cyber-secondary/20 transition-colors text-cyber-secondary hover:text-cyber-primary"
              title="清除聊天记录"
            >
              <Trash2 className="h-4 w-4" />
            </button>

            {/* 输入框 */}
            <div className="flex-1 flex items-center space-x-2 bg-cyber-bg-darker/40 backdrop-blur-sm p-1.5 md:p-2 rounded-lg border border-cyber-secondary/20 shadow-sm">
              <textarea
                value={inputValue}
                onChange={(e) => setInputValue(e.target.value)}
                onKeyPress={handleKeyPress}
                placeholder={historyLoaded ? '和小Q聊聊音乐吧...' : '正在加载聊天记录...'}
                maxLength={MAX_CHAT_MESSAGE_LENGTH}
                className="flex-1 px-2.5 md:px-3 py-1.5 md:py-2 text-sm bg-transparent text-cyber-text placeholder:text-cyber-secondary/50 focus:outline-none resize-none max-h-24"
                rows={1}
                disabled={isLoading || !historyLoaded}
              />
              <button
                onClick={handleSendMessage}
                disabled={isLoading || !historyLoaded || !inputValue.trim()}
                className="px-2.5 md:px-3 py-1.5 md:py-2 bg-cyber-primary text-cyber-bg rounded-md hover:bg-cyber-hover-primary hover:scale-105 active:scale-95 transition-all duration-200 disabled:opacity-50 disabled:hover:scale-100 disabled:hover:bg-cyber-primary shadow-sm"
              >
                {isLoading ? (
                  <Loader2 className="h-3.5 w-3.5 md:h-4 md:w-4 animate-spin" />
                ) : (
                  <Send className="h-3.5 w-3.5 md:h-4 md:w-4" />
                )}
              </button>
            </div>

            {/* 连接状态指示 */}
            <div className={`w-2 h-2 rounded-full ${isConnected ? 'bg-green-500' : 'bg-red-500'}`} title={isConnected ? '已连接' : '未连接'} />
          </div>
        </div>
      </div>
    </div>
  );
};

export default ChatChannel;
