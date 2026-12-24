import React, { useState, useEffect } from 'react';
import { useRoom } from '../../contexts/RoomContext';
import { useAuth } from '../../contexts/AuthContext';
import { useToast } from '../../contexts/ToastContext';
import { usePlayer } from '../../contexts/PlayerContext';
import RoomChat from './RoomChat';
import RoomMembers from './RoomMembers';
import RoomPlaylist from './RoomPlaylist';
import RoomCreate from './RoomCreate';
import RoomJoin from './RoomJoin';
import MyRoomList from './MyRoomList';
import ConnectionStatusIndicator from '../common/ConnectionStatusIndicator';
import {
  Users,
  Music2,
  MessageSquare,
  LogOut,
  Loader2,
  Copy,
  Check,
  Headphones,
  MessageCircle,
} from 'lucide-react';

const RoomView: React.FC = () => {
  useAuth();
  const { addToast } = useToast();
  const { exitRoomMode } = usePlayer();
  const {
    currentRoom,
    members,
    playlist,
    myMember,
    isConnected,
    isLoading,
    error,
    leaveRoom,
    disbandRoom,
    switchMode,
    isOwner,
    isSyncing,
    requestMasterPlayback,
  } = useRoom();

  const [leftTab, setLeftTab] = useState<'playlist' | 'members'>('playlist');
  const [mobileTab, setMobileTab] = useState<'chat' | 'playlist' | 'members'>('chat'); // 移动端当前标签
  const [copied, setCopied] = useState(false);
  const [showLeaveConfirm, setShowLeaveConfirm] = useState(false);

  // 显示错误（排除重连过程中的状态信息）
  useEffect(() => {
    if (error) {
      // 重连过程中的状态信息不弹 toast，只在顶部显示状态即可
      const isReconnectingStatus = error.includes('秒后重连') || error.includes('等待恢复');
      if (!isReconnectingStatus) {
        addToast({ type: 'error', message: error, duration: 4000 });
      }
    }
  }, [error, addToast]);

  // 复制房间 ID
  const handleCopyRoomId = async () => {
    if (!currentRoom?.id) return;
    try {
      await navigator.clipboard.writeText(currentRoom.id);
      setCopied(true);
      addToast({ type: 'success', message: '房间号已复制', duration: 2000 });
      setTimeout(() => setCopied(false), 2000);
    } catch {
      addToast({ type: 'error', message: '复制失败', duration: 2000 });
    }
  };

  // 离开房间
  const handleLeaveRoom = async () => {
    setShowLeaveConfirm(false);
    exitRoomMode();
    await leaveRoom();
    addToast({ type: 'info', message: '已离开房间', duration: 2000 });
  };

  // 解散房间（仅房主）
  const handleDisbandRoom = async () => {
    setShowLeaveConfirm(false);
    try {
      exitRoomMode();
      await disbandRoom();
      addToast({ type: 'info', message: '房间已解散', duration: 2000 });
    } catch (err) {
      addToast({ type: 'error', message: err instanceof Error ? err.message : '解散房间失败', duration: 3000 });
    }
  };

  // 切换模式
  const handleSwitchMode = async () => {
    const newMode = myMember?.mode === 'listen' ? 'chat' : 'listen';
    if (!(await switchMode(newMode))) return;

    // 如果切换到听歌模式且不是房主，请求房主当前播放状态
    if (newMode === 'listen' && !isOwner) {
      setTimeout(() => {
        requestMasterPlayback();
      }, 500); // 延迟 500ms 确保模式切换完成
    }

    addToast({
      type: 'success',
      message: newMode === 'listen' ? '已切换到听歌模式' : '已切换到聊天模式',
      duration: 2000,
    });
  };

  // 如果不在房间中，显示创建/加入界面
  if (!currentRoom) {
    return (
      <div className="flex flex-col h-full bg-cyber-bg overflow-y-auto">
        <div className="flex-1 flex flex-col items-center justify-start md:justify-center p-4 py-6">
          <div className="w-full max-w-md space-y-6">
            <div className="text-center mb-8">
              <Users className="w-16 h-16 text-cyber-primary mx-auto mb-4" />
              <h1 className="text-2xl font-bold text-cyber-text mb-2">一起听</h1>
              <p className="text-cyber-secondary/70">创建或加入房间，和朋友一起听歌</p>
            </div>

            <div className="space-y-4">
              <RoomCreate />
              <div className="relative">
                <div className="absolute inset-0 flex items-center">
                  <div className="w-full border-t border-cyber-secondary/20" />
                </div>
                <div className="relative flex justify-center text-sm">
                  <span className="px-4 bg-cyber-bg text-cyber-secondary/50">或者</span>
                </div>
              </div>
              <RoomJoin />
              <MyRoomList />
            </div>
          </div>
        </div>
        {/* 底部安全区域，确保内容不被播放器遮挡 */}
        <div className="flex-shrink-0 h-4 md:h-0"></div>
      </div>
    );
  }

  // 房间视图 - 响应式布局（移动端标签切换，桌面端左右分栏）
  return (
    <div className="h-[calc(100vh-64px-114px)] md:h-[calc(100vh-64px-84px)] flex flex-col bg-cyber-bg overflow-hidden">
      {/* 断线提示横幅 - 使用新的连接状态组件 */}
      {!isConnected && (
        <div className="flex-shrink-0 px-4 py-2">
          <ConnectionStatusIndicator detailed hideWhenConnected={false} />
        </div>
      )}

      {/* 移动端顶部信息栏 */}
      <div className="md:hidden flex-shrink-0 p-3 border-b border-cyber-secondary/20 bg-cyber-bg-darker/50">
        <div className="flex items-center justify-between">
          <div className="flex items-center space-x-2 flex-1 min-w-0">
            {/* 连接状态 - 使用新组件 */}
            <ConnectionStatusIndicator className="flex-shrink-0" />
            {/* 房间名称 */}
            <h2 className="text-sm font-semibold text-cyber-text truncate">{currentRoom.name}</h2>
            {/* 房主标识 */}
            {isOwner && (
              <span className="px-1.5 py-0.5 rounded text-[10px] bg-cyber-primary/20 text-cyber-primary flex-shrink-0">房主</span>
            )}
          </div>

          <div className="flex items-center space-x-2 flex-shrink-0">
            {/* 同步状态指示 - 只在同步时显示，平时不显示避免闪烁 */}
            {myMember?.mode === 'listen' && !isOwner && isSyncing && (
              <div className="flex items-center space-x-1 px-2 py-1 rounded-lg text-xs bg-yellow-500/20 text-yellow-400">
                <div className="w-2 h-2 rounded-full bg-yellow-400 animate-pulse" />
                <span className="hidden sm:inline">同步中</span>
              </div>
            )}

            {/* 模式切换 */}
            <button
              onClick={handleSwitchMode}
              className={`flex items-center space-x-1 px-2 py-1 rounded-lg transition-colors ${
                myMember?.mode === 'listen'
                  ? 'bg-cyber-primary/20 text-cyber-primary'
                  : 'bg-cyber-secondary/10 text-cyber-secondary hover:text-cyber-primary'
              }`}
              title={myMember?.mode === 'listen' ? '听歌模式' : '聊天模式'}
            >
              {myMember?.mode === 'listen' ? (
                <>
                  <Headphones className="w-4 h-4" />
                  <span className="text-xs">一起听</span>
                </>
              ) : (
                <>
                  <MessageCircle className="w-4 h-4" />
                  <span className="text-xs">聊天</span>
                </>
              )}
            </button>

            {/* 离开房间 */}
            <button
              onClick={() => setShowLeaveConfirm(true)}
              className="p-1.5 rounded-lg text-cyber-secondary hover:text-red-400 hover:bg-red-500/10 transition-colors"
              title="离开房间"
            >
              <LogOut className="w-4 h-4" />
            </button>
          </div>
        </div>

        {/* 房间号和在线人数 */}
        <div className="flex items-center justify-between text-xs text-cyber-secondary/70 mt-2">
          <button
            onClick={handleCopyRoomId}
            className="flex items-center space-x-1 hover:text-cyber-primary transition-colors"
          >
            <span>#{currentRoom.id}</span>
            {copied ? <Check className="w-3 h-3" /> : <Copy className="w-3 h-3" />}
          </button>
          <span>{members.length} 人在线</span>
        </div>
      </div>

      {/* 移动端标签切换 */}
      <div className="md:hidden flex-shrink-0 flex border-b border-cyber-secondary/20 bg-cyber-bg-darker/50">
        <button
          onClick={() => setMobileTab('chat')}
          className={`flex-1 py-2.5 flex items-center justify-center space-x-1.5 text-sm font-medium transition-colors ${
            mobileTab === 'chat'
              ? 'text-cyber-primary border-b-2 border-cyber-primary bg-cyber-primary/5'
              : 'text-cyber-secondary/70'
          }`}
        >
          <MessageSquare className="w-4 h-4" />
          <span>聊天</span>
        </button>
        <button
          onClick={() => setMobileTab('playlist')}
          className={`flex-1 py-2.5 flex items-center justify-center space-x-1.5 text-sm font-medium transition-colors ${
            mobileTab === 'playlist'
              ? 'text-cyber-primary border-b-2 border-cyber-primary bg-cyber-primary/5'
              : 'text-cyber-secondary/70'
          }`}
        >
          <Music2 className="w-4 h-4" />
          <span>歌单</span>
          <span className="text-xs opacity-60">({playlist.length})</span>
        </button>
        <button
          onClick={() => setMobileTab('members')}
          className={`flex-1 py-2.5 flex items-center justify-center space-x-1.5 text-sm font-medium transition-colors ${
            mobileTab === 'members'
              ? 'text-cyber-primary border-b-2 border-cyber-primary bg-cyber-primary/5'
              : 'text-cyber-secondary/70'
          }`}
        >
          <Users className="w-4 h-4" />
          <span>成员</span>
          <span className="text-xs opacity-60">({members.length})</span>
        </button>
      </div>

      {/* 移动端内容区域 */}
      <div className="md:hidden flex-1 overflow-hidden">
        {mobileTab === 'chat' && <RoomChat />}
        {mobileTab === 'playlist' && <RoomPlaylist />}
        {mobileTab === 'members' && <RoomMembers />}
      </div>

      {/* 桌面端：主内容区域 - 左右分栏 */}
      <div className="hidden md:flex flex-1 overflow-hidden">
        {/* 左侧面板 - 房间信息 + 歌单/成员 */}
        <div className="w-72 flex-shrink-0 border-r border-cyber-secondary/20 flex flex-col bg-cyber-bg-darker/30">
          {/* 房间信息 - 固定在顶部 */}
          <div className="flex-shrink-0 p-3 border-b border-cyber-secondary/20 bg-cyber-bg-darker/50">
            <div className="flex items-center space-x-2 mb-2">
              {/* 连接状态 - 使用新组件 */}
              <ConnectionStatusIndicator />
              {/* 房间名称 */}
              <h2 className="text-sm font-semibold text-cyber-text truncate flex-1">{currentRoom.name}</h2>
              {/* 房主标识 */}
              {isOwner && (
                <span className="px-1.5 py-0.5 rounded text-[10px] bg-cyber-primary/20 text-cyber-primary">房主</span>
              )}
            </div>
            <div className="flex items-center justify-between text-xs text-cyber-secondary/70">
              <button
                onClick={handleCopyRoomId}
                className="flex items-center space-x-1 hover:text-cyber-primary transition-colors"
              >
                <span>#{currentRoom.id}</span>
                {copied ? <Check className="w-3 h-3" /> : <Copy className="w-3 h-3" />}
              </button>
              <span>{members.length} 人在线</span>
            </div>
          </div>

          {/* 左侧标签切换 */}
          <div className="flex-shrink-0 flex border-b border-cyber-secondary/20 bg-cyber-bg-darker/50">
            <button
              onClick={() => setLeftTab('playlist')}
              className={`flex-1 py-2 flex items-center justify-center space-x-1.5 text-sm font-medium transition-colors ${
                leftTab === 'playlist'
                  ? 'text-cyber-primary border-b-2 border-cyber-primary bg-cyber-primary/5'
                  : 'text-cyber-secondary/70 hover:text-cyber-text'
              }`}
            >
              <Music2 className="w-4 h-4" />
              <span>歌单</span>
              <span className="text-xs opacity-60">({playlist.length})</span>
            </button>
            <button
              onClick={() => setLeftTab('members')}
              className={`flex-1 py-2 flex items-center justify-center space-x-1.5 text-sm font-medium transition-colors ${
                leftTab === 'members'
                  ? 'text-cyber-primary border-b-2 border-cyber-primary bg-cyber-primary/5'
                  : 'text-cyber-secondary/70 hover:text-cyber-text'
              }`}
            >
              <Users className="w-4 h-4" />
              <span>成员</span>
              <span className="text-xs opacity-60">({members.length})</span>
            </button>
          </div>

          {/* 左侧内容 - 可滚动 */}
          <div className="flex-1 overflow-y-auto">
            {leftTab === 'playlist' && <RoomPlaylist />}
            {leftTab === 'members' && <RoomMembers />}
          </div>
        </div>

        {/* 右侧面板 - 聊天 */}
        <div className="flex-1 flex flex-col overflow-hidden">
          {/* 聊天标题栏 - 固定在顶部，包含操作按钮 */}
          <div className="flex-shrink-0 px-4 py-2 border-b border-cyber-secondary/20 bg-cyber-bg-darker/30">
            <div className="flex items-center justify-between">
              <div className="flex items-center space-x-2">
                <MessageSquare className="w-4 h-4 text-cyber-primary" />
                <span className="text-sm font-medium text-cyber-text">聊天</span>
              </div>

              <div className="flex items-center space-x-2">
                {/* 同步状态指示 - 只在同步时显示，平时不显示避免闪烁 */}
                {myMember?.mode === 'listen' && !isOwner && isSyncing && (
                  <div className="flex items-center space-x-1 px-2 py-1 rounded-lg text-xs bg-yellow-500/20 text-yellow-400">
                    <div className="w-2 h-2 rounded-full bg-yellow-400 animate-pulse" />
                    <span>同步中</span>
                  </div>
                )}

                {/* 模式切换 */}
                <button
                  onClick={handleSwitchMode}
                  className={`flex items-center space-x-1.5 px-2.5 py-1.5 rounded-lg transition-colors ${
                    myMember?.mode === 'listen'
                      ? 'bg-cyber-primary/20 text-cyber-primary'
                      : 'bg-cyber-secondary/10 text-cyber-secondary hover:text-cyber-primary'
                  }`}
                  title={myMember?.mode === 'listen' ? '切换到聊天模式' : '切换到一起听模式'}
                >
                  {myMember?.mode === 'listen' ? (
                    <>
                      <Headphones className="w-4 h-4" />
                      <span className="text-xs font-medium">一起听</span>
                    </>
                  ) : (
                    <>
                      <MessageCircle className="w-4 h-4" />
                      <span className="text-xs font-medium">聊天模式</span>
                    </>
                  )}
                </button>

                {/* 离开房间 */}
                <button
                  onClick={() => setShowLeaveConfirm(true)}
                  className="p-1.5 rounded-lg text-cyber-secondary hover:text-red-400 hover:bg-red-500/10 transition-colors"
                  title="离开房间"
                >
                  <LogOut className="w-4 h-4" />
                </button>
              </div>
            </div>
          </div>

          {/* 聊天内容 - 可滚动 */}
          <div className="flex-1 overflow-hidden">
            <RoomChat />
          </div>
        </div>
      </div>

      {/* 加载遮罩 */}
      {isLoading && (
        <div className="absolute inset-0 bg-cyber-bg/80 flex items-center justify-center z-50">
          <Loader2 className="w-8 h-8 text-cyber-primary animate-spin" />
        </div>
      )}

      {/* 离开确认弹窗 */}
      {showLeaveConfirm && (
        <div className="fixed inset-0 bg-black/50 flex items-center justify-center z-50 p-4">
          <div className="bg-cyber-bg-darker rounded-xl p-6 max-w-sm w-full border border-cyber-secondary/20">
            <h3 className="text-lg font-semibold text-cyber-text mb-2">
              {isOwner ? '离开或解散房间' : '离开房间'}
            </h3>
            <p className="text-sm text-cyber-secondary/70 mb-6">
              {isOwner
                ? '你是房主。离开房间后，你可以随时回来；解散房间将关闭房间，所有成员都会被移出。'
                : '确定要离开房间吗？你可以随时重新加入。'}
            </p>
            <div className="flex flex-col space-y-2">
              {isOwner ? (
                <>
                  <button
                    onClick={handleLeaveRoom}
                    className="w-full py-2.5 rounded-lg bg-cyber-secondary/10 text-cyber-text hover:bg-cyber-secondary/20 transition-colors"
                  >
                    暂时离开
                  </button>
                  <button
                    onClick={handleDisbandRoom}
                    className="w-full py-2.5 rounded-lg bg-red-500 text-white hover:bg-red-600 transition-colors"
                  >
                    解散房间
                  </button>
                  <button
                    onClick={() => setShowLeaveConfirm(false)}
                    className="w-full py-2.5 rounded-lg text-cyber-secondary/70 hover:text-cyber-text transition-colors"
                  >
                    取消
                  </button>
                </>
              ) : (
                <div className="flex space-x-3">
                  <button
                    onClick={() => setShowLeaveConfirm(false)}
                    className="flex-1 py-2 rounded-lg bg-cyber-secondary/10 text-cyber-text hover:bg-cyber-secondary/20 transition-colors"
                  >
                    取消
                  </button>
                  <button
                    onClick={handleLeaveRoom}
                    className="flex-1 py-2 rounded-lg bg-red-500 text-white hover:bg-red-600 transition-colors"
                  >
                    离开
                  </button>
                </div>
              )}
            </div>
          </div>
        </div>
      )}
    </div>
  );
};

export default RoomView;
