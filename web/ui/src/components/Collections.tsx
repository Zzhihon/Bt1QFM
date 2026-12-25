import React, { useState, useEffect, useCallback } from 'react';
import {
  Music, User, ChevronRight, Play, Plus, Loader2,
  AlertCircle, Clock, Calendar, Users, Check, CheckSquare
} from 'lucide-react';
import { usePlayer } from '../contexts/PlayerContext';
import { useSelectAndAdd } from '../hooks/useSelectAndAdd';
import { useAuth } from '../contexts/AuthContext';
import AddToTargetMenu from './common/AddToTargetMenu';
import { Track } from '../types';
import { formatDuration } from '../utils/duration';
import { nullableText } from '../utils/nullableText';
import { isNeteaseBound } from '../utils/userFields';

interface NeteasePlaylist {
  id: number;
  name: string;
  description: string | null;
  coverImgUrl: string;
  trackCount: number;
  playCount: number;
  creator: {
    nickname: string;
    avatarUrl: string;
  };
  createTime: number;
  updateTime: number;
}

interface NeteaseSong {
  id: number;
  name: string;
  ar: Array<{
    id: number;
    name: string;
  }>;
  al: {
    id: number;
    name: string;
    picUrl: string;
  };
  dt: number; // 歌曲时长（毫秒）
  // 添加新的字段以支持完整的API响应
  mainTitle?: string | null;
  additionalTitle?: string | null;
  alia?: string[];
  pop?: number;
  fee?: number;
  mv?: number;
}

interface PlaylistDetail {
  playlist: {
    id: number;
    name: string;
    description: string | null;
    coverImgUrl: string;
    trackCount: number;
    creator: {
      nickname: string;
      avatarUrl: string;
    };
    createTime?: number;
    updateTime?: number;
    tracks: NeteaseSong[];
  };
}

// 歌单里的一首网易云歌曲转成播放器的歌曲：播放、加入播放列表与房间歌单共用
const neteaseSongToTrack = (song: NeteaseSong): Track => {
  const songTitle = song.mainTitle || song.name;
  const fullTitle = song.additionalTitle ? `${songTitle} ${song.additionalTitle}` : songTitle;

  return {
    id: song.id,
    neteaseId: song.id,
    position: 0, // 默认位置，添加到播放列表时会被更新
    title: fullTitle,
    artist: song.ar?.map(a => a.name).join(', ') || 'Unknown Artist',
    album: song.al?.name || 'Unknown Album',
    coverArtPath: song.al?.picUrl || '',
    duration: Math.floor((song.dt || 0) / 1000),
    source: 'netease' as const,
  };
};

interface CollectionSongRowProps {
  song: NeteaseSong;
  index: number;
  isSelectMode: boolean;
  isChecked: boolean;
  isLoading: boolean; // 点了播放、还在加载
  onPlay: (song: NeteaseSong) => void;
  onToggleChecked: (song: NeteaseSong) => void;
  onAdd: (e: React.MouseEvent<HTMLElement>, song: NeteaseSong) => void;
}

