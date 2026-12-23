// 网易云歌曲的元数据（歌手、专辑、封面、时长）只从这里取：按 ID 去重并缓存，一次请求至多 100 首
// （GET /api/netease/song/details）。播放列表、房间歌单、搜索结果与 Bot 推荐共用这一份缓存。
import { Track } from '../types';
import { getBackendUrl } from './backend';
import { trackStream } from './stream';

export interface SongMeta {
  artist: string;
  album: string;
  coverArtPath: string;
  durationMs: number; // 0 表示未知
}

interface SongDetail {
  id: number;
  name?: string;
  ar?: { name: string }[];
  al?: { name?: string; picUrl?: string };
  coverUrl?: string;
  dt?: number;
}

const BATCH_SIZE = 100; // 与后端 maxSongDetailIDs 一致

// 每个 ID 一个 Promise：查到的、查不到的（null）与正在查的都不再请求；请求失败的移出缓存，下次重试
const cache = new Map<string, Promise<SongMeta | null>>();

const toMeta = (detail: SongDetail): SongMeta => ({
  artist: (detail.ar || []).map((artist) => artist.name).join(', '),
  album: detail.al?.name || '',
  coverArtPath: detail.al?.picUrl || detail.coverUrl || '',
  durationMs: detail.dt || 0,
});

async function requestBatch(ids: string[]): Promise<Map<string, SongMeta>> {
  const response = await fetch(`${getBackendUrl()}/api/netease/song/details?ids=${ids.join(',')}`);
  if (!response.ok) {
    throw new Error(`HTTP ${response.status}`);
  }
  const body: { data: SongDetail[] } = await response.json();
  return new Map(body.data.map((detail) => [String(detail.id), toMeta(detail)]));
}

// 查询一批歌曲的元数据；查不到、请求失败或不是网易云 ID（非数字）的不在结果里。
// 非数字 ID 不发出去：后端对整批里任何一个非法 ID 都回 400，会连累同批的其他歌
export async function getSongMeta(ids: Array<string | number>): Promise<Map<string, SongMeta>> {
  const unique = [...new Set(ids.map(String))].filter((id) => /^\d+$/.test(id));
  const missing = unique.filter((id) => !cache.has(id));
  for (let i = 0; i < missing.length; i += BATCH_SIZE) {
    const chunk = missing.slice(i, i + BATCH_SIZE);
    const batch = requestBatch(chunk).catch((error) => {
      console.warn('获取歌曲详情失败:', error);
      chunk.forEach((id) => cache.delete(id));
      return null;
    });
    chunk.forEach((id) => cache.set(id, batch.then((found) => found?.get(id) ?? null)));
  }

  const result = new Map<string, SongMeta>();
  for (const id of unique) {
    const meta = await cache.get(id);
    if (meta) result.set(id, meta);
  }
  return result;
}

// 网易云歌曲的 ID（与播放地址同样由 trackStream 判断来源）；本地歌曲为 null
export const neteaseIdOf = (track: Pick<Track, 'id' | 'trackId' | 'neteaseId' | 'source'>): string | null => {
  const stream = trackStream(track);
  return stream?.source === 'netease' ? stream.id : null;
};

// 网易云歌曲缺封面或歌手（后端的歌单接口不返回网易云歌曲的封面）
export const lacksSongMeta = (track: Track): boolean =>
  !!neteaseIdOf(track)
  && (!track.coverArtPath || !track.artist || track.artist === 'Unknown Artist' || track.artist === '未知艺术家');

// 用元数据补全歌手、专辑与封面（标题保持调用方给的）；元数据里为空的字段保留原值。
// 没有任何变化时返回原对象（调用方据此判断要不要更新状态）
export function withSongMeta<T extends Track>(track: T, meta: SongMeta | undefined): T {
  if (!meta) return track;
  const next = {
    artist: meta.artist || track.artist,
    album: meta.album || track.album,
    coverArtPath: meta.coverArtPath || track.coverArtPath,
  };
  const unchanged = next.artist === track.artist && next.album === track.album && next.coverArtPath === track.coverArtPath;
  return unchanged ? track : { ...track, ...next };
}
