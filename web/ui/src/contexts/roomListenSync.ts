import { useCallback, useEffect, useRef, useState } from 'react';
import { usePlayer } from './PlayerContext';
import { useToast } from './ToastContext';
import type { MasterModeData, MasterSyncData, RoomInfo, RoomMember, SongChangeData } from '../types';
import { roomSongIdOf, roomSongToTrack, sameStream, trackStreamUrl } from '../utils/stream';

type RoomMode = 'chat' | 'listen';
type MasterReport = Omit<MasterSyncData, 'serverTime' | 'masterId' | 'masterName'>;

export interface ListenSyncRoom {
  currentRoom: RoomInfo | null;
  myMember: RoomMember | null;
  isConnected: boolean;
  isOwner: boolean;
  postMode: (mode: RoomMode) => Promise<boolean>; // 只通知服务端，不碰播放器
  reportMasterPlayback: (data: MasterReport) => void;
}

// 一起听的同步：房主上报播放状态并应答状态请求；听众跟随房主与有权限成员的切歌；房主退出听歌模式时听众跟着退出。
// 由 RoomProvider 挂载一次：听歌模式跨页面保留，同步也不能随房间页卸载——
// 原来挂在 RoomView 上，听众在别的页面时不跟房主切歌，房主在别的页面时不上报、不应答新成员（T-WEB-32）
export function useListenSync({ currentRoom, myMember, isConnected, isOwner, postMode, reportMasterPlayback }: ListenSyncRoom) {
  const { addToast } = useToast();
  const { enterRoomMode, exitRoomMode, playerState, playTrack, seekTo, pauseTrack, resumeTrack, audioRef } = usePlayer();

  const [isSyncing, setIsSyncing] = useState(false); // 是否正在同步中
  const lastReportedStreamRef = useRef<string | null>(null); // 上次上报的歌曲的流地址（来源与 ID 一起才认得出是哪首）
  const songChangeSilenceRef = useRef(false); // 切歌静默期标记，避免 song_change 后被 master_sync 覆盖
  const songChangeSilenceTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null); // 静默期定时器
  const masterReportPausedRef = useRef(false); // 房主上报暂停标记，避免切歌期间上报旧状态
  const masterReportPauseTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null); // 上报暂停定时器

  // 我在房间里的模式。切换请求进行中时按要切到的模式算：播放器在请求发出前就已切过去，同步要与它一致——
  // 否则房主切回聊天的那一刻，换回的个人歌会被当成房间的歌上报一次，听众跟着放房主的个人歌
  const [pendingMode, setPendingMode] = useState<RoomMode | null>(null);
  const myMode = pendingMode ?? myMember?.mode;

  // 切换我在房间里的模式：先切换播放器（不等服务端确认，切换后立即点下一首也按新模式走），
  // 再通知服务端；请求失败时撤销切换，让播放器与服务端保持一致。
  // 请求期间已离开这个房间（离开、登出）时不撤销：那时播放器该留在个人模式
  const roomIdRef = useRef(currentRoom?.id);
  roomIdRef.current = currentRoom?.id;
  const switchMode = useCallback(async (mode: RoomMode): Promise<boolean> => {
    const applyToPlayer = (listen: boolean) => (listen ? enterRoomMode() : exitRoomMode());
    const roomId = roomIdRef.current;
    setPendingMode(mode);
    applyToPlayer(mode === 'listen');
    const ok = await postMode(mode);
    setPendingMode(null);
    if (ok) return true;
    if (roomIdRef.current === roomId) applyToPlayer(mode !== 'listen');
    addToast({ type: 'error', message: '切换模式失败，请重试', duration: 3000 });
    return false;
  }, [enterRoomMode, exitRoomMode, postMode, addToast]);

  // 进入房间后自动处理模式切换：每次进房只处理一次（不随房间页重新挂载再来一遍）
  const hasAutoSwitchedRef = useRef(false);
  useEffect(() => {
    if (!currentRoom) {
      hasAutoSwitchedRef.current = false;
      return;
    }
    if (!myMember || !isConnected || hasAutoSwitchedRef.current) return;
    hasAutoSwitchedRef.current = true;

    // 如果已经是 listen 模式，不需要处理
    if (myMember.mode === 'listen') return;

    if (isOwner) {
      // 房主自动切换到听歌模式
      switchMode('listen').then((ok) => {
        if (ok) addToast({ type: 'info', message: '已自动切换到一起听模式', duration: 3000 });
      });
    } else {
      // 其他用户提示切换
      addToast({
        type: 'info',
        message: '点击右上角切换到「一起听」模式，与房主同步播放',
        duration: 5000,
      });
    }
  }, [currentRoom, myMember, isConnected, isOwner, switchMode, addToast]);

  // 房主上报的播放状态，在上报的那一刻读取：进度、时长与是否在播放取自音频元素（上报由它的事件触发），
  // 歌曲取自最近一次渲染的 playerState。它不依赖随进度变化的值，所以下面的上报 effect
  // 不会因进度变化而重建——重建时会立即上报一次，曾让上报从每 5 秒一次变成每秒十几次
  const playerStateRef = useRef(playerState);
  playerStateRef.current = playerState;
  const buildSyncData = useCallback((): MasterReport | null => {
    const { currentTrack, isPlaying } = playerStateRef.current;
    if (!currentTrack) return null;
    const audio = audioRef?.current;
    return {
      songId: roomSongIdOf(currentTrack),
      songName: currentTrack.title,
      artist: currentTrack.artist || '',
      cover: currentTrack.coverArtPath || '',
      duration: Math.round((audio && Number.isFinite(audio.duration) ? audio.duration : 0) * 1000), // 转为毫秒
      position: audio ? audio.currentTime : 0,
      isPlaying: audio ? !audio.paused : isPlaying,
      hlsUrl: trackStreamUrl(currentTrack) || '',
    };
  }, [audioRef]);

  // 房主事件驱动上报 + 兜底定时上报
  useEffect(() => {
    // 只有房主在听歌模式时才上报
    if (!isOwner || !isConnected || !currentRoom || myMode !== 'listen') return;
    const audio = audioRef?.current;
    if (!audio) return;

    const doReport = () => {
      // 如果上报被暂停（正在切歌），跳过本次上报
      if (masterReportPausedRef.current) {
        console.log('[房主上报] 切歌期间暂停上报，跳过');
        return;
      }
      const syncData = buildSyncData();
      if (syncData) {
        reportMasterPlayback(syncData);
      }
    };

    // 立即上报一次；之后播放、暂停、拖动完成时各上报一次
    doReport();
    audio.addEventListener('play', doReport);
    audio.addEventListener('pause', doReport);
    audio.addEventListener('seeked', doReport);

    // 兜底：播放时每 5 秒上报一次
    const timer = setInterval(() => {
      if (!audio.paused) {
        doReport();
      }
    }, 5000);

    return () => {
      audio.removeEventListener('play', doReport);
      audio.removeEventListener('pause', doReport);
      audio.removeEventListener('seeked', doReport);
      clearInterval(timer);
    };
  }, [isOwner, isConnected, currentRoom, myMode, audioRef, buildSyncData, reportMasterPlayback]);

  // 监听歌曲变化，房主立即上报
  const playingStream = playerState.currentTrack && trackStreamUrl(playerState.currentTrack);
  useEffect(() => {
    if (!isOwner || !isConnected || myMode !== 'listen' || !playingStream) return;
    if (lastReportedStreamRef.current === playingStream) return;
    console.log('[房主上报] 切换歌曲:', playingStream);
    lastReportedStreamRef.current = playingStream;

    const syncData = buildSyncData();
    if (syncData) {
      syncData.position = 0; // 新歌从头开始
      reportMasterPlayback(syncData);
    }
  }, [isOwner, isConnected, myMode, playingStream, buildSyncData, reportMasterPlayback]);

  // 监听房主模式变更事件
  useEffect(() => {
    const handleMasterModeChange = (event: CustomEvent<MasterModeData>) => {
      const { mode } = event.detail;
      console.log('[房间] 房主模式变更:', mode);

      // 房主自己不需要收到这个提示
      if (isOwner) return;

      // 如果房主切换到聊天模式，且当前用户在听歌模式，自动切换到聊天模式
      if (mode === 'chat' && myMode === 'listen') {
        console.log('[房间] 房主退出听歌模式，自动切换到聊天模式');
        switchMode('chat').then((ok) => {
          if (ok) addToast({ type: 'info', message: '房主已退出听歌模式，已自动切换到聊天模式', duration: 3000 });
        });
      } else if (mode === 'chat') {
        // 用户本身在聊天模式，但也提示房主状态变化
        addToast({
          type: 'info',
          message: '房主已退出听歌模式',
          duration: 2000,
        });
      } else if (mode === 'listen') {
        // 房主进入听歌模式
        addToast({
          type: 'info',
          message: '房主已开启听歌模式，可切换到听歌模式一起听',
          duration: 3000,
        });
      }
    };

    window.addEventListener('room-master-mode-change', handleMasterModeChange as EventListener);
    return () => {
      window.removeEventListener('room-master-mode-change', handleMasterModeChange as EventListener);
    };
  }, [myMode, isOwner, switchMode, addToast]);

  // 监听房主请求事件（房主收到后立即上报）。只在听歌模式下应答：聊天模式下放的是房主的个人歌，不是房间的
  useEffect(() => {
    if (!isOwner || myMode !== 'listen') return;

    const handleMasterRequest = () => {
      console.log('[房主] 收到状态请求，立即上报');
      const syncData = buildSyncData();
      if (syncData) {
        reportMasterPlayback(syncData);
      }
    };

    window.addEventListener('room-master-request', handleMasterRequest);
    return () => {
      window.removeEventListener('room-master-request', handleMasterRequest);
    };
  }, [isOwner, myMode, buildSyncData, reportMasterPlayback]);

  // 房间模式下的上一首/下一首与房主的自动下一首都由 PlayerContext（handleRoomStep）处理
  // PlayerContext 会通过 player-song-change 事件通知 RoomContext 发送 WebSocket 消息

  // 处理房主同步消息：只有听歌模式的非房主用户才需要同步
  useEffect(() => {
    if (isOwner || myMode !== 'listen') return;

    const handleMasterSync = (event: CustomEvent<MasterSyncData>) => {
      // 如果在静默期内（刚收到 song_change），忽略 master_sync 避免被覆盖
      if (songChangeSilenceRef.current) {
        console.log('[听歌模式] 静默期内，忽略 master_sync');
        return;
      }

      const syncData = event.detail;
      const audio = audioRef?.current;

      // 检查是否需要切换歌曲：按房主那首歌的来源与 ID 比较（本地歌的来源只在 hlsUrl 里）
      const masterTrack = roomSongToTrack(syncData);
      if (trackStreamUrl(masterTrack) && !sameStream(masterTrack, playerState.currentTrack)) {
        // 需要切换歌曲 - 这是重要的同步操作
        setIsSyncing(true);
        console.log('[听歌模式] 切换歌曲:', syncData.songName);
        // 从房主的进度加载，按房主的播放状态决定是否出声。期间退出听歌模式会作废这次加载
        playTrack(masterTrack, { startAt: syncData.position, autoplay: syncData.isPlaying })
          .finally(() => setIsSyncing(false));
      } else if (audio) {
        // 同一首歌 - 同步播放状态。两者都可重复调用；这首歌还在加载时，它们改写的是加载完是否出声
        if (syncData.isPlaying) resumeTrack();
        else pauseTrack();

        // 同步进度（差异 > 3 秒才同步，提高阈值减少频繁 seek）
        const positionDiff = Math.abs(audio.currentTime - syncData.position);
        if (positionDiff > 3) {
          setIsSyncing(true);
          console.log('[听歌模式] 同步进度:', syncData.position);
          seekTo(syncData.position);
          setTimeout(() => setIsSyncing(false), 500);
        }
      }
    };

    window.addEventListener('room-master-sync', handleMasterSync as EventListener);
    return () => {
      window.removeEventListener('room-master-sync', handleMasterSync as EventListener);
    };
  }, [isOwner, myMode, playerState.currentTrack, audioRef, playTrack, seekTo, pauseTrack, resumeTrack]);

  // 处理切歌同步消息（来自任何有权限用户的切歌）。听歌模式的用户都要跟着切，房主也是：
  // 房主同步切换后，master_report 才会上报新歌曲。聊天模式下不跟（房主也不跟），否则个人播放会被房间的歌顶掉
  useEffect(() => {
    if (myMode !== 'listen') return;

    const handleSongChange = (event: CustomEvent<SongChangeData>) => {
      const songData = event.detail;
      const nextTrack = roomSongToTrack(songData);
      const nextStream = trackStreamUrl(nextTrack);

      // 切歌者的本地已经开始播放了，不需要再同步
      if (sameStream(nextTrack, playerState.currentTrack)) {
        console.log('[切歌同步] 同一首歌，跳过');
        return;
      }

      console.log('[切歌同步] 收到切歌消息:', songData.songName, '来自:', songData.changedByName, '我是房主:', isOwner);

      // 设置静默期：5 秒内忽略 master_sync，避免被房主旧状态覆盖
      if (songChangeSilenceTimerRef.current) {
        clearTimeout(songChangeSilenceTimerRef.current);
      }
      songChangeSilenceRef.current = true;
      songChangeSilenceTimerRef.current = setTimeout(() => {
        songChangeSilenceRef.current = false;
        console.log('[切歌同步] 静默期结束');
      }, 5000);

      // 如果是房主，立即暂停上报，避免在切歌过程中上报旧状态
      // 这必须在 playTrack 之前设置，因为 playTrack 可能会触发上报事件
      if (isOwner) {
        lastReportedStreamRef.current = nextStream;
        masterReportPausedRef.current = true;
        console.log('[房主] 收到切歌，暂停上报');

        if (masterReportPauseTimerRef.current) {
          clearTimeout(masterReportPauseTimerRef.current);
        }
        // 3秒后恢复上报（足够新歌曲加载完成），恢复后立即上报一次新状态
        masterReportPauseTimerRef.current = setTimeout(() => {
          masterReportPausedRef.current = false;
          console.log('[房主] 切歌完成，恢复上报');
          const newSyncData = buildSyncData();
          if (newSyncData && newSyncData.hlsUrl === nextStream) {
            reportMasterPlayback(newSyncData);
          }
        }, 3000);
      }

      // 从切歌时的进度加载，按切歌者的播放状态决定是否出声。期间退出听歌模式会作废这次加载
      setIsSyncing(true);
      playTrack(nextTrack, { startAt: songData.position, autoplay: songData.isPlaying })
        .finally(() => setIsSyncing(false));
    };

    window.addEventListener('room-song-change', handleSongChange as EventListener);
    return () => {
      window.removeEventListener('room-song-change', handleSongChange as EventListener);
    };
  }, [myMode, playerState.currentTrack, playTrack, isOwner, buildSyncData, reportMasterPlayback]);

  // 监听本地切歌事件（授权用户自己切歌时立即进入静默期）
  // 这是关键：在发送 song_change 消息的同时立即进入静默期，避免被房主的旧状态覆盖
  useEffect(() => {
    // 只有有权限的用户（非房主但有 canControl 权限）才需要监听
    const canControl = myMember?.canControl || false;
    if (isOwner || !canControl || myMode !== 'listen') return;

    const handleLocalSongChange = () => {
      console.log('[授权用户] 本地切歌，立即进入静默期');
      if (songChangeSilenceTimerRef.current) {
        clearTimeout(songChangeSilenceTimerRef.current);
      }
      songChangeSilenceRef.current = true;
      songChangeSilenceTimerRef.current = setTimeout(() => {
        songChangeSilenceRef.current = false;
        console.log('[授权用户] 静默期结束');
      }, 5000);
    };

    window.addEventListener('player-song-change', handleLocalSongChange);
    return () => {
      window.removeEventListener('player-song-change', handleLocalSongChange);
    };
  }, [isOwner, myMember?.canControl, myMode]);

  // 卸载时清理定时器
  useEffect(() => {
    return () => {
      if (songChangeSilenceTimerRef.current) {
        clearTimeout(songChangeSilenceTimerRef.current);
      }
      if (masterReportPauseTimerRef.current) {
        clearTimeout(masterReportPauseTimerRef.current);
      }
    };
  }, []);

  return { isSyncing, switchMode };
}