// 歌单里的一首歌。memo 且只收布尔值与身份不变的回调：收藏页消费 PlayerContext，播放器任何状态变化都重渲染收藏页，
// 原来写在 map 里时每一行跟着重渲染（300 首的歌单暂停一次渲染 3682 个组件）
const CollectionSongRow = React.memo(function CollectionSongRow({
  song, index, isSelectMode, isChecked, isLoading, onPlay, onToggleChecked, onAdd,
}: CollectionSongRowProps) {
  const songTitle = song.mainTitle || song.name;
  const fullTitle = song.additionalTitle ? `${songTitle} ${song.additionalTitle}` : songTitle;
  return (
    <div
      className={`flex items-center px-6 py-4 hover:bg-cyber-bg transition-colors group ${isChecked ? 'bg-cyber-bg/50' : ''} ${isSelectMode ? 'cursor-pointer' : ''}`}
      onClick={isSelectMode ? () => onToggleChecked(song) : undefined}
    >
      {/* 复选框 */}
      {isSelectMode && (
        <div className="w-10 flex-shrink-0">
          <div className={`w-5 h-5 rounded-md border-2 flex items-center justify-center transition-all ${isChecked ? 'bg-cyber-primary border-cyber-primary' : 'bg-cyber-bg/80 border-cyber-secondary'}`}>
            {isChecked && <Check className="h-3 w-3 text-cyber-bg-darker" />}
          </div>
        </div>
      )}

      <div className="w-12 text-center text-cyber-secondary text-sm">
        {!isSelectMode && (
          <>
            <span className="group-hover:hidden">{index + 1}</span>
            <button
              onClick={(e) => {
                e.stopPropagation();
                onPlay(song);
              }}
              className="hidden group-hover:block p-1 text-cyber-primary hover:text-cyber-hover-primary transition-colors"
              disabled={isLoading}
            >
              {isLoading ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Play className="h-4 w-4" />
              )}
            </button>
          </>
        )}
        {isSelectMode && <span>{index + 1}</span>}
      </div>

      <div className="w-16 h-16 rounded-lg mr-4 overflow-hidden flex-shrink-0 shadow-sm">
        <img
          loading="lazy"
          src={song.al?.picUrl || ''}
          alt={song.al?.name || 'Unknown Album'}
          className="w-full h-full object-cover"
          onError={(e) => {
            e.currentTarget.style.display = 'none';
          }}
        />
      </div>

      <div className="flex-1 min-w-0 pr-4">
        <div className="text-cyber-primary font-medium truncate text-base mb-1">
          {fullTitle}
        </div>
        <div className="text-cyber-secondary text-sm truncate mb-1">
          {song.ar?.map(a => a.name).join(', ') || 'Unknown Artist'}
        </div>
        <div className="text-cyber-secondary text-xs truncate">
          专辑: {song.al?.name || 'Unknown Album'}
        </div>
        {/* 显示别名信息 */}
        {song.alia && song.alia.length > 0 && (
          <div className="text-cyber-secondary text-xs truncate mt-1 opacity-75">
            别名: {song.alia.join(' · ')}
          </div>
        )}
      </div>

      <div className="w-20 text-center text-cyber-secondary text-sm">
        {formatDuration((song.dt || 0) / 1000)}
      </div>

      <div className="w-24 flex items-center justify-center space-x-2">
        {!isSelectMode && (
          <>
            <button
              onClick={(e) => {
                e.stopPropagation();
                onPlay(song);
              }}
              className="p-2 text-cyber-secondary hover:text-cyber-primary transition-colors opacity-0 group-hover:opacity-100"
              title="播放"
              disabled={isLoading}
            >
              {isLoading ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Play className="h-4 w-4" />
              )}
            </button>
            <button
              onClick={(e) => onAdd(e, song)}
              className="p-2 text-cyber-secondary hover:text-cyber-primary transition-colors opacity-0 group-hover:opacity-100"
              title="添加到..."
            >
              <Plus className="h-4 w-4" />
            </button>
          </>
        )}
      </div>
    </div>
  );
});

