import React, { createContext, useContext, useState, useEffect, ReactNode, useCallback } from 'react';
import { Track, PlayMode, PlayerState, RoomPlaylistItem, RoomPlaylistPermissions, RoomPlaylistUpdate } from '../types';
import { useAuth } from './AuthContext';
import { type ToastInput, useToast } from './ToastContext';
import { fromSavedTrack, neteaseSongId, parseRoomSongId, playlistStreamQuery, roomItemToTrack, sameStream, streamPlaylistUrl, trackStream, trackStreamUrl } from '../utils/stream';
import { HlsAttachment } from '../utils/hls';
import { waitUntilPlayable } from '../utils/media';
import { PlayerProgress, PlayerProgressContext, createProgressStore } from './playerProgress';
import { SongMeta, getSongMeta, lacksSongMeta, withSongMeta } from '../utils/songMeta';
import { responseErrorMessage } from '../utils/http';

interface PlayerContextType {
  playerState: PlayerState;
  /** 播放一首歌：缺省从头开始、加载完即出声（见 PlayOptions）；返回是否开始播放（或按 autoplay: false 加载完成） */
  playTrack: (track: Track, options?: PlayOptions) => Promise<boolean>;
  togglePlayPause: () => void;
  /** 点一首歌：是当前歌就在放与暂停之间切换（暂停中从显示的进度继续），否则换成这首 */
  playOrToggle: (track: Track) => void;
  handleNext: () => void;
  handlePrevious: () => void;
  toggleMute: () => void;
  setVolume: (volume: number) => void;
  togglePlayMode: () => void;
  seekTo: (time: number) => void;
  /** 加入播放列表，返回是否加入了（已在列表里、失败时为 false；提示由这里给出） */
  addToPlaylist: (track: Track) => Promise<boolean>;
  /** 批量加入播放列表，返回加入了几首；已在列表里的跳过，只给一条汇总提示 */
  addTracksToPlaylist: (tracks: Track[]) => Promise<number>;
  removeFromPlaylist: (track: Track) => Promise<void>;
  clearPlaylist: () => Promise<void>;
  shufflePlaylist: () => Promise<void>;
  addAllTracksToPlaylist: () => Promise<void>;
  /** 重新取回个人播放列表：服务端在别处改过它时调用（曲库删除曲目时，服务端已把它从主人的播放列表里删掉）；正在放的歌被删掉时接着放下一首 */
  refreshPlaylist: () => Promise<void>;
  movePlaylistItem: (from: number, to: number) => Promise<void>; // 拖拽排序：把第 from 首移到第 to 首
  audioRef: React.RefObject<HTMLAudioElement>;
  isLoadingPlaylist: boolean;
  showPlaylist: boolean;
  setShowPlaylist: React.Dispatch<React.SetStateAction<boolean>>;
  pauseTrack: () => void;
  resumeTrack: () => void;
  // 播放器条的上一首/下一首是否可用：个人模式下列表至少两首；听歌模式下是房主或有切歌权限，且房间歌单非空
  canSkip: boolean;
  isListenMode: boolean; // 处于房间听歌模式：播放跟着房间，播放器面板不显示个人播放列表
  // 房间听歌模式：上一首/下一首与房主的自动下一首按房间歌单走。进入时保存个人播放状态，退出时恢复；重复调用无副作用
  enterRoomMode: () => void;
  exitRoomMode: () => void;
  // 播放房间歌单里的一首，并通知房间切歌（song_change）。权限与模式由调用方检查
  playRoomItem: (item: RoomPlaylistItem) => Promise<boolean>; // 与 playTrack 相同：返回是否开始播放，失败时已提示
}

// startAt：从第几秒开始。autoplay 为 false 时只加载到可以播放、不出声（听歌模式下按房主的暂停状态切歌）
interface PlayOptions {
  startAt?: number;
  autoplay?: boolean;
}

// 进行中的一次 playTrack。autoplay：加载完是否出声，加载期间由 resumeTrack / pauseTrack 改写；
// controller：作废这次加载时中止流地址探测与等待
interface PendingLoad {
  autoplay: boolean;
  controller: AbortController;
}

// 流地址探测（HEAD）每次请求的超时：后端首次生成网易云的流可能较慢，但连接挂住时不能让加载一直不结束
const PROBE_TIMEOUT_MS = 15000;
// 流还在准备时，后端每次请求最多等 12 秒，仍不能开播就回 503 并带 Retry-After
// （server/stream_handler.go 的 servePlaylistWhenPlayable）。按它给的间隔重试，从第一次探测起最多等这么久
const PROBE_TOTAL_MS = 60000;
const DEFAULT_RETRY_AFTER_S = 2;

// 等 ms 毫秒；signal 中止时提前拒绝（换歌、停止播放时不再等）
const abortableSleep = (ms: number, signal: AbortSignal): Promise<void> =>
  new Promise((resolve, reject) => {
    const onAbort = () => {
      clearTimeout(timer);
      reject(new Error('音频加载已取消'));
    };
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    if (signal.aborted) onAbort();
    else signal.addEventListener('abort', onAbort, { once: true });
  });

// 探测流地址：503（还在准备）时按 Retry-After 重试，其余结果原样返回；网络错误、超时与中止抛出。
// 单次请求超时会中止整个加载（controller），与原来一样按失败处理
async function probeStream(url: string, controller: AbortController): Promise<Response> {
  const deadline = Date.now() + PROBE_TOTAL_MS;
  for (;;) {
    let probe: Response;
    const timer = setTimeout(() => controller.abort(), PROBE_TIMEOUT_MS);
    try {
      probe = await fetch(url, { method: 'HEAD', signal: controller.signal });
    } catch (fetchError) {
      throw new Error(`无法访问音频流: ${fetchError instanceof Error ? fetchError.message : String(fetchError)}`);
    } finally {
      clearTimeout(timer);
    }
    const retryAfterMs = (Number(probe.headers.get('Retry-After')) || DEFAULT_RETRY_AFTER_S) * 1000;
    if (probe.status !== 503 || Date.now() + retryAfterMs > deadline) return probe;
    await abortableSleep(retryAfterMs, controller.signal);
  }
}

// 进入房间听歌模式时保存的个人播放状态，退出时恢复；进度取播放器显示的进度（音源没挂上时元素上的 currentTime 是 0）。
// 个人播放列表不在这里：playerState.playlist 始终就是它，听歌模式下照常增删、取回
interface PersonalSnapshot {
  track: Track | null;
  progress: PlayerProgress;
}

