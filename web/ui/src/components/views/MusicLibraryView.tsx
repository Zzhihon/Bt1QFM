import React, { useEffect, useState, useCallback, useRef } from 'react';
import { useAuth } from '../../contexts/AuthContext';
import { usePlayer } from '../../contexts/PlayerContext';
import { Track } from '../../types';
import { AlertTriangle, UploadCloud, Music2, PlayCircle, PauseCircle, ListMusic, Plus, Check, CheckSquare, Trash2, Filter } from 'lucide-react';
import { useToast } from '../../contexts/ToastContext';
import UploadForm from '../upload/UploadForm';
import AddToTargetMenu from '../common/AddToTargetMenu';
import { sameStream, trackStreamUrl } from '../../utils/stream';
import { useSelectAndAdd } from '../../hooks/useSelectAndAdd';
import { useStableCallback } from '../../hooks/useStableCallback';

// 删除一首曲目，返回它是否已不在曲库里。404 也算：别的标签页刚删过它，列表还没刷新
const deleteTrack = async (trackId: number | string): Promise<boolean> => {
  try {
    const response = await fetch(`/api/tracks/${trackId}`, { method: 'DELETE' });
    return response.ok || response.status === 404;
  } catch (err) {
    console.error('删除歌曲失败:', err);
    return false;
  }
};

interface LibraryTrackCardProps {
  track: Track;
  isCurrent: boolean; // 播放器当前的歌（不论在放还是暂停）
  isPlaying: boolean; // 当前的歌正在放
  isSelectMode: boolean;
  isChecked: boolean;
  onPlay: (track: Track) => void;
  onToggleChecked: (track: Track) => void;
  onAdd: (e: React.MouseEvent<HTMLElement>, track: Track) => void;
  onDelete: (trackId: number | string) => void;
}

