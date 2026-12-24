// 流 URL 约定 "/streams/[netease/]<id>/playlist.m3u8"：与后端 model.StreamKey 一致，前端只在这里拼与解析。
// 这些 URL 也被后端写进数据库与房间消息，格式不能改。房间歌单 songId 的解析与转换也只在这里。
//
// 一首歌的流只由它的来源与 ID 决定（trackStream）：播放、刷新后恢复、房主上报都从这里派生，
// 不把接口里另带的地址字段当作播放地址。后端曲库与专辑接口的 hlsPlaylistPath 取自数据库，
// 本地曲目存的是按文件名拼的 "/static/streams/<文件名>/playlist.m3u8"，而流按曲目 ID 存放，两者对不上。
// 房间消息的 hlsUrl 是例外：消息的 songId 不带来源，只能从 hlsUrl 解析出来源与 ID（roomSongToTrack）。
import type { RoomPlaylistItem, Track } from '../types';

type StreamSource = 'netease' | 'local';

interface StreamRef {
  source: StreamSource;
  id: string;
}

/** 一首歌的 HLS 播放列表 URL（相对路径，与页面同源：生产环境由 nginx 转给后端） */
export const streamPlaylistUrl = (source: StreamSource, id: string | number): string =>
  source === 'netease' ? `/streams/netease/${id}/playlist.m3u8` : `/streams/${id}/playlist.m3u8`;

const PLAYLIST_URL = /^\/streams\/(?:(netease)\/)?([^/]+)\/playlist\.m3u8$/;

/** streamPlaylistUrl 的逆运算；不是流的播放列表 URL 时返回 null */
const parseStreamUrl = (url: string): StreamRef | null => {
  const match = PLAYLIST_URL.exec(url);
  return match ? { source: match[1] ? 'netease' : 'local', id: match[2] } : null;
};

type StreamFields = Pick<Track, 'id' | 'trackId' | 'neteaseId' | 'source'>;

/**
 * 一首歌的流：网易云歌曲（有 neteaseId，或 source 为 "netease"）按网易云 ID，其余都是本地曲目。
 * ID 视来源在不同字段里：后端歌单接口的本地曲目只有 trackId、网易云歌曲只有 neteaseId；
 * 曲库与专辑接口的 source 是 "library" / "album"，都是本地曲目。没有任何 ID 时返回 null。
 */
export const trackStream = (track: StreamFields): StreamRef | null => {
  const id = track.id || track.trackId || track.neteaseId;
  if (track.neteaseId || (track.source === 'netease' && id)) {
    return { source: 'netease', id: String(track.neteaseId || id) };
  }
  return id ? { source: 'local', id: String(id) } : null;
};

/** 一首歌的网易云 ID：歌词、歌词页只有网易云歌曲有。本地曲目返回 null（它的 ID 与同号的网易云歌曲无关） */
export const neteaseSongId = (track: StreamFields | null | undefined): string | null => {
  const stream = track && trackStream(track);
  return stream?.source === 'netease' ? stream.id : null;
};

/** 个人播放列表接口里指定一首歌的查询参数：本地曲目是 trackId，网易云歌曲是 neteaseId（与服务端 streamFromQuery 对应） */
export const playlistStreamQuery = (stream: StreamRef): string =>
  `${stream.source === 'netease' ? 'neteaseId' : 'trackId'}=${encodeURIComponent(stream.id)}`;

/** 一首歌的播放地址 */
export const trackStreamUrl = (track: StreamFields): string | null => {
  const stream = trackStream(track);
  return stream && streamPlaylistUrl(stream.source, stream.id);
};

/** 是否同一首歌：来源与 ID 都相同（同一首歌的 ID 在不同接口里放在不同字段）。任一方为空或没有 ID 时不是 */
export const sameStream = (a: StreamFields | null | undefined, b: StreamFields | null | undefined): boolean => {
  const url = a && trackStreamUrl(a);
  return !!url && !!b && url === trackStreamUrl(b);
};