// 加入个人播放列表的一首歌在请求里的样子（单首 POST /api/playlist 的请求体，批量接口 items 里的一项）；
// 网易云歌曲用 meta 补全歌手、专辑与封面。没有歌曲 ID 时抛出原因
function playlistItemBody(track: Track, meta: Map<string, SongMeta>) {
  const neteaseId = neteaseSongId(track);
  const playlistTrack: Track = neteaseId
    ? { ...withSongMeta(track, meta.get(neteaseId)), neteaseId: Number(neteaseId) }
    : track;
  const stream = trackStream(playlistTrack);
  if (!stream) throw new Error(`《${track.title}》没有歌曲 ID，无法添加`);
  return {
    trackId: stream.source === 'local' ? Number(stream.id) : 0,
    neteaseId: stream.source === 'netease' ? Number(stream.id) : 0,
    title: playlistTrack.title,
    artist: playlistTrack.artist || '',
    album: playlistTrack.album || '',
    coverArtPath: playlistTrack.coverArtPath,
  };
}

// 一首歌加入的结果：新加的、服务端说已在列表里的（别的标签页刚加过、快速双击），或失败的原因
type PlaylistAddResult = 'added' | 'listed' | Error;

async function responseError(response: Response): Promise<Error> {
  return new Error(await responseErrorMessage(response, `HTTP error ${response.status}`));
}

// 单首 POST /api/playlist：只在后端还没有批量接口时用（见 postPlaylistItems）
async function postPlaylistItem(body: ReturnType<typeof playlistItemBody>): Promise<PlaylistAddResult> {
  const response = await fetch('/api/playlist', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!response.ok) return responseError(response);
  const result = await response.json().catch(() => ({}));
  return result.added === false ? 'listed' : 'added';
}

// 批量接口一次最多带的歌数，与 server/playlist_handler.go 的 maxPlaylistBatch 一致
const PLAYLIST_BATCH_SIZE = 500;

// 把一组歌加进个人播放列表，返回与 tracks 一一对应的结果。每 PLAYLIST_BATCH_SIZE 首一个请求
// （POST /api/playlist/batch，服务端一个事务里查重、追加）；原来逐首 POST，300 首要发 300 个请求。
// 前端与后端分开部署：后端还没有批量接口（404、405）时这一批及之后的逐首 POST
async function postPlaylistItems(tracks: Track[], meta: Map<string, SongMeta>): Promise<PlaylistAddResult[]> {
  const results: PlaylistAddResult[] = new Array(tracks.length);
  const bodies: ReturnType<typeof playlistItemBody>[] = [];
  const positions: number[] = []; // bodies[k] 是 tracks[positions[k]]
  tracks.forEach((track, i) => {
    try {
      bodies.push(playlistItemBody(track, meta));
      positions.push(i);
    } catch (error) {
      results[i] = error instanceof Error ? error : new Error(String(error));
    }
  });

  for (let start = 0; start < bodies.length; start += PLAYLIST_BATCH_SIZE) {
    const chunk = bodies.slice(start, start + PLAYLIST_BATCH_SIZE);
    let response: Response;
    try {
      response = await fetch('/api/playlist/batch', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ items: chunk }),
      });
    } catch (error) {
      chunk.forEach((_, k) => { results[positions[start + k]] = error instanceof Error ? error : new Error(String(error)); });
      continue;
    }
    if (response.status === 404 || response.status === 405) {
      for (let k = start; k < bodies.length; k++) {
        results[positions[k]] = await postPlaylistItem(bodies[k]).catch((error) => error);
      }
      break;
    }
    if (!response.ok) {
      const error = await responseError(response);
      chunk.forEach((_, k) => { results[positions[start + k]] = error; });
      continue;
    }
    const { results: items = [] } = (await response.json().catch(() => ({}))) as { results?: { added: boolean; error?: string }[] };
    chunk.forEach((_, k) => {
      const item = items[k];
      results[positions[start + k]] = !item ? new Error('服务端没有返回这首歌的结果')
        : item.error ? new Error(item.error)
        : item.added ? 'added' : 'listed';
    });
  }
  return results;
}

// 加入播放列表后的那一条提示：单首按原来的三种说法，批量给出加入、已在列表与失败的数目
function addedSummary(tracks: Track[], added: number, skipped: number, lastError: unknown): ToastInput {
  const failed = tracks.length - added - skipped;
  if (tracks.length === 1) {
    const { title } = tracks[0];
    if (skipped) return { message: `《${title}》已在播放列表中`, type: 'info', duration: 3000 };
    if (added) return { message: `《${title}》已添加到播放列表`, type: 'success', duration: 3000 };
    return { message: lastError instanceof Error ? lastError.message : '添加到播放列表失败', type: 'error', duration: 5000 };
  }
  const parts = [`已添加 ${added} 首到播放列表`];
  if (skipped) parts.push(`${skipped} 首已在列表中`);
  if (failed) parts.push(`${failed} 首失败`);
  const type = failed ? (added ? 'warning' : 'error') : added ? 'success' : 'info';
  return { message: parts.join('，'), type, duration: failed ? 5000 : 3000 };
}

const PlayerContext = createContext<PlayerContextType | undefined>(undefined);

const DEFAULT_PLAYER: PlayerState = {
  currentTrack: null,
  isPlaying: false,
  volume: 0.7,
  muted: false,
  playMode: PlayMode.SEQUENTIAL,
  playlist: [],
};

// 用元数据补全当前歌曲与歌单里缺信息的网易云歌曲；没有变化时返回原状态
function fillPlayerSongMeta(state: PlayerState, meta: Map<string, SongMeta>): PlayerState {
  const fill = <T extends Track>(track: T): T => {
    const id = lacksSongMeta(track) ? neteaseSongId(track) : null;
    const filled = id ? withSongMeta(track, meta.get(id)) : track;
    return filled === track ? track : { ...filled, source: 'netease' };
  };
  const playlist = state.playlist.map(fill);
  const currentTrack = state.currentTrack && fill(state.currentTrack);
  const changed = currentTrack !== state.currentTrack || playlist.some((track, i) => track !== state.playlist[i]);
  return changed ? { ...state, currentTrack, playlist } : state;
}

