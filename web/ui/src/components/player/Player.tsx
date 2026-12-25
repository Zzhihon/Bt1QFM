import React, { useRef, useState, useCallback } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Play, Pause, SkipBack, SkipForward, Volume2, VolumeX, Repeat, Shuffle,
  Loader2, ListMusic, X, Trash2, Music2, ArrowRight, GripVertical
} from 'lucide-react';
import { PlayMode } from '../../types';
import { usePlayer } from '../../contexts/PlayerContext';
import { useToast } from '../../contexts/ToastContext';
import { neteaseSongId, sameStream, trackStreamUrl } from '../../utils/stream';
import { PlaybackTime, ProgressBar } from './PlaybackProgress';

const Player: React.FC = () => {
  const navigate = useNavigate();
  const { addToast } = useToast();
  const {
    playerState,
    togglePlayPause,
    handlePrevious,
    handleNext,
    canSkip,
    isListenMode,
    toggleMute,
    setVolume,
    togglePlayMode,
    removeFromPlaylist,
    clearPlaylist,
    shufflePlaylist,
    addAllTracksToPlaylist,
    playOrToggle,
    isLoadingPlaylist,
    showPlaylist,
    setShowPlaylist,
    movePlaylistItem
  } = usePlayer();
  
  // 面板里的个人播放列表；听歌模式下播放跟着房间，不显示
  const playlist = isListenMode ? [] : playerState.playlist;

  // 拖拽排序相关状态
  const [draggedIndex, setDraggedIndex] = useState<number | null>(null);
  const [dragOverIndex, setDragOverIndex] = useState<number | null>(null);
  const [touchDragIndex, setTouchDragIndex] = useState<number | null>(null);
  const touchStartY = useRef<number>(0);
  const playlistContainerRef = useRef<HTMLDivElement>(null);

  
  // ============ 拖拽排序处理函数 ============

  // 桌面端拖拽开始
  const handleDragStart = useCallback((e: React.DragEvent<HTMLDivElement>, index: number) => {
    setDraggedIndex(index);
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', String(index));
    // 设置拖拽时的视觉效果
    if (e.currentTarget) {
      e.currentTarget.style.opacity = '0.5';
    }
  }, []);

  // 桌面端拖拽结束
  const handleDragEnd = useCallback((e: React.DragEvent<HTMLDivElement>) => {
    setDraggedIndex(null);
    setDragOverIndex(null);
    if (e.currentTarget) {
      e.currentTarget.style.opacity = '1';
    }
  }, []);

  // 桌面端拖拽经过
  const handleDragOver = useCallback((e: React.DragEvent<HTMLDivElement>, index: number) => {
    e.preventDefault();
    e.dataTransfer.dropEffect = 'move';
    if (draggedIndex !== null && draggedIndex !== index) {
      setDragOverIndex(index);
    }
  }, [draggedIndex]);

  // 桌面端放置
  const handleDrop = useCallback((e: React.DragEvent<HTMLDivElement>, dropIndex: number) => {
    e.preventDefault();
    if (draggedIndex === null || draggedIndex === dropIndex) {
      setDraggedIndex(null);
      setDragOverIndex(null);
      return;
    }

    movePlaylistItem(draggedIndex, dropIndex);

    setDraggedIndex(null);
    setDragOverIndex(null);
  }, [draggedIndex, movePlaylistItem]);

  // 移动端触摸开始
  const handleTouchDragStart = useCallback((e: React.TouchEvent<HTMLDivElement>, index: number) => {
    const touch = e.touches[0];
    touchStartY.current = touch.clientY;
    setTouchDragIndex(index);
  }, []);

  // 移动端触摸移动
  const handleTouchDragMove = useCallback((e: React.TouchEvent<HTMLDivElement>) => {
    if (touchDragIndex === null || !playlistContainerRef.current) return;

    const touch = e.touches[0];
    const container = playlistContainerRef.current;
    const items = container.querySelectorAll('[data-playlist-item]');

    // 找到当前触摸位置对应的目标索引
    let targetIndex = touchDragIndex;
    items.forEach((item, index) => {
      const rect = item.getBoundingClientRect();
      const itemCenter = rect.top + rect.height / 2;
      if (touch.clientY < itemCenter && index < targetIndex) {
        targetIndex = index;
      } else if (touch.clientY > itemCenter && index > targetIndex) {
        targetIndex = index;
      }
    });

    if (targetIndex !== dragOverIndex) {
      setDragOverIndex(targetIndex);
    }
  }, [touchDragIndex, dragOverIndex]);

  // 移动端触摸结束
  const handleTouchDragEnd = useCallback(() => {
    if (touchDragIndex === null || dragOverIndex === null || touchDragIndex === dragOverIndex) {
      setTouchDragIndex(null);
      setDragOverIndex(null);
      return;
    }

    movePlaylistItem(touchDragIndex, dragOverIndex);

    setTouchDragIndex(null);
    setDragOverIndex(null);
  }, [touchDragIndex, dragOverIndex, movePlaylistItem]);

  // ============ 拖拽排序处理函数结束 ============

  // 获取播放模式的图标和文字
  const getPlayModeInfo = () => {
    switch (playerState.playMode) {
      case PlayMode.REPEAT_ALL:
        return { icon: <Repeat className="h-5 w-5" />, text: '列表循环' };
      case PlayMode.REPEAT_ONE:
        return { 
          icon: <div className="relative w-5 h-5">
            <Repeat className="h-5 w-5" />
            <div className="absolute -top-0.5 -right-0.5 w-3 h-3 bg-cyber-primary rounded-full flex items-center justify-center z-10">
              <span className="text-[9px] font-bold text-cyber-bg-darker leading-none">1</span>
            </div>
          </div>, 
          text: '单曲循环' 
        };
      case PlayMode.SHUFFLE:
        return { icon: <Shuffle className="h-5 w-5" />, text: '随机播放' };
      case PlayMode.SEQUENTIAL:
      default:
        return { 
          icon: <div className="flex items-center">
            <ArrowRight className="h-5 w-5" />
          </div>, 
          text: '顺序播放' 
        };
    }
  };
  
  const playModeInfo = getPlayModeInfo();
  
  // 点击封面跳转到歌词页面：歌词只有网易云歌曲有，本地歌的 ID 与同号的网易云歌曲无关
  const handleCoverClick = useCallback(() => {
    const songId = neteaseSongId(playerState.currentTrack);
    if (songId) {
      navigate(`/lyric/${songId}`);
    } else if (playerState.currentTrack) {
      addToast({ type: 'info', message: '本地歌曲没有歌词', duration: 2000 });
    }
  }, [playerState.currentTrack, navigate, addToast]);

  return (
    <>
      {/* 主播放器控件 - 底部固定 */}
      <div className="fixed bottom-0 left-0 right-0 bg-cyber-bg-darker border-t-2 border-cyber-primary z-50">
        {/* 移动端进度条 - 独立行 */}
        <div className="block md:hidden px-4 pt-3">
          <ProgressBar variant="mobile" />
          <PlaybackTime className="flex justify-between text-xs text-cyber-secondary mt-1" />
        </div>

        <div className="max-w-7xl mx-auto px-3 md:px-4">
          {/* 桌面端进度条 */}
          <div className="hidden md:block">
            <ProgressBar variant="desktop" />
          </div>
          
          {/* 主控制区域 */}
          <div className="flex items-center justify-between py-3 md:py-2">
            {/* 当前播放信息 - 移动端优化 */}
            <div className="flex items-center flex-1 min-w-0 pr-3">
              {playerState.currentTrack ? (
                <>
                  <div 
                    className="w-12 h-12 md:w-10 md:h-10 bg-cyber-bg rounded mr-3 md:mr-2 flex-shrink-0 overflow-hidden cursor-pointer hover:scale-105 transition-transform duration-200"
                    onClick={handleCoverClick}
                    title="点击查看歌词"
                  >
                    {playerState.currentTrack.coverArtPath ? (
                      <img 
                        src={playerState.currentTrack.coverArtPath}
                        alt="Cover"
                        className="w-full h-full object-cover"
                      />
                    ) : (
                      <div className="w-full h-full flex items-center justify-center">
                        <Music2 className="text-cyber-primary h-6 w-6 md:h-5 md:w-5" />
                      </div>
                    )}
                  </div>
                  <div className="min-w-0 flex-1">
                    <div className="text-cyber-primary font-medium truncate text-sm md:text-xs">{playerState.currentTrack.title}</div>
                    <div className="text-cyber-secondary text-sm md:text-xs truncate">
                      {playerState.currentTrack.artist || 'Unknown Artist'}
                    </div>
                  </div>
                </>
              ) : (
                <div className="text-cyber-secondary text-sm md:text-xs">未选择歌曲</div>
              )}
            </div>
            
            {/* 播放控制 - 移动端增大按钮 */}
            <div className="flex items-center justify-center space-x-4 md:space-x-3 px-2">
              <button 
                onClick={handlePrevious}
                aria-label="上一首"
                className="text-cyber-secondary hover:text-cyber-primary transition-colors p-2 md:p-0"
                disabled={!canSkip}
              >
                <SkipBack className="h-6 w-6 md:h-5 md:w-5" />
              </button>
              
              <button
                onClick={togglePlayPause}
                aria-label={playerState.isPlaying ? '暂停' : '播放'}
                className="bg-cyber-primary rounded-full p-3 md:p-1.5 text-cyber-bg-darker hover:bg-cyber-hover-primary transition-colors"
              >
                {playerState.isPlaying ? (
                  <Pause className="h-6 w-6 md:h-5 md:w-5" />
                ) : (
                  <Play className="h-6 w-6 md:h-5 md:w-5" />
                )}
              </button>
              
              <button 
                onClick={handleNext}
                aria-label="下一首"
                className="text-cyber-secondary hover:text-cyber-primary transition-colors p-2 md:p-0"
                disabled={!canSkip}
              >
                <SkipForward className="h-6 w-6 md:h-5 md:w-5" />
              </button>
            </div>
            
            {/* 额外控制 - 移动端简化 */}
            <div className="flex items-center justify-end space-x-2 md:space-x-3 flex-1 min-w-0">
              {/* 桌面端时间显示 */}
              <PlaybackTime className="text-xs text-cyber-secondary hidden lg:block" separator=" / " />
              
              {/* 音量控制 - 移动端隐藏滑块 */}
              <div className="hidden md:flex items-center space-x-1.5">
                <button onClick={toggleMute} className="text-cyber-secondary hover:text-cyber-primary transition-colors p-1">
                  {playerState.muted ? <VolumeX className="h-4 w-4" /> : <Volume2 className="h-4 w-4" />}
                </button>
                <input 
                  type="range" 
                  min="0" 
                  max="1" 
                  step="0.01" 
                  value={playerState.muted ? 0 : playerState.volume}
                  onChange={(e) => setVolume(parseFloat(e.target.value))}
                  className="w-20 h-1 bg-cyber-bg rounded-full appearance-none cursor-pointer [&::-webkit-slider-thumb]:appearance-none [&::-webkit-slider-thumb]:w-3 [&::-webkit-slider-thumb]:h-3 [&::-webkit-slider-thumb]:bg-cyber-primary [&::-webkit-slider-thumb]:rounded-full [&::-webkit-slider-thumb]:cursor-pointer [&::-webkit-slider-thumb]:shadow-lg [&::-webkit-slider-thumb]:shadow-cyber-primary/50"
                />
              </div>

              {/* 移动端音量按钮 */}
              <button 
                onClick={toggleMute} 
                className="md:hidden text-cyber-secondary hover:text-cyber-primary transition-colors p-2"
              >
                {playerState.muted ? <VolumeX className="h-5 w-5" /> : <Volume2 className="h-5 w-5" />}
              </button>
              
              {/* 播放模式 */}
              <button 
                onClick={togglePlayMode} 
                className="text-cyber-secondary hover:text-cyber-primary transition-colors p-2 md:p-1" 
                title={playModeInfo.text}
              >
                <div className="w-5 h-5 md:w-4 md:h-4">
                  {playModeInfo.icon}
                </div>
              </button>
              
              {/* 播放列表按钮 */}
              <button
                onClick={() => setShowPlaylist(!showPlaylist)}
                aria-label="播放列表"
                className={`text-cyber-secondary hover:text-cyber-primary transition-colors p-2 md:p-1 ${showPlaylist ? 'text-cyber-primary' : ''}`}
              >
                <ListMusic className="h-5 w-5 md:h-4 md:w-4" />
              </button>
            </div>
          </div>
        </div>
      </div>
      
      {/* 播放列表抽屉 - 移动端全屏优化 */}
      {showPlaylist && (
        <>
          {/* 移动端遮罩层 */}
          <div 
            className="fixed inset-0 bg-black/50 z-30 md:hidden"
            onClick={() => setShowPlaylist(false)}
          />
          
          <div className="fixed bottom-[100px] md:bottom-[84px] left-0 right-0 md:left-auto md:right-4 md:w-80 bg-cyber-bg-darker border-2 border-cyber-primary rounded-t-lg md:rounded-lg shadow-lg p-4 md:p-3 z-40 max-h-[70vh] md:max-h-none">
            <div className="flex items-center justify-between mb-4">
              <h3 className="text-lg font-semibold text-cyber-primary">播放列表 ({playlist.length})</h3>
              <div className="flex space-x-2">
                <button 
                  onClick={addAllTracksToPlaylist}
                  disabled={isLoadingPlaylist}
                  className="text-xs border border-cyber-secondary text-cyber-secondary px-3 py-2 md:px-2 md:py-1 rounded hover:bg-cyber-secondary hover:text-cyber-bg-darker transition-colors"
                >
                  {isLoadingPlaylist ? <Loader2 className="h-3 w-3 animate-spin" /> : '添加全部'}
                </button>
                <button 
                  onClick={clearPlaylist}
                  disabled={playlist.length === 0}
                  className="text-xs border border-cyber-red text-cyber-red px-3 py-2 md:px-2 md:py-1 rounded hover:bg-cyber-red hover:text-cyber-bg-darker transition-colors"
                >
                  清空
                </button>
                <button 
                  onClick={shufflePlaylist}
                  disabled={playlist.length < 2}
                  className="text-xs border border-cyber-secondary text-cyber-secondary px-3 py-2 md:px-2 md:py-1 rounded hover:bg-cyber-secondary hover:text-cyber-bg-darker transition-colors"
                >
                  打乱
                </button>
                <button 
                  onClick={() => setShowPlaylist(false)} 
                  className="text-cyber-secondary hover:text-cyber-primary p-1"
                >
                  <X className="h-6 w-6 md:h-5 md:w-5" />
                </button>
              </div>
            </div>
            
            {isLoadingPlaylist ? (
              <div className="flex items-center justify-center py-8">
                <Loader2 className="h-8 w-8 animate-spin text-cyber-primary" />
              </div>
            ) : isListenMode ? (
              <div className="text-center py-8 text-cyber-secondary">
                听歌模式下播放跟随房间歌单，个人播放列表在离开听歌模式后显示
              </div>
            ) : playlist.length === 0 ? (
              <div className="text-center py-8 text-cyber-secondary">
                播放列表为空，请添加歌曲
              </div>
            ) : (
              <div
                ref={playlistContainerRef}
                className="max-h-[50vh] md:max-h-96 overflow-y-auto pr-2"
              >
                {playlist.map((item, index) => {
                  const isCurrent = sameStream(item, playerState.currentTrack);
                  const isDraggedItem = draggedIndex === index || touchDragIndex === index;
                  const isDragOverItem = dragOverIndex === index;

                  return (
                    <div
                      key={`${trackStreamUrl(item)}-${index}`}
                      data-playlist-item
                      draggable
                      onDragStart={(e) => handleDragStart(e, index)}
                      onDragEnd={handleDragEnd}
                      onDragOver={(e) => handleDragOver(e, index)}
                      onDrop={(e) => handleDrop(e, index)}
                      className={`flex items-center justify-between p-3 md:p-2 mb-2 md:mb-1 rounded transition-all duration-200
                        ${isCurrent ? 'bg-cyber-bg border border-cyber-primary' : 'hover:bg-cyber-bg'}
                        ${isDraggedItem ? 'opacity-50 scale-95' : ''}
                        ${isDragOverItem ? 'border-t-2 border-cyber-secondary' : ''}
                        ${touchDragIndex !== null ? 'select-none' : ''}
                      `}
                    >
                      {/* 拖拽手柄 */}
                      <div
                        className="cursor-grab active:cursor-grabbing text-cyber-secondary hover:text-cyber-primary mr-2 touch-none"
                        onTouchStart={(e) => handleTouchDragStart(e, index)}
                        onTouchMove={handleTouchDragMove}
                        onTouchEnd={handleTouchDragEnd}
                      >
                        <GripVertical className="h-5 w-5 md:h-4 md:w-4" />
                      </div>

                      <div
                        className="flex items-center flex-grow overflow-hidden cursor-pointer"
                        onClick={() => playOrToggle(item)}
                      >
                        <div className="w-10 h-10 md:w-8 md:h-8 bg-cyber-bg flex-shrink-0 rounded overflow-hidden mr-3 md:mr-2">
                          {item.coverArtPath ? (
                            <img
                              loading="lazy"
                              src={item.coverArtPath}
                              alt="Cover"
                              className="w-full h-full object-cover"
                            />
                          ) : (
                            <div className="w-full h-full flex items-center justify-center">
                              <Music2 className="text-cyber-primary h-5 w-5 md:h-4 md:w-4" />
                            </div>
                          )}
                        </div>
                        <div className="truncate">
                          <div className={`truncate ${isCurrent ? 'text-cyber-primary font-medium' : 'text-cyber-text'}`}>
                            {item.title}
                          </div>
                          <div className="text-sm md:text-xs text-cyber-secondary truncate">
                            {item.artist || 'Unknown Artist'}
                          </div>
                        </div>
                      </div>
                      <button
                        onClick={() => removeFromPlaylist(item)}
                        className="text-cyber-secondary hover:text-cyber-red transition-colors ml-2 p-2 md:p-1"
                        aria-label="从播放列表移除"
                      >
                        <Trash2 className="h-4 w-4 md:h-3.5 md:w-3.5" />
                      </button>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        </>
      )}
    </>
  );
};

export default Player;