/** 房间同步消息（master_report、song_change）里的 songId：不带来源前缀，来源由同一条消息的 hlsUrl 区分 */
export const roomSongIdOf = (track: Track | null | undefined): string => (track && trackStream(track)?.id) || '';

const streamTrack = <T extends Omit<Track, 'id' | 'neteaseId' | 'source'>>(stream: StreamRef, fields: T): T & Track => ({
  ...fields,
  id: stream.id,
  neteaseId: stream.source === 'netease' ? Number(stream.id) || undefined : undefined,
  source: stream.source,
});

/** 旧版本保存的歌（localStorage 的 playerState）带的地址字段 */
interface LegacyStreamFields {
  hlsPlaylistUrl?: string;
  hlsPlaylistPath?: string;
  url?: string;
  filePath?: string;
}

/**
 * 读取旧版本保存的歌。旧版刷新后按 hlsPlaylistUrl 恢复；而旧版房间听众把同步来的本地歌也标成网易云
 * （neteaseId 与 source），只有 hlsPlaylistUrl 是对的。能解析时按它改写来源与 ID，地址字段一律去掉。
 */
export const fromSavedTrack = (saved: Track & LegacyStreamFields): Track => {
  const { hlsPlaylistUrl, hlsPlaylistPath, url, filePath, ...track } = saved;
  const stream = hlsPlaylistUrl ? parseStreamUrl(hlsPlaylistUrl) : null;
  return stream ? streamTrack(stream, track) : track;
};

/**
 * 解析房间歌单的 songId。写入方用 "netease_<id>" / "local_<id>"；
 * 不带前缀的旧数据按网易云歌曲处理（与后端预热的解析一致）。
 */
export const parseRoomSongId = (songId: string): StreamRef => {
  if (songId.startsWith('local_')) return { source: 'local', id: songId.slice('local_'.length) };
  if (songId.startsWith('netease_')) return { source: 'netease', id: songId.slice('netease_'.length) };
  return { source: 'netease', id: songId };
};

/** 房间歌单条目 → 播放器的 Track（来源按 songId 前缀判断） */
export const roomItemToTrack = (item: RoomPlaylistItem): Track =>
  streamTrack(parseRoomSongId(item.songId), {
    title: item.name,
    artist: item.artist,
    album: '',
    coverArtPath: item.cover || '',
    position: item.position,
  });

/** 加进房间歌单的一首歌；位置、谁加的、何时加的由服务端填 */
type RoomSongInput = Omit<RoomPlaylistItem, 'position' | 'addedBy' | 'addedAt'>;

/**
 * 播放器的 Track → 加进房间歌单的歌（roomItemToTrack 的逆运算）：songId 带来源前缀；
 * 时长四舍五入为整秒：服务端是整数，本地曲目的时长带小数，原样发出整个请求会被拒绝。没有歌曲 ID 时返回 null
 */
export const trackToRoomSong = (track: Track): RoomSongInput | null => {
  const stream = trackStream(track);
  return stream && {
    songId: `${stream.source}_${stream.id}`,
    name: track.title,
    artist: track.artist || 'Unknown Artist',
    cover: track.coverArtPath || '',
    duration: Math.round(track.duration || 0),
    source: stream.source,
  };
};

/** 房主上报（master_sync）与切歌（song_change）消息里正在播放的歌 */
interface RoomSong {
  songId: string;
  songName: string;
  artist: string;
  cover?: string;
  hlsUrl?: string;
}

/**
 * 房间里正在播放的歌 → 播放器的 Track。来源与 ID 取自 hlsUrl（本地歌只能由它区分；
 * 旧版房主上报本地歌时 songId 是 "undefined"，hlsUrl 仍是对的），没有可解析的 hlsUrl 时按网易云歌曲的 songId。
 */
export const roomSongToTrack = (song: RoomSong): Track =>
  streamTrack((song.hlsUrl && parseStreamUrl(song.hlsUrl)) || { source: 'netease', id: song.songId }, {
    title: song.songName,
    artist: song.artist,
    album: '',
    coverArtPath: song.cover || '',
    position: 0,
  });