// 读取上次保存的快照；刷新后不自动播放，进度保留。旧版本保存的歌由 fromSavedTrack 转换
// 听歌模式下 playerState 里存的是正在放的房间歌曲；进房前的个人歌曲与进度另存在这里（字段与 playerState 的同名），
// 退出听歌模式时删除。刷新后已不在房间里，恢复的是个人状态：否则离开房间后，个人的当前歌变成房间放过的最后一首（T-WEB-37）
const PERSONAL_SNAPSHOT_KEY = 'personalSnapshot';

function loadSavedPlayer(): { state: PlayerState; progress: PlayerProgress } {
  try {
    const raw = localStorage.getItem('playerState');
    if (raw) {
      const personal = JSON.parse(localStorage.getItem(PERSONAL_SNAPSHOT_KEY) || 'null');
      const { currentTime = 0, duration = 0, currentTrack, playlist, ...state } = { ...JSON.parse(raw), ...personal };
      return {
        state: {
          ...DEFAULT_PLAYER,
          ...state,
          isPlaying: false,
          currentTrack: currentTrack ? fromSavedTrack(currentTrack) : null,
          playlist: Array.isArray(playlist) ? playlist.map(fromSavedTrack) : [],
        },
        progress: { currentTime, duration },
      };
    }
  } catch (error) {
    console.error('Error parsing saved player state:', error);
  }
  return { state: DEFAULT_PLAYER, progress: { currentTime: 0, duration: 0 } };
}

