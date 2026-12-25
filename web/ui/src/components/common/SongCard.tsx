import React from 'react';
import { Music2, PauseCircle, PlayCircle, Plus } from 'lucide-react';
import { usePlayer } from '../../contexts/PlayerContext';
import { Track } from '../../types';
import { sameStream } from '../../utils/stream';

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

// 聊天助手消息里的一行歌曲卡片：点击播放，加号加入个人播放列表。
// 原来还有一个没人用的大卡片布局与 onPlay、onAdd 回调（唯一的调用方 ChatChannel 传 compact），已删除
const SongCard: React.FC<SongCardProps> = ({ song }) => {
  const { playerState, playOrToggle, addToPlaylist } = usePlayer();

  const track = songCardToTrack(song);
  const inPlaylist = playerState.playlist.some((item) => sameStream(item, track));
  const isCurrentTrack = sameStream(playerState.currentTrack, track);
  const isPlaying = isCurrentTrack && playerState.isPlaying; // 点它会暂停：按钮如实显示成暂停

  const handlePlay = () => playOrToggle(track);

  const handleAdd = () => {
    if (!inPlaylist) {
      addToPlaylist(track);
    }
  };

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
            loading="lazy"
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
          title={isPlaying ? '暂停' : '播放'}
        >
          {isPlaying ? <PauseCircle className="w-5 h-5" /> : <PlayCircle className="w-5 h-5" />}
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
};

export default SongCard;
