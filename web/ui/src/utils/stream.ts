// 流 URL 约定 "/streams/[netease/]<id>/playlist.m3u8"：与后端 model.StreamKey 一致，前端只在这里拼。
// 这些 URL 也被后端写进数据库与房间消息，格式不能改。房间歌单 songId 的解析与转换也只在这里。
import type { RoomPlaylistItem, Track } from '../types';

export type StreamSource = 'netease' | 'local';

/** 一首歌的 HLS 播放列表 URL（相对路径） */
export const streamPlaylistUrl = (source: StreamSource, id: string | number): string =>
  source === 'netease' ? `/streams/netease/${id}/playlist.m3u8` : `/streams/${id}/playlist.m3u8`;

/**
 * 解析房间歌单的 songId。写入方用 "netease_<id>" / "local_<id>"；
 * 不带前缀的旧数据按网易云歌曲处理（与后端预热的解析一致）。
 */
export const parseRoomSongId = (songId: string): { source: StreamSource; id: string } => {
  if (songId.startsWith('local_')) return { source: 'local', id: songId.slice('local_'.length) };
  if (songId.startsWith('netease_')) return { source: 'netease', id: songId.slice('netease_'.length) };
  return { source: 'netease', id: songId };
};

/** 房间歌单条目 → 播放器的 Track（来源按 songId 前缀判断） */
export const roomItemToTrack = (item: RoomPlaylistItem): Track => {
  const { source, id } = parseRoomSongId(item.songId);
  return {
    id,
    neteaseId: source === 'local' ? undefined : Number(id) || undefined,
    title: item.name,
    artist: item.artist,
    album: '',
    coverArtPath: item.cover || '',
    hlsPlaylistUrl: streamPlaylistUrl(source, id),
    position: item.position,
    source,
  };
};
