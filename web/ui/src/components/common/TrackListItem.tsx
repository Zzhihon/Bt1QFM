import React, { useState } from 'react';
import { Track } from '../../types';
import { ListMinus, Music2, PlayCircle, PauseCircle, Plus } from 'lucide-react';
import { usePlayer } from '../../contexts/PlayerContext';
import { sameStream } from '../../utils/stream';

interface TrackListItemProps {
  track: Track;
  // 专辑页传入：把歌移出专辑（DELETE /api/albums/{id}/tracks/{trackId} 只删专辑里的这一项，曲目仍在曲库里）。
  // 原来按钮、确认框都写“删除歌曲”，用户以为歌删掉了
  onRemoveFromAlbum?: () => void;
}

const TrackListItem: React.FC<TrackListItemProps> = ({ track, onRemoveFromAlbum }) => {
  const { playerState, playOrToggle, addToPlaylist } = usePlayer();
  const [showConfirm, setShowConfirm] = useState(false);

  // 判断是否在播放列表中
  const inPlaylist = playerState.playlist.some((item) => sameStream(item, track));
  // 判断是否当前选中（不管是否正在播放）
  const isSelected = sameStream(playerState.currentTrack, track);
  // 判断是否当前播放
  const isPlaying = isSelected && playerState.isPlaying;

  const handlePlay = () => playOrToggle(track);

  const handleRemoveClick = (e: React.MouseEvent) => {
    e.stopPropagation();
    setShowConfirm(true);
  };

  const handleConfirmRemove = (e: React.MouseEvent) => {
    e.stopPropagation();
    setShowConfirm(false);
    onRemoveFromAlbum?.();
  };

  const handleCancelRemove = (e: React.MouseEvent) => {
    e.stopPropagation();
    setShowConfirm(false);
  };

  return (
    <div
      className={`flex items-center justify-between p-3 bg-cyber-bg rounded hover:bg-cyber-hover-secondary transition-colors cursor-pointer ${isSelected ? 'ring-2 ring-cyber-primary' : ''}`}
      onClick={handlePlay}
    >
      <div className="flex items-center space-x-4 flex-1">
        {track.coverArtPath ? (
          <img
            loading="lazy"
            src={track.coverArtPath}
            alt={track.title}
            className="h-10 w-10 object-cover rounded"
          />
        ) : (
          <Music2 className="h-5 w-5 text-cyber-primary" />
        )}
        <div>
          <p className="text-cyber-secondary font-medium">{track.title}</p>
          <p className="text-sm text-cyber-muted">{track.artist || ''}</p>
        </div>
      </div>
      <div className="flex items-center space-x-2 ml-4">
        {/* 移出专辑的按钮放在操作区最左侧 */}
        {onRemoveFromAlbum && (
          <button
            className="p-2 rounded-full text-cyber-secondary hover:text-cyber-red transition-colors bg-cyber-bg-darker z-10 mr-3"
            onClick={handleRemoveClick}
            title="移出专辑"
          >
            <ListMinus className="h-5 w-5" />
          </button>
        )}
        {isPlaying ? (
          <PauseCircle className="h-6 w-6 text-cyber-primary mx-2" />
        ) : (
          <PlayCircle className="h-6 w-6 text-cyber-primary mx-2" />
        )}
        <button
          className={`p-2 rounded-full ${inPlaylist ? 'text-cyber-muted cursor-not-allowed' : 'text-cyber-secondary hover:text-cyber-primary'}`}
          disabled={inPlaylist}
          onClick={e => {
            e.stopPropagation();
            if (!inPlaylist) addToPlaylist(track);
          }}
          title={inPlaylist ? '已在播放列表' : '加入播放列表'}
        >
          <Plus className="h-5 w-5" />
        </button>
      </div>
      {/* 确认弹窗 */}
      {showConfirm && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black bg-opacity-40">
          <div className="bg-cyber-bg-darker p-6 rounded-lg shadow-lg flex flex-col items-center">
            <p className="text-cyber-secondary mb-4">把《{track.title}》移出专辑？歌曲仍留在曲库里</p>
            <div className="flex space-x-4">
              <button
                className="px-4 py-2 bg-cyber-primary text-cyber-bg-darker rounded hover:bg-cyber-hover-primary"
                onClick={handleConfirmRemove}
              >
                移出
              </button>
              <button
                className="px-4 py-2 bg-cyber-bg text-cyber-secondary rounded hover:bg-cyber-hover-secondary"
                onClick={handleCancelRemove}
              >
                取消
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
};

export default TrackListItem;