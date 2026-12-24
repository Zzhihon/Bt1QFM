// 时长与播放进度统一写成 m:ss。入参是秒；网易云接口、搜索卡片给的是毫秒，调用方先除以 1000。
// 房间歌单的 duration 是秒（与后端 cache.PlaylistItem 一致），切歌、房主上报里的 duration 是毫秒。
export function formatDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return '0:00';
  const total = Math.floor(seconds);
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
}