// 曲库里的一张卡片。memo 且只收布尔值与身份不变的回调：暂停、切歌、调音量时只有状态变了的那一两张重渲染。
// 原来写在曲库页的 map 里，播放器任何状态变化都重渲染每一张（300 首时暂停一次渲染 4870 个组件）
const LibraryTrackCard = React.memo(function LibraryTrackCard({
  track, isCurrent, isPlaying, isSelectMode, isChecked, onPlay, onToggleChecked, onAdd, onDelete,
}: LibraryTrackCardProps) {
  const isPlayable = trackStreamUrl(track) !== null;
  return (
    <div
      className={`bg-cyber-bg-darker border-2 ${isCurrent ? 'border-cyber-primary' : isChecked ? 'border-cyber-secondary' : 'border-cyber-secondary/30'} rounded-lg overflow-hidden shadow-lg transition-all duration-300 hover:shadow-xl hover:scale-[1.02] ${isSelectMode ? 'cursor-pointer' : ''}`}
      onClick={isSelectMode ? () => onToggleChecked(track) : undefined}
    >
      <div className="aspect-[4/5] bg-cyber-bg relative overflow-hidden">
        {track.coverArtPath ? (
          <img
            loading="lazy"
            src={track.coverArtPath}
            alt={track.title}
            className="w-full h-full object-cover"
            onError={(e) => { e.currentTarget.style.display = 'none'; e.currentTarget.nextElementSibling?.classList.remove('hidden'); }}
          />
        ) : null}
        <div className={`absolute inset-0 flex items-center justify-center bg-cyber-bg bg-opacity-60 ${track.coverArtPath ? 'hidden' : ''}`}>
          <Music2 className="w-16 h-16 text-cyber-primary opacity-70" />
        </div>

        {/* 选择模式下的复选框 */}
        {isSelectMode && (
          <div className="absolute top-2 left-2 z-10">
            <div className={`w-6 h-6 rounded-md border-2 flex items-center justify-center transition-all ${isChecked ? 'bg-cyber-primary border-cyber-primary' : 'bg-cyber-bg/80 border-cyber-secondary'}`}>
              {isChecked && <Check className="h-4 w-4 text-cyber-bg-darker" />}
            </div>
          </div>
        )}

        {/* Play/Pause Overlay */}
        {!isSelectMode && (
          <div
            className="absolute inset-0 bg-cyber-bg-darker bg-opacity-40 flex items-center justify-center opacity-0 hover:opacity-100 transition-opacity cursor-pointer"
            onClick={() => isPlayable && onPlay(track)}
          >
            {isPlaying ? (
              <PauseCircle className="h-16 w-16 text-cyber-primary" />
            ) : (
              <PlayCircle className="h-16 w-16 text-cyber-primary" />
            )}
          </div>
        )}
      </div>

      <div className="p-4">
        <h3 className="text-lg font-semibold text-cyber-primary truncate">{track.title}</h3>
        <p className="text-sm text-cyber-secondary truncate">{track.artist || 'Unknown Artist'}</p>
        <p className="text-xs text-cyber-muted truncate">{track.album || 'Unknown Album'}</p>

        {!isSelectMode && (
          <div className="mt-4 flex justify-between items-center">
            <button
              onClick={() => isPlayable && onPlay(track)}
              disabled={!isPlayable}
              className={`flex items-center px-3 py-1 rounded-full text-sm font-medium transition-colors ${isPlayable ? 'bg-cyber-primary text-cyber-bg-darker hover:bg-cyber-hover-primary' : 'bg-cyber-bg text-cyber-muted cursor-not-allowed'}`}
            >
              {isPlaying ? 'Now Playing' : 'Play'}
            </button>

            <div className="flex items-center space-x-2">
              <button
                onClick={(e) => onAdd(e, track)}
                disabled={!isPlayable}
                className={`flex items-center p-1 rounded-full transition-colors ${isPlayable ? 'text-cyber-secondary hover:text-cyber-primary' : 'text-cyber-muted cursor-not-allowed'}`}
                title="添加到..."
              >
                <Plus className="h-5 w-5" />
              </button>

              <button
                onClick={(e) => {
                  e.stopPropagation();
                  onDelete(track.id);
                }}
                className="flex items-center p-1 rounded-full transition-colors text-cyber-red hover:text-red-500"
                title="删除"
              >
                <Trash2 className="h-5 w-5" />
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
});

const MusicLibraryView: React.FC = () => {
  const { currentUser } = useAuth();
  const {
    playerState,
    playOrToggle,
    showPlaylist,
    setShowPlaylist,
    refreshPlaylist,
  } = usePlayer();

  const [tracks, setTracks] = useState<Track[]>([]);
  // 首次加载：期间显示加载页，失败时显示错误页。之后的重取（删歌、上传、切换专辑歌曲）保留原列表：
  // 原来每次重取都把整个网格换成加载页，滚动位置跳回顶部、卡片全部重新挂载；重取失败也整页换成错误页
  const [isLoading, setIsLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  // 最近一次重取的序号：先发的请求后回来时丢掉它的结果（快速切换“显示专辑歌曲”时）
  const fetchSeq = useRef(0);

  // Upload form state
  const [showUploadForm, setShowUploadForm] = useState(false);
  const { addToast } = useToast();

  // 多选与“加到…”菜单
  const selection = useSelectAndAdd({ items: tracks, idOf: (track: Track) => track.id, toTrack: (track: Track) => track });
  const { isSelectMode, selectedItems, exitSelectMode } = selection;

  // 显示专辑来源歌曲的开关状态（默认不显示）
  const [includeAlbumTracks, setIncludeAlbumTracks] = useState(false);

  useEffect(() => {
    if (!currentUser) {
      setIsLoading(false);
      setError('Please login to view your music library.');
      setTracks([]);
      return;
    }
    fetchTracks();
  }, [currentUser, includeAlbumTracks]);

  const fetchTracks = async () => {
    if (!currentUser) {
      setError('User not authenticated to fetch tracks.');
      setIsLoading(false);
      setTracks([]);
      return;
    }
    const seq = ++fetchSeq.current;
    const firstLoad = isLoading;
    try {
      // 添加includeAlbum参数
      const url = `/api/tracks?includeAlbum=${includeAlbumTracks}`;
      const response = await fetch(url, {
        headers: {
          'Content-Type': 'application/json'
        }
      });

      if (!response.ok) {
        let errorData;
        try {
          errorData = await response.json();
        } catch (e) {
          errorData = { error: response.statusText }; 
        }
        throw new Error(errorData.error || `HTTP error ${response.status}`);
      }

      let fetchedTracks: Track[] = await response.json();
      
      fetchedTracks = fetchedTracks.map(track => ({
        ...track,
        coverArtPath: track.coverArtPath === "" ? undefined : track.coverArtPath,
      }));
      if (seq !== fetchSeq.current) return;
      setTracks(fetchedTracks);
      setError(null);
    } catch (err: any) {
      if (seq !== fetchSeq.current) return;
      console.error("Failed to fetch tracks:", err);
      if (firstLoad) {
        setError(err.message || 'Failed to load tracks. Please try again later.');
      } else {
        addToast({ type: 'error', message: '刷新曲库失败，列表可能不是最新的', duration: 3000 });
      }
    } finally {
      if (seq === fetchSeq.current) setIsLoading(false);
    }
  };

  // 删除单个歌曲
  const handleDeleteTrack = useCallback(async (trackId: number | string) => {
    if (!window.confirm('确定要删除这首歌曲吗？')) {
      return;
    }
    const deleted = await deleteTrack(trackId);
    addToast({
      message: deleted ? '歌曲已删除' : '删除失败',
      type: deleted ? 'success' : 'error',
      duration: 3000,
    });
    if (!deleted) return;
    // 服务端删曲目时已把它从播放列表里删掉（cache.PurgeFromPlaylist）：重取，面板与下一首不再有它
    fetchTracks();
    refreshPlaylist();
  }, [addToast, fetchTracks, refreshPlaylist]);

  // 交给 memo 卡片的删除回调：身份不变，调用时执行最新的 handleDeleteTrack（它随 fetchTracks、refreshPlaylist 每次渲染都换身份）
  const deleteOne = useStableCallback(handleDeleteTrack);

  // 批量删除歌曲
  const handleBatchDelete = useCallback(async () => {
    if (selectedItems.length === 0) return;

    if (!window.confirm(`确定要删除选中的 ${selectedItems.length} 首歌曲吗？`)) {
      return;
    }

    // 逐首删除：服务端每删一首都要改写主人的播放列表，同时发出去会互相冲突，重试用完的那首会留在播放列表里
    let successCount = 0;
    for (const track of selectedItems) {
      if (await deleteTrack(track.id)) successCount++;
    }
    const failCount = selectedItems.length - successCount;

    if (successCount > 0) {
      addToast({
        message: `成功删除 ${successCount} 首歌曲${failCount > 0 ? `，失败 ${failCount} 首` : ''}`,
        type: successCount > failCount ? 'success' : 'warning',
        duration: 3000,
      });
      exitSelectMode();
      fetchTracks();
      refreshPlaylist();
    } else {
      addToast({
        message: '删除失败',
        type: 'error',
        duration: 3000,
      });
    }
  }, [selectedItems, exitSelectMode, addToast, fetchTracks, refreshPlaylist]);

  if (isLoading) {
    return <div className="min-h-[calc(100vh-150px)] flex items-center justify-center p-4 text-cyber-primary text-xl">Loading music library...</div>;
  }

  if (error) {
    return (
      <div className="min-h-[calc(100vh-150px)] flex flex-col items-center justify-center p-4 text-cyber-red">
        <AlertTriangle className="h-12 w-12 mb-4" />
        <p className="text-xl">{error}</p>
      </div>
    );
  }

  return (
    <div className="container mx-auto p-4 min-h-[calc(100vh-100px)] pb-32 max-w-7xl">
      <header className="my-8 text-center">
        <h1 className="text-5xl font-bold text-cyber-primary animate-pulse">Music Matrix</h1>
        <p className="text-cyber-secondary mt-2">Your digital soundscape awaits.</p>
      </header>

      <div className="flex justify-between items-center mb-6">
        <div className="flex items-center space-x-4">
          {currentUser && (
            <>
              <button
                onClick={() => setIncludeAlbumTracks(!includeAlbumTracks)}
                className={`flex items-center ${includeAlbumTracks ? 'bg-cyber-primary text-cyber-bg-darker' : 'bg-cyber-bg-darker text-cyber-secondary'} hover:bg-cyber-hover-secondary font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300 hover:scale-105 focus:outline-none focus:ring-2 ring-offset-2 ring-offset-cyber-bg ring-cyber-primary`}
                title={includeAlbumTracks ? '隐藏专辑歌曲' : '显示专辑歌曲'}
              >
                <Filter className="mr-2 h-5 w-5" />
                {includeAlbumTracks ? '包含专辑' : '仅Library'}
              </button>
            </>
          )}
          {currentUser && tracks.length > 0 && (
            <>
              <button
                onClick={selection.toggleSelectMode}
                className={`flex items-center ${isSelectMode ? 'bg-cyber-primary text-cyber-bg-darker' : 'bg-cyber-bg-darker text-cyber-secondary'} hover:bg-cyber-hover-secondary font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300 hover:scale-105 focus:outline-none focus:ring-2 ring-offset-2 ring-offset-cyber-bg ring-cyber-primary`}
              >
                {isSelectMode ? <Check className="mr-2 h-5 w-5" /> : <CheckSquare className="mr-2 h-5 w-5" />}
                {isSelectMode ? '取消选择' : '批量操作'}
              </button>
              {isSelectMode && (
                <>
                  <button
                    onClick={selection.toggleSelectAll}
                    className="flex items-center bg-cyber-bg-darker text-cyber-secondary hover:bg-cyber-hover-secondary font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300"
                  >
                    {selection.allSelected ? '取消全选' : '全选'}
                  </button>
                  {selectedItems.length > 0 && (
                    <>
                      <button
                        onClick={selection.openBatchAddMenu}
                        disabled={selection.roomProgress !== null}
                        className="flex items-center bg-cyber-secondary text-cyber-bg-darker hover:bg-cyber-hover-secondary font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300 disabled:opacity-60 disabled:cursor-not-allowed"
                      >
                        <Plus className="mr-2 h-5 w-5" />
                        {selection.roomProgress
                          ? `加入房间中 ${selection.roomProgress.done}/${selection.roomProgress.total}`
                          : `添加 ${selectedItems.length} 首`}
                      </button>
                      <button
                        onClick={handleBatchDelete}
                        className="flex items-center bg-cyber-red text-white hover:bg-red-700 font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300"
                      >
                        <Trash2 className="mr-2 h-5 w-5" />
                        删除 {selectedItems.length} 首
                      </button>
                    </>
                  )}
                </>
              )}
            </>
          )}
        </div>

        <div className="flex items-center space-x-4">
          {currentUser && (
            <>
              <button
                onClick={() => setShowPlaylist(!showPlaylist)}
                className={`flex items-center ${showPlaylist ? 'bg-cyber-primary text-cyber-bg-darker' : 'bg-cyber-bg-darker text-cyber-secondary'} hover:bg-cyber-hover-secondary font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300 hover:scale-105 focus:outline-none focus:ring-2 ring-offset-2 ring-offset-cyber-bg ring-cyber-primary`}
              >
                <ListMusic className="mr-2 h-5 w-5" /> 播放列表
              </button>
              <button
                onClick={() => setShowUploadForm(!showUploadForm)}
                className="flex items-center bg-cyber-secondary hover:bg-cyber-hover-secondary text-cyber-bg-darker font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300 transform hover:scale-105 focus:outline-none focus:ring-2 ring-offset-2 ring-offset-cyber-bg ring-cyber-primary"
              >
                <UploadCloud className="mr-2 h-5 w-5" /> {showUploadForm ? '取消上传' : '上传音乐'}
              </button>
            </>
          )}
        </div>
      </div>

      {showUploadForm && currentUser && (
        <div className="fixed inset-0 bg-cyber-bg/80 backdrop-blur-sm flex items-center justify-center z-50">
          <div className="bg-cyber-bg-darker rounded-xl p-6 max-w-2xl w-full mx-4 shadow-2xl border border-cyber-secondary/30">
            <UploadForm 
              onUploadSuccess={() => {
                setShowUploadForm(false);
                fetchTracks();
              }}
              onCancel={() => setShowUploadForm(false)}
            />
          </div>
        </div>
      )}

      <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5 gap-4">
        {tracks.length === 0 && !isLoading && (
          <p className="col-span-full text-center text-cyber-muted text-lg py-12">
            Your music library is currently empty. Try uploading some tracks!
          </p>
        )}

        {tracks.map((track) => {
          // 按来源与 ID 判断：只比 ID 时，正在放的网易云歌曲 N 会点亮曲库里的本地歌 N
          const isCurrent = sameStream(playerState.currentTrack, track);
          return (
            <LibraryTrackCard
              key={track.id}
              track={track}
              isCurrent={isCurrent}
              isPlaying={isCurrent && playerState.isPlaying}
              isSelectMode={isSelectMode}
              isChecked={selection.isSelected(track)}
              onPlay={playOrToggle}
              onToggleChecked={selection.toggleSelected}
              onAdd={selection.openAddMenu}
              onDelete={deleteOne}
            />
          );
        })}
      </div>

      {/* 添加目标选择菜单 */}
      <AddToTargetMenu {...selection.menuProps} />
    </div>
  );
};

export default MusicLibraryView;