const Collections: React.FC = () => {
  const [playlists, setPlaylists] = useState<NeteasePlaylist[]>([]);
  const [selectedPlaylist, setSelectedPlaylist] = useState<PlaylistDetail | null>(null);
  const [loading, setLoading] = useState(false);
  // 失败的请求：说明与重发它的办法。“重试”重发失败的那一个：原来一律重取歌单列表，打开歌单详情失败后点重试只回到列表
  // 错误页：retry 重发失败的那个请求；back 只在打开歌单详情失败时有，回到已经取到的歌单列表
  const [error, setError] = useState<{ message: string; retry: () => void; back?: () => void } | null>(null);
  const [retryingTrack, setRetryingTrack] = useState<number | null>(null);
  const [addingAll, setAddingAll] = useState(false); // “添加全部”逐首请求期间禁用按钮，几百首要好几秒

  const { addTracksToPlaylist, playTrack } = usePlayer();
  // 多选与“加到…”菜单
  const selection = useSelectAndAdd({
    items: selectedPlaylist?.playlist.tracks ?? [],
    idOf: (song: NeteaseSong) => song.id,
    toTrack: neteaseSongToTrack,
  });
  const { isSelectMode, selectedItems, exitSelectMode } = selection;
  const { currentUser, refreshUser } = useAuth();
  // 绑定的网易云账号读 currentUser（与个人资料页同一份，改完立即生效）
  const neteaseUsername = nullableText(currentUser?.neteaseUsername, '');
  const neteaseUID = nullableText(currentUser?.neteaseUID, '');
  const neteaseBound = isNeteaseBound(currentUser);

  // 通过用户名获取UID
  const getUserIdByNickname = useCallback(async (nickname: string): Promise<string | null> => {
    try {
      const response = await fetch(`/api/netease/get/userids?nicknames=${encodeURIComponent(nickname)}`);
      const data = await response.json();
      
      if (data.success && data.data && data.data[nickname]) {
        return data.data[nickname].toString();
      }
      
      return null;
    } catch (error) {
      console.error('获取用户ID失败:', error);
      return null;
    }
  }, []);

  // 获取用户歌单
  const fetchUserPlaylists = useCallback(async () => {
    const fail = (message: string) => setError({ message, retry: () => void fetchUserPlaylists() });
    if (!neteaseBound) {
      fail('请先在个人资料中绑定网易云账号');
      return;
    }

    setLoading(true);
    setError(null);

    try {
      let uid = neteaseUID;

      // 如果没有UID，通过用户名获取
      if (!uid && neteaseUsername) {
        uid = await getUserIdByNickname(neteaseUsername) || '';
        if (!uid) {
          fail('无法找到该网易云用户，请检查用户名是否正确');
          setLoading(false);
          return;
        }
      }

      // 上游失败时服务端回 500 纯文本，不是 JSON：先看状态码，免得解析失败后提示成网络问题
      const response = await fetch(`/api/netease/user/playlist?uid=${uid}`);
      const data = response.ok ? await response.json() : null;

      if (data?.success && data.data.playlist) {
        setPlaylists(data.data.playlist);
      } else {
        fail('获取歌单失败');
      }
    } catch (error) {
      console.error('获取歌单失败:', error);
      fail('获取歌单失败，请检查网络连接');
    } finally {
      setLoading(false);
    }
  }, [neteaseBound, neteaseUsername, neteaseUID, getUserIdByNickname]);

  // 获取歌单详情。上游失败时服务端回 500 纯文本：先看状态码（原来直接 json()，解析失败后提示成网络问题）
  const fetchPlaylistDetail = useCallback(async (playlistId: number) => {
    // 详情一直失败（私密或已删除的歌单）时只能重试的话就回不到列表：另给“返回歌单列表”
    const fail = (message: string) => setError({ message, retry: () => void fetchPlaylistDetail(playlistId), back: () => setError(null) });
    setLoading(true);
    setError(null);

    try {
      const response = await fetch(`/api/netease/playlist/detail?id=${playlistId}`);
      const data = response.ok ? await response.json() : null;

      if (data?.success && data.data?.playlist) {
        // 确保tracks字段存在且为数组
        if (!data.data.playlist.tracks) {
          data.data.playlist.tracks = [];
        }
        setSelectedPlaylist(data.data);
      } else {
        fail('获取歌单详情失败');
      }
    } catch (error) {
      console.error('获取歌单详情失败:', error);
      fail('获取歌单详情失败，请检查网络连接');
    } finally {
      setLoading(false);
    }
  }, []);

  // 格式化播放次数
  const formatPlayCount = (count: number) => {
    if (count >= 100000000) {
      return (count / 100000000).toFixed(1) + '亿';
    } else if (count >= 10000) {
      return (count / 10000).toFixed(1) + '万';
    }
    return count.toString();
  };

  // 格式化日期
  const formatDate = (timestamp: number) => {
    return new Date(timestamp).toLocaleDateString('zh-CN');
  };

  // 播放单首歌曲：能否播放由 playTrack 判断（失败时它会提示），这里只负责按钮的加载状态
  const handlePlaySong = useCallback(async (song: NeteaseSong) => {
    setRetryingTrack(song.id);
    try {
      await playTrack(neteaseSongToTrack(song));
    } finally {
      setRetryingTrack(null);
    }
  }, [playTrack]);

  // 添加整个歌单到播放列表：一批加入，只重取一次播放列表、只提示一次
  const handleAddPlaylistToQueue = async () => {
    if (!selectedPlaylist || addingAll) return;
    setAddingAll(true);
    try {
      await addTracksToPlaylist(selectedPlaylist.playlist.tracks.map(neteaseSongToTrack));
    } finally {
      setAddingAll(false);
    }
  };

  // 打开时取一次最新资料
  useEffect(() => {
    refreshUser();
  }, [refreshUser]);

  // 切换歌单时重置选择状态
  useEffect(() => {
    exitSelectMode();
  }, [selectedPlaylist, exitSelectMode]);

  useEffect(() => {
    if (neteaseBound) {
      fetchUserPlaylists();
    }
  }, [neteaseBound, fetchUserPlaylists]);

  if (loading) {
    return (
      <div className="flex items-center justify-center min-h-screen">
        <Loader2 className="h-8 w-8 animate-spin text-cyber-primary" />
      </div>
    );
  }

  if (error) {
    return (
      <div className="flex flex-col items-center justify-center min-h-screen text-center">
        <AlertCircle className="h-16 w-16 text-cyber-red mb-4" />
        <p className="text-cyber-red mb-4">{error.message}</p>
        <div className="flex gap-3">
          {error.back && (
            <button
              onClick={error.back}
              className="px-4 py-2 border border-cyber-secondary/50 text-cyber-secondary rounded hover:text-cyber-primary hover:border-cyber-primary transition-colors"
            >
              返回歌单列表
            </button>
          )}
          <button
            onClick={error.retry}
            className="px-4 py-2 bg-cyber-primary text-cyber-bg-darker rounded hover:bg-cyber-hover-primary transition-colors"
          >
            重试
          </button>
        </div>
      </div>
    );
  }

  if (selectedPlaylist) {
    return (
      <div className="p-6 min-h-screen">
        {/* 返回按钮 */}
        <button 
          onClick={() => setSelectedPlaylist(null)}
          className="mb-6 flex items-center text-cyber-secondary hover:text-cyber-primary transition-colors"
        >
          <ChevronRight className="h-5 w-5 rotate-180 mr-2" />
          返回歌单列表
        </button>

        {/* 歌单信息 */}
        <div className="bg-cyber-bg-darker rounded-lg p-6 mb-6">
          <div className="flex flex-col lg:flex-row gap-6">
            <div className="flex-shrink-0">
              <img 
                src={selectedPlaylist.playlist.coverImgUrl}
                alt={selectedPlaylist.playlist.name}
                className="w-64 h-64 rounded-lg object-cover shadow-lg"
              />
            </div>
            <div className="flex-1 space-y-4">
              <div>
                <h1 className="text-3xl font-bold text-cyber-primary mb-2">
                  {selectedPlaylist.playlist.name}
                </h1>
                <div className="flex items-center text-cyber-secondary mb-3">
                  <User className="h-4 w-4 mr-2" />
                  <span className="text-lg">{selectedPlaylist.playlist.creator.nickname}</span>
                </div>
              </div>

              {/* 歌单统计信息 */}
              <div className="grid grid-cols-2 md:grid-cols-4 gap-4 py-4 border-y border-cyber-bg">
                <div className="text-center">
                  <div className="text-2xl font-bold text-cyber-primary">
                    {selectedPlaylist.playlist.trackCount}
                  </div>
                  <div className="text-sm text-cyber-secondary flex items-center justify-center">
                    <Music className="h-3 w-3 mr-1" />
                    歌曲
                  </div>
                </div>
                <div className="text-center">
                  <div className="text-2xl font-bold text-cyber-primary">
                    {Math.floor(selectedPlaylist.playlist.tracks.reduce((total, song) => total + (song.dt || 0), 0) / 60000)}
                  </div>
                  <div className="text-sm text-cyber-secondary flex items-center justify-center">
                    <Clock className="h-3 w-3 mr-1" />
                    分钟
                  </div>
                </div>
                {selectedPlaylist.playlist.createTime && (
                  <div className="text-center">
                    <div className="text-lg font-bold text-cyber-primary">
                      {formatDate(selectedPlaylist.playlist.createTime).split('/')[0]}
                    </div>
                    <div className="text-sm text-cyber-secondary flex items-center justify-center">
                      <Calendar className="h-3 w-3 mr-1" />
                      创建年份
                    </div>
                  </div>
                )}
                {selectedPlaylist.playlist.updateTime && (
                  <div className="text-center">
                    <div className="text-lg font-bold text-cyber-primary">
                      {formatDate(selectedPlaylist.playlist.updateTime)}
                    </div>
                    <div className="text-sm text-cyber-secondary">
                      最后更新
                    </div>
                  </div>
                )}
              </div>

              {/* 歌单描述 */}
              {selectedPlaylist.playlist.description && (
                <div className="bg-cyber-bg rounded-lg p-4">
                  <h3 className="text-cyber-primary font-semibold mb-2">简介</h3>
                  <p className="text-cyber-text text-sm leading-relaxed whitespace-pre-wrap">
                    {selectedPlaylist.playlist.description}
                  </p>
                </div>
              )}

              {/* 操作按钮 */}
              <div className="flex flex-wrap gap-3 pt-2">
                <button
                  onClick={handleAddPlaylistToQueue}
                  disabled={addingAll}
                  className="flex items-center px-6 py-3 bg-cyber-primary text-cyber-bg-darker rounded-lg hover:bg-cyber-hover-primary transition-colors font-medium disabled:opacity-60 disabled:cursor-wait"
                >
                  <Plus className="h-5 w-5 mr-2" />
                  {addingAll ? '正在添加…' : '添加全部到播放列表'}
                </button>
                <button 
                  onClick={() => handlePlaySong(selectedPlaylist.playlist.tracks[0])}
                  className="flex items-center px-6 py-3 bg-transparent border border-cyber-primary text-cyber-primary rounded-lg hover:bg-cyber-primary hover:text-cyber-bg-darker transition-colors font-medium"
                  disabled={!selectedPlaylist.playlist.tracks.length}
                >
                  <Play className="h-5 w-5 mr-2" />
                  播放全部
                </button>
              </div>
            </div>
          </div>
        </div>

        {/* 歌曲列表 */}
        <div className="bg-cyber-bg-darker rounded-lg overflow-hidden">
          <div className="p-6 border-b border-cyber-primary">
            <div className="flex items-center justify-between flex-wrap gap-4">
              <h2 className="text-xl font-semibold text-cyber-primary">
                歌曲列表
              </h2>
              <div className="flex items-center space-x-3">
                {/* 批量选择按钮组 */}
                <button
                  onClick={selection.toggleSelectMode}
                  className={`flex items-center ${isSelectMode ? 'bg-cyber-primary text-cyber-bg-darker' : 'bg-cyber-bg text-cyber-secondary'} hover:bg-cyber-hover-secondary font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300`}
                >
                  {isSelectMode ? <Check className="mr-2 h-4 w-4" /> : <CheckSquare className="mr-2 h-4 w-4" />}
                  {isSelectMode ? '取消选择' : '批量操作'}
                </button>
                {isSelectMode && (
                  <>
                    <button
                      onClick={selection.toggleSelectAll}
                      className="flex items-center bg-cyber-bg text-cyber-secondary hover:bg-cyber-hover-secondary font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300"
                    >
                      {selection.allSelected ? '取消全选' : '全选'}
                    </button>
                    {selectedItems.length > 0 && (
                      <button
                        onClick={selection.openBatchAddMenu}
                        disabled={selection.roomProgress !== null}
                        className="flex items-center bg-cyber-secondary text-cyber-bg-darker hover:bg-cyber-hover-secondary font-semibold py-2 px-4 rounded-lg shadow-md transition-all duration-300 disabled:opacity-60 disabled:cursor-not-allowed"
                      >
                        <Plus className="mr-2 h-4 w-4" />
                        {selection.roomProgress
                          ? `加入房间中 ${selection.roomProgress.done}/${selection.roomProgress.total}`
                          : `添加 ${selectedItems.length} 首`}
                      </button>
                    )}
                  </>
                )}
                <span className="text-cyber-secondary">
                  共 {selectedPlaylist.playlist.tracks?.length || 0} 首歌曲
                </span>
              </div>
            </div>
          </div>

          {/* 列表头部 */}
          <div className="px-6 py-3 bg-cyber-bg border-b border-cyber-bg text-cyber-secondary text-sm">
            <div className="flex items-center">
              {isSelectMode && <div className="w-10"></div>}
              <div className="w-12 text-center">#</div>
              <div className="w-16 mr-4"></div>
              <div className="flex-1">歌曲信息</div>
              <div className="w-20 text-center">时长</div>
              <div className="w-24 text-center">操作</div>
            </div>
          </div>

          {/* 歌曲列表内容 */}
          <div className="divide-y divide-cyber-bg">
            {selectedPlaylist.playlist.tracks && selectedPlaylist.playlist.tracks.length > 0 ? (
              selectedPlaylist.playlist.tracks.map((song, index) => (
                <CollectionSongRow
                  key={song.id}
                  song={song}
                  index={index}
                  isSelectMode={isSelectMode}
                  isChecked={selection.isSelected(song)}
                  isLoading={retryingTrack === song.id}
                  onPlay={handlePlaySong}
                  onToggleChecked={selection.toggleSelected}
                  onAdd={selection.openAddMenu}
                />
              ))
            ) : (
              <div className="p-12 text-center text-cyber-secondary">
                <Music className="h-12 w-12 mx-auto mb-4 opacity-50" />
                <p>该歌单暂无歌曲</p>
              </div>
            )}
          </div>
        </div>

        {/* 添加目标选择菜单 */}
        <AddToTargetMenu {...selection.menuProps} />
      </div>
    );
  }

  return (
    <div className="p-6">
      <div className="flex justify-between items-center mb-6">
        <h1 className="text-2xl font-bold text-cyber-primary">我的收藏</h1>
        <button 
          onClick={fetchUserPlaylists}
          className="px-4 py-2 bg-cyber-primary text-cyber-bg-darker rounded hover:bg-cyber-hover-primary transition-colors"
        >
          刷新
        </button>
      </div>

      {playlists.length === 0 ? (
        <div className="text-center py-12">
          <Music className="h-16 w-16 text-cyber-secondary mx-auto mb-4" />
          <p className="text-cyber-secondary">
            {neteaseBound
              ? '暂无歌单数据'
              : '请先在个人资料中绑定网易云账号'}
          </p>
        </div>
      ) : (
        <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-6">
          {playlists.map((playlist) => (
            <div 
              key={playlist.id}
              className="bg-cyber-bg-darker rounded-lg overflow-hidden hover:bg-cyber-bg transition-colors cursor-pointer"
              onClick={() => fetchPlaylistDetail(playlist.id)}
            >
              <div className="relative">
                <img 
                  loading="lazy"
                  src={playlist.coverImgUrl}
                  alt={playlist.name}
                  className="w-full h-48 object-cover"
                />
                <div className="absolute top-2 right-2 bg-black/60 text-white text-xs px-2 py-1 rounded flex items-center">
                  <Users className="h-3 w-3 mr-1" />
                  {formatPlayCount(playlist.playCount)}
                </div>
              </div>
              <div className="p-4">
                <h3 className="font-semibold text-cyber-primary mb-2 truncate">
                  {playlist.name}
                </h3>
                <p className="text-cyber-secondary text-sm mb-2 line-clamp-2">
                  {playlist.description || '暂无描述'}
                </p>
                <div className="flex items-center justify-between text-xs text-cyber-secondary">
                  <span className="flex items-center">
                    <Music className="h-3 w-3 mr-1" />
                    {playlist.trackCount}首
                  </span>
                  <span className="flex items-center">
                    <Calendar className="h-3 w-3 mr-1" />
                    {formatDate(playlist.updateTime)}
                  </span>
                </div>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
};

export default Collections;