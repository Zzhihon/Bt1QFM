import React, { createContext, useContext, useState, useEffect, ReactNode, useCallback } from 'react';
import { Track, PlayMode, PlayerState, RoomPlaylistItem, RoomPlaylistPermissions, RoomPlaylistUpdate } from '../types';
import { useAuth } from './AuthContext';
import { useToast } from './ToastContext';
import { authInterceptor } from '../utils/authInterceptor';
import { parseRoomSongId, roomItemToTrack, streamPlaylistUrl } from '../utils/stream';
import { getBackendUrl } from '../utils/backend';
import { HlsAttachment } from '../utils/hls';
import { seekWhenLoaded, waitUntilPlayable } from '../utils/media';
import { PlayerProgress, PlayerProgressContext, createProgressStore } from './playerProgress';

interface PlayerContextType {
  playerState: PlayerState;
  setPlayerState: React.Dispatch<React.SetStateAction<PlayerState>>;
  // 开始播放 track：播放起来返回 true；被之后的切歌取代、或无法播放（会弹出提示）返回 false。不会抛错
  playTrack: (track: Track) => Promise<boolean>;
  togglePlayPause: () => void;
  handleNext: () => void;
  handlePrevious: () => void;
  toggleMute: () => void;
  setVolume: (volume: number) => void;
  togglePlayMode: () => void;
  seekTo: (time: number) => void;
  addToPlaylist: (track: Track) => Promise<void>;
  removeFromPlaylist: (trackId: string | number) => Promise<void>;
  clearPlaylist: () => Promise<void>;
  shufflePlaylist: () => Promise<void>;
  fetchPlaylist: () => Promise<void>;
  addAllTracksToPlaylist: () => Promise<void>;
  updatePlaylist: (newPlaylist: Track[]) => void;
  audioRef: React.RefObject<HTMLAudioElement>;
  isLoadingPlaylist: boolean;
  showPlaylist: boolean;
  setShowPlaylist: React.Dispatch<React.SetStateAction<boolean>>;
  currentTrack: Track | null;
  isPlaying: boolean;
  pauseTrack: () => void;
  resumeTrack: () => void;
  stopTrack: () => void;
  currentSongId: string | number | null;
  // 播放器条的上一首/下一首是否可用：个人模式下列表至少两首；听歌模式下是房主或有切歌权限，且房间歌单非空
  canSkip: boolean;
  // 房间听歌模式：上一首/下一首与房主的自动下一首按房间歌单走。进入时保存个人播放状态，退出时恢复；重复调用无副作用
  enterRoomMode: () => void;
  exitRoomMode: () => void;
}