export const PlayerProvider: React.FC<{ children: ReactNode }> = ({ children }) => {
  const { currentUser, isLoading: authLoading } = useAuth();
  const { addToast } = useToast();
  // 整个应用只有这一个播放元素，生命周期与 Provider 相同。它不挂进 DOM（脱离文档的 <audio> 照常播放），
  // 因此不会被 React 的 ref 挂载/卸载替换或置空。
  const [audio] = useState(() => new Audio());
  const audioRef = React.useRef(audio);
  const [hlsAttachment] = useState(() => new HlsAttachment());
  // 进行中的 playTrack；为空即没有在加载。任一 await 之后它换了（又切了歌、进出听歌模式或登出），
  // 这次调用不再碰元素与状态
  const pendingLoadRef = React.useRef<PendingLoad | null>(null);
  const cancelLoad = useCallback(() => {
    pendingLoadRef.current?.controller.abort();
    pendingLoadRef.current = null;
  }, []);
  // 停止出声并卸下音源，作废进行中的 playTrack：进入或退出听歌模式后，元素上的音源已不属于播放器显示的歌。
  // 之后点播放时元素没有媒体数据，resumeTrack 按显示的歌与进度重新加载。
  // （登出只暂停：显示的歌不变，音源仍是它的；而且首次渲染时登录态尚未读出，卸下会作废刷新后的恢复）
  const releaseAudio = useCallback(() => {
    cancelLoad();
    hlsAttachment.detach();
    audio.pause();
  }, [audio, hlsAttachment, cancelLoad]);

  const [isLoadingPlaylist, setIsLoadingPlaylist] = useState(false);
  const [showPlaylist, setShowPlaylist] = useState(false);

  // 房间听歌模式期间保存的个人播放状态；非空即处于房间听歌模式。只用 ref：读它的都是事件回调，不影响渲染
  const personalSnapshotRef = React.useRef<PersonalSnapshot | null>(null);
  const isInRoomMode = () => personalSnapshotRef.current !== null;
  // RoomContext 经 'room-playlist-update' 同步过来的房间歌单与我的切歌权限（与是否在听歌模式无关）
  const roomDataRef = React.useRef<{
    playlist: RoomPlaylistItem[];
    permissions: RoomPlaylistPermissions;
  }>({
    playlist: [],
    permissions: { isOwner: false, canControl: false }
  });
  // 上面两个 ref 中需要渲染的结论：是否在听歌模式、在的话能否切歌；个人模式为 null。
  // 进入、退出听歌模式与每次房间更新后都要调用 refreshRoomMode
  const [roomMode, setRoomMode] = useState<{ canSkip: boolean } | null>(null);
  const refreshRoomMode = useCallback(() => {
    const { playlist, permissions } = roomDataRef.current;
    setRoomMode(personalSnapshotRef.current
      ? { canSkip: (permissions.isOwner || permissions.canControl) && playlist.length > 0 }
      : null);
  }, []);

  
  // localStorage 里的快照：播放器状态与进度平铺在一个对象里（刷新后恢复，格式不变）
  const [saved] = useState(loadSavedPlayer);
  const [playerState, setPlayerState] = useState<PlayerState>(saved.state);
  const [progress] = useState(() => createProgressStore(saved.progress));

  const playerStateRef = React.useRef(playerState);
  playerStateRef.current = playerState;

  // 保存快照：进度取自 progress（恢复路径挂好音源之前，元素上的 currentTime 还是 0）
  const persistPlayer = useCallback(() => {
    localStorage.setItem('playerState', JSON.stringify({ ...playerStateRef.current, ...progress.get() }));
    const personal = personalSnapshotRef.current;
    if (personal) {
      localStorage.setItem(PERSONAL_SNAPSHOT_KEY, JSON.stringify({ currentTrack: personal.track, ...personal.progress }));
    } else {
      localStorage.removeItem(PERSONAL_SNAPSHOT_KEY);
    }
  }, [progress]);

  // 防抖保存：合并同一时刻的多次改动，以及拖动进度条时连续的跳转
  const persistTimerRef = React.useRef<ReturnType<typeof setTimeout>>();
  const schedulePersist = useCallback(() => {
    clearTimeout(persistTimerRef.current);
    persistTimerRef.current = setTimeout(persistPlayer, 50);
  }, [persistPlayer]);

  // 歌曲、歌单、播放状态、音量等变化后保存
  useEffect(schedulePersist, [playerState, schedulePersist]);

  // 进度每秒变化数次，播放时只每秒保存一次；暂停会改变 isPlaying，由上面的保存带上最终进度
  useEffect(() => {
    if (!playerState.isPlaying) return;
    const intervalId = setInterval(persistPlayer, 1000);
    return () => clearInterval(intervalId);
  }, [playerState.isPlaying, persistPlayer]);

  
  useEffect(() => {
    audio.volume = playerState.volume;
    audio.muted = playerState.muted;
  }, []);

  // 刷新页面后恢复上次的歌曲与进度（只挂音源，不自动播放）：启动时读出登录态后运行一次。
  // 没登录时不挂（登出后打开的登录页）：原来照样下载 hls.js（约 523 kB）、预缓冲上一位用户的歌。
  // 之后登录再点播放，元素上没有媒体数据，resumeTrack 按显示的歌与进度加载
  const restoredRef = React.useRef(false);
  useEffect(() => {
    if (authLoading || restoredRef.current) return;
    restoredRef.current = true;
    const url = currentUser && playerState.currentTrack && trackStreamUrl(playerState.currentTrack);
    if (!url) return;
    hlsAttachment.attach(audio, url, progress.get().currentTime).catch((error) => console.warn('恢复播放失败:', error));
  }, [authLoading, currentUser]);
  
  // 补全缺封面或歌手的网易云歌曲：后端的歌单接口不返回网易云歌曲的封面，房间歌单、搜索结果也可能不带。
  // 详情按 ID 去重缓存、一次批量请求（utils/songMeta）；查不到的歌保持原样
  useEffect(() => {
    const ids = [playerState.currentTrack, ...playerState.playlist]
      .filter((track): track is Track => !!track && lacksSongMeta(track))
      .map((track) => neteaseSongId(track) as string);
    if (ids.length === 0) return;
    let cancelled = false;
    getSongMeta(ids).then((meta) => {
      if (!cancelled && meta.size > 0) setPlayerState((prev) => fillPlayerSongMeta(prev, meta));
    });
    return () => {
      cancelled = true;
    };
  }, [playerState.currentTrack, playerState.playlist]);

  // 取回个人播放列表并采用，返回采用的列表（失败为 null）。删歌、加歌、拖动失败接连发生时请求会重叠，
  // 先发的可能后到：只采用最后一次的结果，被取代的那次返回最后一次的结果，调用方按最新的列表做决定。
  // 原来谁后到用谁，连着删两首时，先发的那次带着第二首晚到，删掉的歌又回到列表里
  const playlistRequestRef = React.useRef<Promise<Track[] | null> | null>(null);
  const fetchPlaylist = (): Promise<Track[] | null> => {
    if (!currentUser) return Promise.resolve(null);
    setIsLoadingPlaylist(true);
    const request: Promise<Track[] | null> = requestPlaylist().then((playlist) => {
      const latest = playlistRequestRef.current;
      if (latest && latest !== request) return latest;
      setIsLoadingPlaylist(false);
      if (playlist) setPlayerState(prev => ({ ...prev, playlist }));
      return playlist;
    });
    playlistRequestRef.current = request;
    return request;
  };

  // 请求一次个人播放列表，失败返回 null
  const requestPlaylist = async (): Promise<Track[] | null> => {
    try {
      const response = await fetch('/api/playlist');
      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }
      const data = await response.json();
      return data.playlist || [];
    } catch (error) {
      console.error('获取播放列表失败:', error);
      return null;
    }
  };
  
  // 播放特定音乐
  const playTrack = useCallback(async (track: Track, { startAt = 0, autoplay = true }: PlayOptions = {}): Promise<boolean> => {
    cancelLoad();
    const load: PendingLoad = { autoplay, controller: new AbortController() };
    pendingLoadRef.current = load;
    const superseded = () => pendingLoadRef.current !== load;
    const audio = audioRef.current;

    try {
      // 卸下之前的HLS实例
      hlsAttachment.detach();

      // 停止当前播放
      audio.pause();
      audio.currentTime = 0;

      // 更新当前歌曲；进度立即换成新歌的（卸下音源时元素的 timeupdate 不更新进度）
      setPlayerState(prevState => ({
        ...prevState,
        currentTrack: track,
        isPlaying: false
      }));
      progress.set({ currentTime: startAt, duration: 0 });

      const playUrl = trackStreamUrl(track);
      if (!playUrl) throw new Error('无法确定播放地址：歌曲没有 ID');
      const probe = await probeStream(playUrl, load.controller);
      if (!probe.ok) {
        throw new Error(`无法访问音频流: HLS URL不可访问: ${probe.status} ${probe.statusText}`);
      }
      if (superseded()) return false;
      if (!(await hlsAttachment.attach(audio, playUrl, startAt)) || superseded()) return false;

      await waitUntilPlayable(audio, 10000, load.controller.signal);
      if (superseded()) return false;
      if (!load.autoplay) return true;
      await audio.play();
      if (superseded()) return false;

      setPlayerState(prevState => ({
        ...prevState,
        isPlaying: true
      }));
      return true;
    } catch (error) {
      // 被取代的调用失败（如等待超时）与当前播放无关
      if (superseded()) return false;
      console.error('播放失败:', track.title, error);
      setPlayerState(prevState => ({
        ...prevState,
        isPlaying: false
      }));
      addToast({ type: 'error', message: `无法播放《${track.title}》`, duration: 3000 });
      return false;
    } finally {
      if (pendingLoadRef.current === load) pendingLoadRef.current = null;
    }
  }, [hlsAttachment, progress, cancelLoad, addToast]);
  
  // 当前歌在个人播放列表里的下标，不在列表里为 -1。按来源与 ID 找：拖动、删歌、打乱后列表重新编号，
  // 当前歌记下的 position 是它开始播放时的位置，已经过时
  const currentPersonalIndex = () => playerState.playlist.findIndex(track => sameStream(track, playerState.currentTrack));

  // 随机选一首不是当前歌的；列表只有一首时就是它
  const getRandomTrack = () => {
    const { playlist } = playerState;
    if (playlist.length <= 1) return playlist[0] ?? null;
    const current = currentPersonalIndex();
    let index;
    do {
      index = Math.floor(Math.random() * playlist.length);
    } while (index === current);
    return playlist[index];
  };

  // ==================== 播放列表策略函数 ====================


  // 派发切歌同步事件
  const dispatchSongChangeEvent = (item: RoomPlaylistItem) => {
    const { source, id: songId } = parseRoomSongId(item.songId);
    const hlsUrl = streamPlaylistUrl(source, songId);

    window.dispatchEvent(new CustomEvent('player-song-change', {
      detail: {
        songId: songId,
        songName: item.name,
        artist: item.artist,
        cover: item.cover || '',
        duration: (item.duration || 0) * 1000, // 切歌消息的时长是毫秒，房间歌单里是秒
        hlsUrl: hlsUrl,
        position: 0,
        isPlaying: true,
      }
    }));
  };

  // 当前歌曲在房间歌单中的索引：按来源与 ID 认歌，本地歌 N 与网易云歌曲 N 不是同一首
  const getCurrentRoomIndex = (roomPlaylist: RoomPlaylistItem[]): number =>
    roomPlaylist.findIndex(item => sameStream(playerState.currentTrack, roomItemToTrack(item)));

  // 房间歌单里的上一首/下一首（首尾循环），并派发切歌事件让 RoomContext 同步给房间；没有切歌权限或歌单为空时不动
  const handleRoomStep = (step: 1 | -1) => {
    const { playlist, permissions } = roomDataRef.current;
    if (!permissions.isOwner && !permissions.canControl) {
      console.log('[PlayerContext] 无切歌权限');
      return;
    }
    if (playlist.length === 0) {
      console.log('[PlayerContext] 房间歌单为空');
      return;
    }

    // 当前歌曲不在房间歌单里时，下一首从第一首、上一首从最后一首开始
    const currentIndex = getCurrentRoomIndex(playlist);
    const from = currentIndex === -1 && step === -1 ? 0 : currentIndex;
    const item = playlist[(from + step + playlist.length) % playlist.length];

    console.log('[PlayerContext] 房间模式切歌:', item.name);
    playRoomItem(item);
  };

  const playRoomItem = (item: RoomPlaylistItem): Promise<boolean> => {
    const playing = playTrack(roomItemToTrack(item));
    dispatchSongChangeEvent(item);
    return playing;
  };

  // 个人播放列表 - 下一首
  const handlePersonalNext = (): boolean => {
    if (playerState.playlist.length === 0) return false;

    // 随机播放模式
    if (playerState.playMode === PlayMode.SHUFFLE) {
      const randomTrack = getRandomTrack();
      if (randomTrack) {
        playTrack(randomTrack);
        return true;
      }
      return false;
    }

    // 其他播放模式；当前歌不在列表里时从第一首开始
    const { playlist } = playerState;
    const current = currentPersonalIndex();
    // 顺序播放模式，播放完最后一首后停止
    if (playerState.playMode === PlayMode.SEQUENTIAL && current === playlist.length - 1) {
      stopPlayback();
      return false;
    }
    playTrack(playlist[(current + 1) % playlist.length]);
    return true;
  };

  // 停在当前歌：顺序播放放完最后一首、删掉了列表里唯一在放的歌
  const stopPlayback = () => {
    audioRef.current?.pause();
    setPlayerState(prev => ({ ...prev, isPlaying: false }));
  };

  // 删掉正在放的歌之后接着放什么：按删除后的列表 remaining 选，nextIndex 是被删的歌后面那首在 remaining 里的位置。
  // 放这个位置上的那首（循环到头回到第一首），随机播放任选一首；顺序播放删的是最后一首、或列表空了就停。
  // 原来按删除前的列表选下一首：循环或随机播放时删掉唯一的一首，会把刚删的歌再放一遍。
  // 暂停中删的只换上下一首、不出声（还在加载的按加载时的意图）：原来一律出声，删掉昨天暂停的歌，下一首立刻响起来
  const playAfterRemoval = (remaining: Track[], nextIndex: number) => {
    if (remaining.length === 0 || (playerState.playMode === PlayMode.SEQUENTIAL && nextIndex >= remaining.length)) {
      stopPlayback();
      return;
    }
    const index = playerState.playMode === PlayMode.SHUFFLE
      ? Math.floor(Math.random() * remaining.length)
      : nextIndex % remaining.length;
    const audible = pendingLoadRef.current?.autoplay ?? playerStateRef.current.isPlaying;
    playTrack(remaining[index], { autoplay: audible });
  };

  // 重新取回个人播放列表：服务端改过它（删歌；曲库删除曲目时也把它从播放列表删掉）。
  // 正在放的歌不在取回的列表里了，就按 playAfterRemoval 接着放；原来曲库删掉正在放的歌后列表里找不到它，
  // 放完时从第一首重新放起。取回期间换了歌、或听歌模式下（放的是房间的歌）不动。
  // 它后面那首在取回的列表里的位置，是它前面还留着的歌数：前面的歌可能一起被删了（曲库批量删除、连着删）
  const refreshPlaylist = async () => {
    const { playlist: before, currentTrack } = playerStateRef.current;
    const removedIndex = before.findIndex(track => sameStream(track, currentTrack));
    const playlist = await fetchPlaylist();
    if (!playlist || removedIndex < 0 || isInRoomMode()) return;
    const now = playerStateRef.current.currentTrack;
    if (!sameStream(now, currentTrack) || playlist.some(track => sameStream(track, now))) return;
    const kept = before.slice(0, removedIndex).filter(track => playlist.some(t => sameStream(t, track)));
    playAfterRemoval(playlist, kept.length);
  };

  // 个人播放列表 - 上一首
  const handlePersonalPrevious = (): boolean => {
    if (playerState.playlist.length === 0) return false;

    // 随机播放模式
    if (playerState.playMode === PlayMode.SHUFFLE) {
      const randomTrack = getRandomTrack();
      if (randomTrack) {
        playTrack(randomTrack);
        return true;
      }
      return false;
    }

    // 其他播放模式；当前歌不在列表里时从最后一首开始
    const { playlist } = playerState;
    const current = currentPersonalIndex();
    playTrack(playlist[current === -1 ? playlist.length - 1 : (current - 1 + playlist.length) % playlist.length]);
    return true;
  };

  // ==================== 主控制函数 ====================

  // 下一首
  const handleNext = () => {
    if (isInRoomMode()) {
      handleRoomStep(1);
    } else {
      handlePersonalNext();
    }
  };

  // 上一首
  const handlePrevious = () => {
    if (isInRoomMode()) {
      handleRoomStep(-1);
    } else {
      handlePersonalPrevious();
    }
  };
  
  // 播放显示的歌（播放按钮与听歌模式的同步共用），已在播放时什么也不做。正在加载时只记下"加载完出声"。
  // 元素上没有媒体数据时（刷新后的恢复失败或尚未完成、上一次播放失败、进出听歌模式后音源已卸下），
  // 按这首歌重新走一遍播放，从显示的进度开始；失败时 playTrack 会提示
  const resumeTrack = useCallback(() => {
    const { currentTrack } = playerStateRef.current;
    if (!currentTrack) return;
    if (pendingLoadRef.current) {
      pendingLoadRef.current.autoplay = true;
      return;
    }
    if (audio.readyState === HTMLMediaElement.HAVE_NOTHING) {
      playTrack(currentTrack, { startAt: progress.get().currentTime });
      return;
    }
    if (!audio.paused) return;
    audio.play().then(() => {
      setPlayerState(prev => ({ ...prev, isPlaying: true }));
    }).catch(error => {
      console.error('播放失败:', error);
      setPlayerState(prev => ({ ...prev, isPlaying: false }));
    });
  }, [audio, playTrack, progress]);

  // 暂停；正在加载时记下"加载完不出声"。已暂停时不改状态（听歌模式的同步会重复调用）
  const pauseTrack = useCallback(() => {
    if (pendingLoadRef.current) pendingLoadRef.current.autoplay = false;
    audio.pause();
    setPlayerState(prev => (prev.isPlaying ? { ...prev, isPlaying: false } : prev));
  }, [audio]);

  const togglePlayPause = useCallback(() => {
    if (playerStateRef.current.isPlaying) pauseTrack();
    else resumeTrack();
  }, [pauseTrack, resumeTrack]);

  // 曲库、曲目列表项、播放器面板、聊天助手的歌曲卡片都显示当前歌在放还是暂停，点它们都走这里。
  // 原来都直接 playTrack：点显示着暂停图标的当前歌，会重新加载、从头放
  const playOrToggle = useCallback((track: Track) => {
    if (sameStream(playerStateRef.current.currentTrack, track)) togglePlayPause();
    else playTrack(track);
  }, [togglePlayPause, playTrack]);

  // 静音切换
  const toggleMute = () => {
    if (!audioRef.current) return;
    
    const newMuted = !audioRef.current.muted;
    audioRef.current.muted = newMuted;
    setPlayerState(prev => ({ ...prev, muted: newMuted }));
  };
  
  // 设置音量
  const setVolume = (volume: number) => {
    if (!audioRef.current) return;
    
    audioRef.current.volume = volume;
    setPlayerState(prev => ({ ...prev, volume }));
    
    if (volume > 0 && audioRef.current.muted) {
      audioRef.current.muted = false;
      setPlayerState(prev => ({ ...prev, muted: false }));
    }
  };
  
  // 切换播放模式
  const togglePlayMode = () => {
    setPlayerState(prev => {
      let nextMode: PlayMode;
      switch (prev.playMode) {
        case PlayMode.SEQUENTIAL:
          nextMode = PlayMode.REPEAT_ALL;
          break;
        case PlayMode.REPEAT_ALL:
          nextMode = PlayMode.REPEAT_ONE;
          break;
        case PlayMode.REPEAT_ONE:
          nextMode = PlayMode.SHUFFLE;
          break;
        case PlayMode.SHUFFLE:
        default:
          nextMode = PlayMode.SEQUENTIAL;
          break;
      }
      return { ...prev, playMode: nextMode };
    });
  };
  
  // 调整进度：时长已知时按时长裁剪，进度立即更新（拖动后不必等下一次 timeupdate）。
  // 刚切歌、元数据未到时时长为 0，不裁剪：房间成员切歌后按房主进度跳转走的就是这条路径
  const seekTo = useCallback((time: number) => {
    const { duration } = progress.get();
    const clampedTime = Math.max(0, duration > 0 ? Math.min(time, duration) : time);
    try {
      audio.currentTime = clampedTime;
      progress.set({ currentTime: clampedTime });
    } catch (error) {
      console.error('Seek failed:', error);
    }
  }, [audio, progress]);
  

  // 加入个人播放列表的唯一实现，单首（addToPlaylist）与批量都走这里：已在列表里的跳过；
  // 网易云歌曲的歌手、专辑与封面一次批量补全（随歌单项保存在后端）；经批量接口加入（postPlaylistItems），
  // 最后只重取一次播放列表、只给一条提示。返回加入了几首。
  // 原来批量添加对每首歌都单独补全、POST、重取播放列表并提示：收藏页“添加全部” 300 首要发 900 个请求、弹 300 个提示
  const addTracksToPlaylist = useCallback(async (tracks: Track[]): Promise<number> => {
    if (!currentUser || tracks.length === 0) return 0;

    const fresh: Track[] = [];
    for (const track of tracks) {
      const listed = (item: Track) => sameStream(item, track);
      if (!playerState.playlist.some(listed) && !fresh.some(listed)) fresh.push(track);
    }
    const meta = await getSongMeta(fresh.map(neteaseSongId).filter((id): id is string => id !== null));

    // 本地看到的列表可能是旧的：查重以服务端为准，它说已在列表里的也算“已在列表中”，并重取列表
    const results = await postPlaylistItems(fresh, meta);
    const added = results.filter((result) => result === 'added').length;
    const listedOnServer = results.filter((result) => result === 'listed').length;
    const errors = results.filter((result): result is Error => result instanceof Error);
    errors.forEach((error) => console.error('Error adding to playlist:', error));
    const lastError = errors.length > 0 ? errors[errors.length - 1] : null;
    if (added + listedOnServer > 0) await fetchPlaylist();
    addToast(addedSummary(tracks, added, tracks.length - fresh.length + listedOnServer, lastError));
    return added;
  }, [currentUser, playerState.playlist, fetchPlaylist, addToast]);

  const addToPlaylist = useCallback(
    async (track: Track): Promise<boolean> => (await addTracksToPlaylist([track])) > 0,
    [addTracksToPlaylist],
  );

  // 从播放列表移除：按来源与 ID 指定（本地曲目与网易云歌曲的 ID 可能相同）
  const removeFromPlaylist = async (track: Track) => {
    if (!currentUser) return;

    const stream = trackStream(track);
    if (!stream) {
      addToast({ message: '无效的歌曲ID', type: 'error', duration: 3000 });
      return;
    }
    try {
      const response = await fetch(`/api/playlist?${playlistStreamQuery(stream)}`, {
        method: 'DELETE',
      });

      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }

      // 服务端删掉这首的所有副本（cache.PurgeFromPlaylist）；删的是正在放的歌，refreshPlaylist 接着放删除后列表里的歌
      await refreshPlaylist();
      addToast({
        message: '已从播放列表移除',
        type: 'success',
        duration: 3000,
      });
    } catch (error) {
      console.error('Failed to remove track from playlist:', error);
      addToast({
        message: '移除歌曲失败，请重试',
        type: 'error',
        duration: 5000,
      });
    }
  };

  // 清空播放列表
  const clearPlaylist = async () => {
    if (!currentUser) return;
    
    try {
      const response = await fetch('/api/playlist?clear=true', {
        method: 'DELETE',
      });
      
      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }
      
      setPlayerState(prev => ({ ...prev, playlist: [] }));
      
      // 停止当前播放
      if (playerState.isPlaying && audioRef.current) {
        audioRef.current.pause();
        setPlayerState(prev => ({ ...prev, isPlaying: false }));
      }
    } catch (error) {
      console.error('Failed to clear playlist:', error);
      addToast({ type: 'error', message: '清空播放列表失败', duration: 3000 });
    }
  };
  
  // 打乱个人播放列表（在服务端），然后按打乱后的顺序播放当前歌的下一首（当前歌不在列表里时从第一首开始）。
  // 听歌模式下播放器跟着房间走，不打乱（面板此时不显示个人列表，按钮不可用）
  const handleShuffleNext = async () => {
    if (!currentUser || isInRoomMode()) return;

    try {
      const response = await fetch('/api/playlist?shuffle=true', {
        method: 'PUT',
      });
      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }

      // 下一首按打乱后的列表找：播放器状态里的列表与当前歌的位置还是打乱前的
      const playlist = await fetchPlaylist();
      if (!playlist || playlist.length === 0) return;
      // 当前歌取最新的：请求期间可能已自动切到下一首
      const current = playlist.findIndex(track => sameStream(track, playerStateRef.current.currentTrack));
      playTrack(playlist[(current + 1) % playlist.length]);
    } catch (error) {
      console.error('Failed to shuffle playlist:', error);
      addToast({ type: 'error', message: '打乱播放列表失败', duration: 3000 });
    }
  };
  
  // 添加所有歌曲到播放列表
  const addAllTracksToPlaylist = async () => {
    if (!currentUser) return;
    
    try {
      const response = await fetch('/api/playlist/all', {
        method: 'POST',
      });
      
      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }
      
      await fetchPlaylist();
    } catch (error) {
      console.error('Failed to add all tracks to playlist:', error);
      addToast({ type: 'error', message: '添加全部歌曲失败', duration: 3000 });
    }
  };
  
  // 登录后加载播放列表；登出（含 401 被动登出）时停止出声：
  // 播放元素不在 DOM 里，不会随 Player 卸载而自动暂停
  useEffect(() => {
    if (currentUser) {
      fetchPlaylist();
      return;
    }
    cancelLoad();
    audioRef.current.pause();
    setPlayerState(prev => ({ ...prev, isPlaying: false }));
  }, [currentUser]);
  
  // 监听音频事件 - 确保事件监听器正确设置
  useEffect(() => {
    const audio = audioRef.current;
    if (!audio) return;
    
    const handlePlay = () => {
      console.log('音频开始播放事件');
      setPlayerState(prev => ({ ...prev, isPlaying: true }));
    };
    
    const handlePause = () => {
      console.log('音频暂停事件'); 
      setPlayerState(prev => ({ ...prev, isPlaying: false }));
    };
    
    // 卸下音源（切歌、进出听歌模式）时元素重置，位置归 0 并触发 timeupdate：它不属于显示的歌，忽略。
    // 这些时刻的进度由 playTrack 与进出听歌模式显式设置
    const handleTimeUpdate = () => {
      if (audio.readyState === HTMLMediaElement.HAVE_NOTHING) return;
      progress.set({ currentTime: audio.currentTime, duration: audio.duration || 0 });
    };

    // 时长确定、跳转完成后保存：暂停状态下没有每秒一次的保存。时长变化时元素上的 currentTime
    // 可能还是 0（恢复路径的跳转尚未完成），只更新时长
    const handleDurationChange = () => {
      progress.set({ duration: audio.duration || 0 });
      schedulePersist();
    };
    
    const handleEnded = () => {
      // 听歌模式下只有房主在歌结束时切到房间歌单的下一首，其余人等房主的切歌消息
      // （有切歌权限的成员也切的话，房主与他各切一次，房间跳过一首）
      if (isInRoomMode()) {
        if (roomDataRef.current.permissions.isOwner) handleRoomStep(1);
        return;
      }

      if (playerState.playMode === PlayMode.REPEAT_ONE) {
        audio.currentTime = 0;
        audio.play().catch(error => console.error('Error replaying track:', error));
        return;
      }
      // 顺序播放到最后一首停下、列表循环回到第一首、随机播放另选一首：与点"下一首"相同；没有下一首时停下
      if (!handlePersonalNext()) {
        setPlayerState(prev => ({ ...prev, isPlaying: false }));
      }
    };
    
    // 音量与静音以播放元素为准。setVolume、toggleMute 已经写过同样的值（受控的音量条要它们当场写）时返回原对象，
    // React 不再重渲染：原来每拖一下音量条，整棵树渲染两遍
    const handleVolumeChange = () => {
      setPlayerState(prev => (prev.volume === audio.volume && prev.muted === audio.muted
        ? prev
        : { ...prev, volume: audio.volume, muted: audio.muted }));
    };
    
    const handleError = (error: Event) => {
      console.error('音频播放错误:', error);
      setPlayerState(prev => ({ ...prev, isPlaying: false }));
    };
    
    // 添加所有事件监听器
    audio.addEventListener('play', handlePlay);
    audio.addEventListener('pause', handlePause);
    audio.addEventListener('timeupdate', handleTimeUpdate);
    audio.addEventListener('durationchange', handleDurationChange);
    audio.addEventListener('seeked', schedulePersist);
    audio.addEventListener('ended', handleEnded);
    audio.addEventListener('volumechange', handleVolumeChange);
    audio.addEventListener('error', handleError);
    
    return () => {
      // 清理所有事件监听器
      audio.removeEventListener('play', handlePlay);
      audio.removeEventListener('pause', handlePause);
      audio.removeEventListener('timeupdate', handleTimeUpdate);
      audio.removeEventListener('durationchange', handleDurationChange);
      audio.removeEventListener('seeked', schedulePersist);
      audio.removeEventListener('ended', handleEnded);
      audio.removeEventListener('volumechange', handleVolumeChange);
      audio.removeEventListener('error', handleError);
    };
  }, [playerState.playMode, playerState.playlist, playerState.currentTrack, playTrack, progress, schedulePersist]);

  // 组件卸载时卸下HLS实例
  useEffect(() => () => hlsAttachment.detach(), [hlsAttachment]);
  
  // 更新播放列表
  // 排序请求依次发出：每次带的是绝对位置，两次移动交换先后结果不同，并发发出时服务端的顺序可能与界面不一致
  const playlistMoveQueueRef = React.useRef<Promise<void>>(Promise.resolve());
  const queuePlaylistMove = (request: () => Promise<void>) => {
    playlistMoveQueueRef.current = playlistMoveQueueRef.current.then(request);
  };

  // 拖拽排序：先在本地调整，再让服务端按来源与 ID 把这首歌移到第 to 首。
  // 失败时提示，并在已排队的排序请求之后重新取服务端的列表（马上取的话，后面那些请求生效后界面又会对不上）
  const movePlaylistItem = async (from: number, to: number) => {
    const track = playerStateRef.current.playlist[from];
    if (!track || from === to) return;

    setPlayerState(prev => {
      const index = prev.playlist.findIndex(item => sameStream(item, track));
      if (index === -1) return prev;
      const playlist = [...prev.playlist];
      playlist.splice(index, 1);
      playlist.splice(Math.min(to, playlist.length), 0, track);
      return { ...prev, playlist: playlist.map((item, position) => ({ ...item, position })) };
    });

    const stream = trackStream(track);
    if (!currentUser || !stream) return;
    queuePlaylistMove(async () => {
      try {
        const response = await fetch(`/api/playlist?${playlistStreamQuery(stream)}&position=${to}`, {
          method: 'PUT',
        });

        if (!response.ok) {
          throw new Error(`HTTP error ${response.status}`);
        }
      } catch (error) {
        console.error('调整播放列表顺序失败:', error);
        addToast({ message: '调整播放列表顺序失败', type: 'error', duration: 3000 });
        queuePlaylistMove(async () => { await fetchPlaylist(); });
      }
    });
  };

  // ==================== 房间听歌模式 ====================
  // 两个入口：切换模式（RoomContext 的 switchMode，见 roomListenSync.ts）与离开、解散房间时立即调用 enterRoomMode/exitRoomMode（不等服务端确认）；
  // RoomContext 的 'room-playlist-update' 事件带来服务端确认的模式，覆盖不经过这两个调用的变化（重新加入一个我仍在听歌模式的房间、不在房间页时房间消失）。

  // 快照随播放器状态的下一次保存写进 localStorage。重新加入听歌模式的房间时不改播放器状态、不会马上保存，
  // 那时 playerState 里还是个人歌曲，刷新后恢复的结果相同
  const savePersonalSnapshot = useCallback(() => {
    personalSnapshotRef.current = { track: playerStateRef.current.currentTrack, progress: progress.get() };
  }, [progress]);

  // 用户在房间页进入听歌模式：卸下个人歌曲的音源，等房间的歌
  const enterRoomMode = useCallback(() => {
    if (personalSnapshotRef.current) return;
    savePersonalSnapshot();
    releaseAudio();
    setPlayerState(prev => ({ ...prev, currentTrack: null, isPlaying: false }));
    progress.set({ currentTime: 0, duration: 0 });
    refreshRoomMode();
    addToast({ type: 'info', message: '已切换到房间播放列表', duration: 2000 });
  }, [releaseAudio, progress, savePersonalSnapshot, refreshRoomMode, addToast]);

  // 退出听歌模式（切回聊天、离开或解散房间、房间消失）：恢复进入时的个人播放状态。
  // 元素上还是房间歌曲的音源，一并卸下（进行中的房间歌曲加载随之作废）；再点播放时 resumeTrack 按恢复出的歌曲与进度重新加载
  const exitRoomMode = useCallback(() => {
    const snapshot = personalSnapshotRef.current;
    if (!snapshot) return;
    personalSnapshotRef.current = null;
    releaseAudio();
    setPlayerState(prev => ({ ...prev, currentTrack: snapshot.track, isPlaying: false }));
    progress.set(snapshot.progress);
    refreshRoomMode();
    addToast({ type: 'info', message: '已恢复个人播放列表', duration: 2000 });
  }, [releaseAudio, progress, refreshRoomMode, addToast]);

  // 只在服务端确认的模式发生变化时进入或退出（边沿触发）：已乐观切换、确认尚未到达时，
  // 期间的歌单或权限更新带着旧模式，不能把刚做的切换撤回。重新加入听歌模式的房间时只保存个人状态，不打断播放。
  const confirmedListenModeRef = React.useRef(false);
  const handleRoomPlaylistUpdate = ({ playlist, isOwner, isListenMode, canControl }: RoomPlaylistUpdate) => {
    roomDataRef.current = { playlist, permissions: { isOwner, canControl } };

    if (isListenMode !== confirmedListenModeRef.current) {
      confirmedListenModeRef.current = isListenMode;
      if (!isListenMode) {
        exitRoomMode();
      } else if (!personalSnapshotRef.current) {
        savePersonalSnapshot();
      }
    }
    refreshRoomMode();
  };
  const handleRoomPlaylistUpdateRef = React.useRef(handleRoomPlaylistUpdate);
  handleRoomPlaylistUpdateRef.current = handleRoomPlaylistUpdate;

  // 监听器只在挂载时注册一次：事件由子组件 RoomProvider 的 effect 派发，而同一次提交里子组件的 effect 先于父组件执行，
  // 监听器若随依赖重新注册，在 cleanup 与重新注册之间派发的事件会直接丢失
  useEffect(() => {
    const listener = (event: Event) => handleRoomPlaylistUpdateRef.current((event as CustomEvent<RoomPlaylistUpdate>).detail);
    window.addEventListener('room-playlist-update', listener);
    return () => window.removeEventListener('room-playlist-update', listener);
  }, []);

  return (
    <PlayerProgressContext.Provider value={progress}>
    <PlayerContext.Provider
      value={{
        playerState,
        playTrack,
        togglePlayPause,
        playOrToggle,
        handleNext,
        handlePrevious,
        toggleMute,
        setVolume,
        togglePlayMode,
        seekTo,
        addToPlaylist,
        addTracksToPlaylist,
        removeFromPlaylist,
        clearPlaylist,
        shufflePlaylist: handleShuffleNext,
        addAllTracksToPlaylist,
        refreshPlaylist,
        movePlaylistItem,
        audioRef,
        isLoadingPlaylist,
        showPlaylist,
        setShowPlaylist,
        pauseTrack,
        resumeTrack,
        canSkip: roomMode ? roomMode.canSkip : playerState.playlist.length >= 2,
        isListenMode: roomMode !== null,
        enterRoomMode,
        exitRoomMode,
        playRoomItem,
      }}
    >
      {children}
    </PlayerContext.Provider>
    </PlayerProgressContext.Provider>
  );
};

export const usePlayer = (): PlayerContextType => {
  const context = useContext(PlayerContext);
  if (context === undefined) {
    throw new Error('usePlayer must be used within a PlayerProvider');
  }
  return context;
};