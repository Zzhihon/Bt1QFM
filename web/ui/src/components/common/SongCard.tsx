import React from 'react';
import { Music2, PlayCircle, Plus, Clock } from 'lucide-react';
import { usePlayer } from '../../contexts/PlayerContext';
import { Track } from '../../types';
import { sameStream } from '../../utils/stream';
import { formatDuration } from '../../utils/duration';

// 搜歌卡片（后端 model.SongCard）：聊天助手、房间聊天的搜歌结果与房间聊天记录里都是这个形状
export interface SongCardData {
  id: string;
  name: string;
  artists: string[];
  album: string;
  duration: number; // 毫秒
  coverUrl: string;
  hlsUrl: string;
  source: string;
}

interface SongCardProps {
  song: SongCardData;
  compact?: boolean; // 紧凑模式，用于聊天消息中
  onPlay?: () => void;
  onAdd?: () => void;
}

// 卡片转成播放器的歌曲：播放与加入播放列表共用。流由来源与 ID 决定（trackStream），歌手按 songMeta 的写法用逗号连接
export const songCardToTrack = (card: SongCardData): Track => ({
  id: card.id,
  position: 0,
  title: card.name,
  artist: card.artists.join(', '),
  album: card.album,
  coverArtPath: card.coverUrl,
  duration: Math.floor(card.duration / 1000),
  source: card.source as 'netease' | 'local',
});

const SongCard: React.FC<SongCardProps> = ({ song, compact = false, onPlay, onAdd }) => {
  const { playerState, playTrack, addToPlaylist } = usePlayer();

  const track = songCardToTrack(song);
  const inPlaylist = playerState.playlist.some((item) => sameStream(item, track));
  const isCurrentTrack = sameStream(playerState.currentTrack, track);

  const handlePlay = () => {
    playTrack(track);
    onPlay?.();
  };

  const handleAdd = () => {
    if (!inPlaylist) {
      addToPlaylist(track);
      onAdd?.();
    }
  };

  if (compact) {
    // 紧凑模式：单行显示，用于聊天消息
    return (
      <div
        className={`flex items-center gap-3 p-2 rounded-lg bg-cyber-bg-darker/40 border border-cyber-secondary/20 hover:border-cyber-primary/40 transition-colors cursor-pointer ${
          isCurrentTrack ? 'ring-2 ring-cyber-primary' : ''
        }`}
        onClick={handlePlay}
      >
        {/* 封面 */}
        <div className="w-10 h-10 rounded overflow-hidden flex-shrink-0">
          {song.coverUrl ? (
            <img
              src={song.coverUrl}
              alt={song.name}
              className="w-full h-full object-cover"
            />
          ) : (
            <div className="w-full h-full bg-cyber-bg-darker flex items-center justify-center">
              <Music2 className="w-5 h-5 text-cyber-primary/50" />
            </div>
          )}
        </div>

        {/* 信息 */}
        <div className="flex-1 min-w-0">
          <p className="text-sm font-medium text-cyber-text truncate">{song.name}</p>
          <p className="text-xs text-cyber-secondary/70 truncate">{song.artists.join(' / ')}</p>
        </div>

        {/* 操作按钮 */}
        <div className="flex items-center gap-1 flex-shrink-0">
          <button
            onClick={(e) => {
              e.stopPropagation();
              handlePlay();
            }}
            className="p-1.5 rounded-full hover:bg-cyber-primary/20 text-cyber-primary transition-colors"
            title="播放"
          >
            <PlayCircle className="w-5 h-5" />
          </button>
          <button
            onClick={(e) => {
              e.stopPropagation();
              handleAdd();
            }}
            disabled={inPlaylist}
            className={`p-1.5 rounded-full transition-colors ${
              inPlaylist
                ? 'text-cyber-muted cursor-not-allowed'
                : 'hover:bg-cyber-secondary/20 text-cyber-secondary hover:text-cyber-primary'
            }`}
            title={inPlaylist ? '已在播放列表' : '添加到播放列表'}
          >
            <Plus className="w-4 h-4" />
          </button>
        </div>
      </div>
    );
  }

  // 标准模式：卡片显示
  return (
    <div
      className={`group relative overflow-hidden rounded-xl bg-cyber-bg-darker/50 border border-cyber-secondary/20 hover:border-cyber-primary/40 transition-all duration-300 cursor-pointer ${
        isCurrentTrack ? 'ring-2 ring-cyber-primary' : ''
      }`}
      onClick={handlePlay}
    >
      {/* 封面 */}
      <div className="relative aspect-square overflow-hidden">
        {song.coverUrl ? (
          <img
            src={song.coverUrl}
            alt={song.name}
            className="w-full h-full object-cover group-hover:scale-105 transition-transform duration-300"
          />
        ) : (
          <div className="w-full h-full bg-cyber-bg-darker flex items-center justify-center">
            <Music2 className="w-12 h-12 text-cyber-primary/30" />
          </div>
        )}

        {/* 悬浮播放按钮 */}
        <div className="absolute inset-0 bg-black/40 opacity-0 group-hover:opacity-100 transition-opacity flex items-center justify-center">
          <button
            onClick={(e) => {
              e.stopPropagation();
              handlePlay();
            }}
            className="p-3 rounded-full bg-cyber-primary text-cyber-bg hover:scale-110 transition-transform"
          >
            <PlayCircle className="w-8 h-8" />
          </button>
        </div>

        {/* 时长标签 */}
        <div className="absolute bottom-2 right-2 px-2 py-0.5 rounded bg-black/60 text-xs text-white flex items-center gap-1">
          <Clock className="w-3 h-3" />
          {formatDuration(song.duration / 1000)}
        </div>
      </div>

      {/* 信息 */}
      <div className="p-3">
        <p className="font-medium text-cyber-text truncate mb-1">{song.name}</p>
        <p className="text-sm text-cyber-secondary/70 truncate">{song.artists.join(' / ')}</p>
        {song.album && (
          <p className="text-xs text-cyber-secondary/50 truncate mt-1">{song.album}</p>
        )}
      </div>

      {/* 添加按钮 */}
      <button
        onClick={(e) => {
          e.stopPropagation();
          handleAdd();
        }}
        disabled={inPlaylist}
        className={`absolute top-2 right-2 p-1.5 rounded-full backdrop-blur-sm transition-all ${
          inPlaylist
            ? 'bg-cyber-muted/20 text-cyber-muted cursor-not-allowed'
            : 'bg-black/40 text-white hover:bg-cyber-primary hover:text-cyber-bg'
        }`}
        title={inPlaylist ? '已在播放列表' : '添加到播放列表'}
      >
        <Plus className="w-4 h-4" />
      </button>
    </div>
  );
};

export default SongCard;