// 进入房间听歌模式时保存的个人播放状态
interface PersonalSnapshot {
  playlist: Track[];
  track: Track | null;
  time: number;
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

// 读取上次保存的快照；刷新后不自动播放，进度保留
function loadSavedPlayer(): { state: PlayerState; progress: PlayerProgress } {
  try {
    const raw = localStorage.getItem('playerState');
    if (raw) {
      const { currentTime = 0, duration = 0, ...state } = JSON.parse(raw);
      return { state: { ...DEFAULT_PLAYER, ...state, isPlaying: false }, progress: { currentTime, duration } };
    }
  } catch (error) {
    console.error('Error parsing saved player state:', error);
  }
  return { state: DEFAULT_PLAYER, progress: { currentTime: 0, duration: 0 } };
}

export const PlayerProvider: React.FC<{ children: ReactNode }> = ({ children }) => {
  const { currentUser, authToken } = useAuth();
  const { addToast } = useToast();
  // 整个应用只有这一个播放元素，生命周期与 Provider 相同。它不挂进 DOM（脱离文档的 <audio> 照常播放），
  // 因此不会被 React 的 ref 挂载/卸载替换或置空。
  const [audio] = useState(() => new Audio());
  const audioRef = React.useRef(audio);
  const [hlsAttachment] = useState(() => new HlsAttachment());
  // 每次 playTrack 领一个序号；任一 await 之后序号变了，说明又切了歌（或已登出），这次调用不再碰元素与状态
  const playSeqRef = React.useRef(0);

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
  // 上面两个 ref 中唯一需要渲染的结论：听歌模式下能否切歌；个人模式为 null。
  // 进入、退出听歌模式与每次房间更新后都要调用 refreshRoomSkip
  const [roomSkip, setRoomSkip] = useState<boolean | null>(null);
  const refreshRoomSkip = useCallback(() => {
    const { playlist, permissions } = roomDataRef.current;
    setRoomSkip(personalSnapshotRef.current
      ? (permissions.isOwner || permissions.canControl) && playlist.length > 0
      : null);
  }, []);

  // 获取后端 URL - 移动到组件顶部
  const backendUrl = getBackendUrl();
  
  // localStorage 里的快照：播放器状态与进度平铺在一个对象里（刷新后恢复，格式不变）
  const [saved] = useState(loadSavedPlayer);
  const [playerState, setPlayerState] = useState<PlayerState>(saved.state);
  const [progress] = useState(() => createProgressStore(saved.progress));

  const playerStateRef = React.useRef(playerState);
  playerStateRef.current = playerState;

  // 保存快照：进度取自 progress（恢复路径挂好音源之前，元素上的 currentTime 还是 0）
  const persistPlayer = useCallback(() => {
    localStorage.setItem('playerState', JSON.stringify({ ...playerStateRef.current, ...progress.get() }));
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

  
  // 刷新页面后恢复上次的歌曲与进度（只挂音源，不自动播放）
  useEffect(() => {
    const audio = audioRef.current;
    audio.volume = playerState.volume;
    audio.muted = playerState.muted;

    const track = playerState.currentTrack;
    if (!track) return;
    const startAt = progress.get().currentTime;

    if (track.hlsPlaylistUrl) {
      const url = track.hlsPlaylistUrl.startsWith('http') ? track.hlsPlaylistUrl : `${backendUrl}${track.hlsPlaylistUrl}`;
      hlsAttachment.attach(audio, url, startAt).catch((error) => console.warn('恢复播放失败:', error));
      return;
    }
    const url = track.url || track.filePath;
    if (url) {
      audio.src = url;
      seekWhenLoaded(audio, startAt);
    }
  }, [backendUrl]);
  
  // 获取播放列表
  const fetchPlaylist = async () => {
    if (!currentUser) return;
    
    setIsLoadingPlaylist(true);
    try {
      console.log('开始获取播放列表...');
      const response = await fetch(`${backendUrl}/api/playlist`, {
        headers: {
          ...(authToken && { 'Authorization': `Bearer ${authToken}` })
        }
      });
      
      // 检查401响应
      if (response.status === 401) {
        console.log('获取播放列表收到401响应，触发登录重定向');
        authInterceptor.triggerUnauthorized();
        return;
      }
      
      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }
      
      const data = await response.json();
      let playlist = data.playlist || [];
      console.log('获取到原始播放列表:', playlist);

      // 处理网易云音乐的歌曲
      const neteaseTracks = playlist.filter((track: any) => track.neteaseId);
      console.log('找到网易云音乐歌曲:', neteaseTracks);
      
      if (neteaseTracks.length > 0) {
        // 创建ID到详情的映射
        const detailsMap = new Map();
        
        // 逐个获取每首歌曲的详情
        for (const track of neteaseTracks) {
          try {
            console.log(`获取歌曲 ${track.neteaseId} 的详情...`);
            const detailResponse = await fetch(`/api/netease/song/detail?ids=${track.neteaseId}`);
            const detailData = await detailResponse.json();
            
            if (detailData.success && detailData.data) {
              const detail = detailData.data;
              if (detail && detail.id) {
                detailsMap.set(detail.id, detail);
                console.log(`成功获取歌曲 ${track.neteaseId} 的详情:`, detail);
              }
            } else {
              console.warn(`获取歌曲 ${track.neteaseId} 的详情失败:`, detailData);
            }
          } catch (error) {
            console.error(`获取歌曲 ${track.neteaseId} 的详情时出错:`, error);
          }
        }
        
        console.log('创建详情映射:', Object.fromEntries(detailsMap));

        // 更新播放列表中的网易云音乐歌曲信息
        playlist = playlist.map((track: any) => {
          if (track.neteaseId) {
            const detail = detailsMap.get(track.neteaseId);
            console.log(`处理歌曲 ${track.neteaseId}:`, { original: track, detail });
            
            if (detail) {
              const updatedTrack = {
                ...track,
                title: detail.name || track.title,
                artist: detail.ar ? detail.ar.map((a: { name: string }) => a.name).join(', ') : '',
                album: detail.al ? detail.al.name : '',
                coverArtPath: detail.al?.picUrl || detail.coverUrl || '',
                source: 'netease'
              };
              console.log(`更新后的歌曲信息:`, updatedTrack);
              return updatedTrack;
            } else {
              console.warn(`未找到歌曲 ${track.neteaseId} 的详情信息`);
            }
          }
          return track;
        });
      }

      console.log('最终更新后的播放列表:', playlist);
      setPlayerState(prev => ({ ...prev, playlist }));
    } catch (error) {
      console.error('获取播放列表失败:', error);
    } finally {
      setIsLoadingPlaylist(false);
    }
  };
  
  // 播放特定音乐
  const playTrack = useCallback(async (track: Track): Promise<boolean> => {
    const seq = ++playSeqRef.current;
    const superseded = () => seq !== playSeqRef.current;
    const audio = audioRef.current;

    try {
      // 卸下之前的HLS实例
      hlsAttachment.detach();

      // 停止当前播放
      audio.pause();
      audio.currentTime = 0;

      // 更新当前歌曲
      setPlayerState(prevState => ({
        ...prevState,
        currentTrack: track,
        isPlaying: false
      }));

      // 确定播放URL
      let playUrl = '';

      // 统一获取 track ID，支持不同的 ID 字段
      const trackId = track.id || track.trackId || (track as any).neteaseId;

      // 优先使用HLS路径（适用于网易云歌曲）
      if (track.hlsPlaylistPath) {
        playUrl = track.hlsPlaylistPath;
      } else if (track.url) {
        playUrl = track.url;
      } else if (track.neteaseId || (track.source === 'netease' && trackId)) {
        // 构建网易云HLS路径
        const songId = track.neteaseId || trackId;
        playUrl = streamPlaylistUrl('netease', songId);
      } else if (trackId) {
        // 本地上传的歌曲
        playUrl = streamPlaylistUrl('local', trackId);
      } else {
        throw new Error('无法确定播放URL：缺少有效的track ID');
      }

      // 检查是否为HLS流
      if (playUrl.includes('.m3u8')) {
        let probe: Response;
        try {
          probe = await fetch(playUrl, { method: 'HEAD' });
        } catch (fetchError) {
          throw new Error(`无法访问音频流: ${fetchError instanceof Error ? fetchError.message : String(fetchError)}`);
        }
        if (!probe.ok) {
          throw new Error(`无法访问音频流: HLS URL不可访问: ${probe.status} ${probe.statusText}`);
        }
        if (superseded()) return false;
        if (!(await hlsAttachment.attach(audio, playUrl)) || superseded()) return false;
      } else {
        audio.src = playUrl;
      }

      await waitUntilPlayable(audio, 10000);
      if (superseded()) return false;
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
    }
  }, [hlsAttachment, addToast]);
  
  // 随机选择一首歌
  const getRandomTrack = () => {
    if (playerState.playlist.length === 0) return null;
    
    // 获取当前播放歌曲的position
    const currentPosition = playerState.currentTrack?.position ?? -1;
    let randomPosition;
    
    // 如果播放列表只有一首歌，直接返回
    if (playerState.playlist.length === 1) {
      return playerState.playlist[0];
    }
    
    // 随机选择一个不同于当前播放歌曲的位置
    do {
      randomPosition = Math.floor(Math.random() * playerState.playlist.length);
    } while (randomPosition === currentPosition);
    
    // 根据position找到对应的歌曲
    return playerState.playlist.find(track => track.position === randomPosition) || null;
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
        duration: item.duration || 0,
        hlsUrl: hlsUrl,
        position: 0,
        isPlaying: true,
      }
    }));
  };

  // 获取当前歌曲在房间歌单中的索引
  const getCurrentRoomIndex = (roomPlaylist: RoomPlaylistItem[]): number => {
    const currentTrackId = String(playerState.currentTrack?.id || playerState.currentTrack?.neteaseId || '');
    return roomPlaylist.findIndex(item => parseRoomSongId(item.songId).id === currentTrackId || item.songId === currentTrackId);
  };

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
    playTrack(roomItemToTrack(item));
    dispatchSongChangeEvent(item);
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

    // 其他播放模式
    const currentPosition = playerState.currentTrack?.position ?? -1;
    let nextPosition = 0;

    if (currentPosition !== -1) {
      // 顺序播放模式，播放完最后一首后停止
      if (playerState.playMode === PlayMode.SEQUENTIAL && currentPosition === playerState.playlist.length - 1) {
        if (audioRef.current) {
          audioRef.current.pause();
          setPlayerState(prev => ({ ...prev, isPlaying: false }));
        }
        return false;
      }
      nextPosition = (currentPosition + 1) % playerState.playlist.length;
    }

    const nextTrack = playerState.playlist.find(track => track.position === nextPosition);
    if (nextTrack) {
      playTrack(nextTrack);
      return true;
    }
    return false;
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

    // 其他播放模式
    const currentPosition = playerState.currentTrack?.position ?? -1;
    let prevPosition = playerState.playlist.length - 1;

    if (currentPosition !== -1) {
      prevPosition = (currentPosition - 1 + playerState.playlist.length) % playerState.playlist.length;
    }

    const prevTrack = playerState.playlist.find(track => track.position === prevPosition);
    if (prevTrack) {
      playTrack(prevTrack);
      return true;
    }
    return false;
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
  
  // 播放/暂停切换
  const togglePlayPause = useCallback(() => {
    if (!audioRef.current) return;

    if (playerState.isPlaying) {
      audioRef.current.pause();
      setPlayerState(prev => ({ ...prev, isPlaying: false }));
    } else {
      if (playerState.currentTrack) {
        audioRef.current.play().then(() => {
          setPlayerState(prev => ({ ...prev, isPlaying: true }));
        }).catch(error => {
          console.error('播放失败:', error);
          setPlayerState(prev => ({ ...prev, isPlaying: false }));
        });
      }
    }
  }, [playerState.isPlaying, playerState.currentTrack]);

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
  
  // 更新播放列表中的特定歌曲的信息
  const updatePlaylistTrackInfo = useCallback((trackId: string | number, trackInfo: Partial<Track>) => {
    setPlayerState(prev => {
      const newPlaylist = prev.playlist.map(track => {
        const currentId = (track as any).neteaseId || (track as any).trackId || track.id;
        if (currentId === trackId) {
          return { ...track, ...trackInfo };
        }
        return track;
      });
      return { ...prev, playlist: newPlaylist };
    });
  }, [setPlayerState]);

  // 添加到播放列表
  const addToPlaylist = useCallback(async (track: Track) => {
    if (!currentUser) return;
    
    // 统一检查播放列表中是否已存在歌曲
    const trackExists = playerState.playlist.some(item => {
      // 检查不同来源的ID
      const itemId = (item as any).neteaseId || (item as any).trackId || item.id;
      const trackId = (track as any).neteaseId || (track as any).trackId || track.id;
      return itemId === trackId;
    });
    
    if (trackExists) {
      console.log('Track already exists in playlist:', track.title);
      addToast({
        message: `《${track.title}》已在播放列表中`,
        type: 'info',
        duration: 3000,
      });
      return;
    }
    
    try {
      let playlistTrack: Track = track;
      // 1. 如果是网易云，先查详情
      if ((track as any).neteaseId || (track as any).source === 'netease') {
        const neteaseId = (track as any).neteaseId || track.id;
        try {
          const detailResponse = await fetch(`/api/netease/song/detail?ids=${neteaseId}`);
          const detailData = await detailResponse.json();
          if (detailData.success && detailData.data) {
            const detail = detailData.data;
            playlistTrack = {
              ...track,
              title: detail.name || track.title,
              artist: detail.ar ? detail.ar.map((a: { name: string }) => a.name).join(', ') : track.artist,
              album: detail.al ? detail.al.name : track.album,
              coverArtPath: 'https://p1.music.126.net/tzmGFZ0-DPOulXS97H5rmA==/18712588395102549.jpg', // mock
              neteaseId: neteaseId,
            };
          } else {
            playlistTrack = {
              ...track,
              coverArtPath: 'https://p1.music.126.net/tzmGFZ0-DPOulXS97H5rmA==/18712588395102549.jpg', // mock
              neteaseId: neteaseId,
            };
          }
        } catch (e) {
          playlistTrack = {
            ...track,
            coverArtPath: 'https://p1.music.126.net/tzmGFZ0-DPOulXS97H5rmA==/18712588395102549.jpg', // mock
            neteaseId: neteaseId,
          };
        }
      } else {
        // 本地歌曲保持原有逻辑，不mock封面
        playlistTrack = {
          ...track
        };
      }
      
      console.log('Adding to playlist:', playlistTrack);

      const requestData = {
        trackId: playlistTrack.source === 'netease' ? 0 : Number(playlistTrack.id),
        neteaseId: playlistTrack.source === 'netease' ? Number(playlistTrack.id) : 0,
        title: playlistTrack.title,
        artist: playlistTrack.artist || '',
        album: playlistTrack.album || '',
        coverArtPath: playlistTrack.coverArtPath,
        hlsPlaylistUrl: playlistTrack.hlsPlaylistUrl
      };

      const response = await fetch(`${backendUrl}/api/playlist`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          ...(authToken && { 'Authorization': `Bearer ${authToken}` }),
        },
        body: JSON.stringify(requestData),
      });

      // 检查401响应
      if (response.status === 401) {
        console.log('添加到播放列表收到401响应，触发登录重定向');
        authInterceptor.triggerUnauthorized();
        return;
      }

      if (!response.ok) {
        const errorData = await response.json().catch(() => ({ error: 'Unknown error' }));
        console.error('Server response:', errorData);
        throw new Error(errorData.error || `HTTP error ${response.status}`);
      }

      // 成功添加到后端后，重新获取播放列表以更新前端状态
      await fetchPlaylist();
      
      // 如果是网易云音乐歌曲，并且成功获取到详情，更新播放列表中的信息
      if (playlistTrack.neteaseId !== undefined) {
         // 延迟一小会儿，等待fetchPlaylist更新状态
         setTimeout(async () => {
           const updatedTrackInPlaylist = playerState.playlist.find(item => {
             const itemId = (item as any).neteaseId || item.id;
             return itemId === playlistTrack.neteaseId;
           });

           if (updatedTrackInPlaylist && (updatedTrackInPlaylist as any).neteaseId) {
             const neteaseIdStr = (updatedTrackInPlaylist as any).neteaseId.toString();
             
             // 直接调用获取详情的API，绕过Player组件的useEffect
             try {
                const detailResponse = await fetch(`${backendUrl}/api/netease/song/detail?ids=${neteaseIdStr}`);
                const detailData = await detailResponse.json();

                if(detailData.success && detailData.data) {
                    const detail = detailData.data;
                    // 调用PlayerContext中的updatePlaylistTrackInfo来更新播放列表中的歌曲信息
                    updatePlaylistTrackInfo(String(playlistTrack.neteaseId), {
                        title: detail.name,
                        artist: detail.ar ? detail.ar.map((a: { name: string }) => a.name).join(', ') : 'Unknown Artist',
                        album: detail.al ? detail.al.name : '未知专辑',
                        coverArtPath: detail.al && detail.al.picUrl ? detail.al.picUrl : '',
                    });
                } else {
                    console.warn(`Failed to fetch detail for newly added netease track ID ${playlistTrack.neteaseId}`, detailData.error);
                }
             } catch (detailError) {
                console.error(`Error fetching detail for newly added netease track ID ${playlistTrack.neteaseId}:`, detailError);
             }
           }
         }, 100); // 延迟100ms，确保playlist状态已更新
      }

      addToast({
        message: `《${track.title}》已添加到播放列表`,
        type: 'success',
        duration: 3000,
      });
    } catch (error) {
      console.error('Error adding to playlist:', error);
      addToast({
        message: error instanceof Error ? error.message : '添加到播放列表失败',
        type: 'error',
        duration: 5000,
      });
    }
  }, [currentUser, playerState.playlist, authToken, fetchPlaylist, addToast, updatePlaylistTrackInfo]);
  
  // 从播放列表移除
  const removeFromPlaylist = async (trackId: string | number) => {
    if (!currentUser) return;
    
    try {
      // 获取要删除的歌曲信息
      const trackToRemove = playerState.playlist.find(track => {
        const itemId = (track as any).neteaseId || (track as any).trackId || track.id;
        return itemId === trackId;
      });
      
      if (!trackToRemove) {
        console.error('Track not found in playlist:', trackId);
        addToast({
          message: '未找到要删除的歌曲',
          type: 'error',
          duration: 3000,
        });
        return;
      }

      // 根据歌曲类型选择正确的参数
      const isNeteaseTrack = (trackToRemove as any).neteaseId !== undefined;
      const queryParam = isNeteaseTrack ? 'neteaseId' : 'trackId';
      const idToRemove = isNeteaseTrack ? 
        (trackToRemove as any).neteaseId : 
        ((trackToRemove as any).trackId || trackToRemove.id);

      if (!idToRemove) {
        console.error('Invalid track ID:', trackId);
        addToast({
          message: '无效的歌曲ID',
          type: 'error',
          duration: 3000,
        });
        return;
      }
      
      const response = await fetch(`${backendUrl}/api/playlist?${queryParam}=${idToRemove}`, {
        method: 'DELETE',
        headers: {
          ...(authToken && { 'Authorization': `Bearer ${authToken}` })
        }
      });
      
      // 检查401响应
      if (response.status === 401) {
        console.log('移除播放列表收到401响应，触发登录重定向');
        authInterceptor.triggerUnauthorized();
        return;
      }
      
      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }
      
      await fetchPlaylist();
      addToast({
        message: '已从播放列表移除',
        type: 'success',
        duration: 3000,
      });
      
      // 如果删除的是当前播放的歌曲，切换到下一首
      if (playerState.currentTrack) {
        const currentId = (playerState.currentTrack as any).neteaseId || 
                         (playerState.currentTrack as any).trackId || 
                         playerState.currentTrack.id;
        if (currentId === trackId) {
          handleNext();
        }
      }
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
      const response = await fetch(`${backendUrl}/api/playlist?clear=true`, {
        method: 'DELETE',
        headers: {
          ...(authToken && { 'Authorization': `Bearer ${authToken}` })
        }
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
    }
  };
  
  // 随机播放下一首
  const handleShuffleNext = async () => {
    if (!currentUser) return;
    
    try {
      // 调用后端API打乱播放列表
      const response = await fetch(`${backendUrl}/api/playlist?shuffle=true`, {
        method: 'PUT',
        headers: {
          ...(authToken && { 'Authorization': `Bearer ${authToken}` })
        }
      });
      
      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }
      
      // 重新获取打乱后的播放列表
      await fetchPlaylist();
      
      // 获取当前播放歌曲的position
      const currentPosition = playerState.currentTrack?.position ?? -1;
      let nextPosition = 0;
      
      if (currentPosition !== -1) {
        // 计算下一个position
        nextPosition = (currentPosition + 1) % playerState.playlist.length;
      }
      
      // 根据position找到下一首歌
      const nextTrack = playerState.playlist.find(track => track.position === nextPosition);
      if (nextTrack) {
        console.log('Playing next track after shuffle:', nextTrack);
        playTrack(nextTrack);
      }
    } catch (error) {
      console.error('Failed to shuffle playlist:', error);
    }
  };
  
  // 添加所有歌曲到播放列表
  const addAllTracksToPlaylist = async () => {
    if (!currentUser) return;
    
    try {
      const response = await fetch(`${backendUrl}/api/playlist/all`, {
        method: 'POST',
        headers: {
          ...(authToken && { 'Authorization': `Bearer ${authToken}` })
        }
      });
      
      if (!response.ok) {
        throw new Error(`HTTP error ${response.status}`);
      }
      
      await fetchPlaylist();
    } catch (error) {
      console.error('Failed to add all tracks to playlist:', error);
    }
  };
  
  // 登录后加载播放列表；登出（含 401 被动登出）时停止出声：
  // 播放元素不在 DOM 里，不会随 Player 卸载而自动暂停
  useEffect(() => {
    if (currentUser) {
      fetchPlaylist();
      return;
    }
    playSeqRef.current++;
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
    
    const handleTimeUpdate = () => {
      progress.set({ currentTime: audio.currentTime, duration: audio.duration || 0 });
    };

    // 时长确定、跳转完成后保存：暂停状态下没有每秒一次的保存。时长变化时元素上的 currentTime
    // 可能还是 0（恢复路径的跳转尚未完成），只更新时长
    const handleDurationChange = () => {
      progress.set({ duration: audio.duration || 0 });
      schedulePersist();
    };
    
    const handleEnded = () => {
      // 房间模式下，只有房主才自动播放下一首
      if (isInRoomMode() && roomDataRef.current.permissions.isOwner) {
        handleRoomStep(1);
        return;
      }

      // 个人模式：根据播放模式处理歌曲结束后的行为
      switch (playerState.playMode) {
        case PlayMode.SEQUENTIAL:
          // 顺序播放：检查是否是最后一首
          const currentPosition = playerState.currentTrack?.position ?? -1;
          if (currentPosition === playerState.playlist.length - 1) {
            // 如果是最后一首，停止播放
            console.log('Reached end of playlist in sequential mode, stopping playback');
            setPlayerState(prev => ({ ...prev, isPlaying: false }));
          } else {
            // 不是最后一首，播放下一首
            handleNext();
          }
          break;
        case PlayMode.REPEAT_ALL:
          const currentPos = playerState.currentTrack?.position ?? -1;
          if (currentPos === playerState.playlist.length - 1) {
            // 如果是最后一首，从头开始播放
            const firstTrack = playerState.playlist.find(track => track.position === 0);
            if (firstTrack) {
              playTrack(firstTrack);
            }
          } else {
            handleNext();
          }
          break;
        case PlayMode.REPEAT_ONE:
          audio.currentTime = 0;
          audio.play().catch(error => console.error('Error replaying track:', error));
          break;
        case PlayMode.SHUFFLE:
          // 随机播放下一首
          const randomTrack = getRandomTrack();
          if (randomTrack) {
            console.log('Playing random track after ended:', randomTrack);
            playTrack(randomTrack);
          }
          break;
      }
    };
    
    const handleVolumeChange = () => {
      setPlayerState(prev => ({ 
        ...prev, 
        volume: audio.volume,
        muted: audio.muted
      }));
    };
    
    const handleLoadStart = () => {
      console.log('音频开始加载');
    };
    
    const handleCanPlay = () => {
      console.log('音频可以播放');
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
    audio.addEventListener('loadstart', handleLoadStart);
    audio.addEventListener('canplay', handleCanPlay);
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
      audio.removeEventListener('loadstart', handleLoadStart);
      audio.removeEventListener('canplay', handleCanPlay);
      audio.removeEventListener('error', handleError);
    };
  }, [playerState.playMode, playerState.playlist, playerState.currentTrack, playTrack, progress, schedulePersist]);

  // 组件卸载时卸下HLS实例
  useEffect(() => () => hlsAttachment.detach(), [hlsAttachment]);
  
  // 更新播放列表
  const updatePlaylist = (newPlaylist: Track[]) => {
    setPlayerState(prev => ({
      ...prev,
      playlist: newPlaylist.map((track, index) => ({
        ...track,
        position: index
      }))
    }));
  };

  // ==================== 房间听歌模式 ====================
  // 两个入口：RoomView 在用户操作时立即调用 enterRoomMode/exitRoomMode（不等服务端确认）；
  // RoomContext 的 'room-playlist-update' 事件带来服务端确认的模式，覆盖不经过这两个调用的变化（重新加入一个我仍在听歌模式的房间、不在房间页时房间消失）。

  const savePersonalSnapshot = useCallback(() => {
    const { playlist, currentTrack } = playerStateRef.current;
    personalSnapshotRef.current = { playlist: [...playlist], track: currentTrack, time: audio.currentTime };
  }, [audio]);

  // 用户在房间页进入听歌模式：暂停个人播放，播放器里的列表让位给房间
  const enterRoomMode = useCallback(() => {
    if (personalSnapshotRef.current) return;
    savePersonalSnapshot();
    audio.pause();
    setPlayerState(prev => ({ ...prev, playlist: [], currentTrack: null, isPlaying: false }));
    progress.set({ currentTime: 0 });
    refreshRoomSkip();
    addToast({ type: 'info', message: '已切换到房间播放列表', duration: 2000 });
  }, [audio, progress, savePersonalSnapshot, refreshRoomSkip, addToast]);

  // 退出听歌模式（切回聊天、离开或解散房间、房间消失）：恢复进入时的个人播放状态
  const exitRoomMode = useCallback(() => {
    const snapshot = personalSnapshotRef.current;
    if (!snapshot) return;
    personalSnapshotRef.current = null;
    audio.pause();
    setPlayerState(prev => ({
      ...prev,
      playlist: snapshot.playlist,
      currentTrack: snapshot.track,
      isPlaying: false,
    }));
    progress.set({ currentTime: snapshot.time });
    refreshRoomSkip();
    addToast({ type: 'info', message: '已恢复个人播放列表', duration: 2000 });
  }, [audio, progress, refreshRoomSkip, addToast]);

  // 只在服务端确认的模式发生变化时进入或退出（边沿触发）：RoomView 已乐观切换、确认尚未到达时，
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
    refreshRoomSkip();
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

  // 获取当前歌曲ID
  const currentSongId = playerState.currentTrack
    ? (playerState.currentTrack.neteaseId || playerState.currentTrack.id)
    : null;

  return (
    <PlayerProgressContext.Provider value={progress}>
    <PlayerContext.Provider
      value={{
        playerState,
        setPlayerState,
        playTrack,
        togglePlayPause,
        handleNext,
        handlePrevious,
        toggleMute,
        setVolume,
        togglePlayMode,
        seekTo,
        addToPlaylist,
        removeFromPlaylist,
        clearPlaylist,
        shufflePlaylist: handleShuffleNext,
        fetchPlaylist,
        addAllTracksToPlaylist,
        updatePlaylist,
        audioRef,
        isLoadingPlaylist,
        showPlaylist,
        setShowPlaylist,
        currentTrack: playerState.currentTrack,
        isPlaying: playerState.isPlaying,
        pauseTrack: () => {
          if (audioRef.current) {
            audioRef.current.pause();
            setPlayerState(prev => ({ ...prev, isPlaying: false }));
          }
        },
        resumeTrack: () => {
          if (audioRef.current) {
            audioRef.current.play();
            setPlayerState(prev => ({ ...prev, isPlaying: true }));
          }
        },
        stopTrack: () => {
          if (audioRef.current) {
            audioRef.current.pause();
            audioRef.current.currentTime = 0;
            setPlayerState(prev => ({ ...prev, isPlaying: false }));
            progress.set({ currentTime: 0 });
          }
        },
        currentSongId,
        canSkip: roomSkip ?? playerState.playlist.length >= 2,
        enterRoomMode,
        exitRoomMode,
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