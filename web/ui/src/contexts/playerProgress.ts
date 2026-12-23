// 播放进度（当前秒数与时长）。播放时 timeupdate 每秒触发数次（Chrome 约 4 次），进度因此单独放在这个 store 里：
// 只有用 usePlayerProgress() 订阅的组件（进度条、时间、歌词）随之渲染。放进 PlayerContext 的 state，
// 所有 usePlayer() 的组件都会随进度重渲染（曲库页 30 首歌时实测每秒 3600 多次组件渲染）。
import { createContext, useContext, useSyncExternalStore } from 'react';

export interface PlayerProgress {
  currentTime: number; // 秒
  duration: number; // 秒；未知时为 0
}

export interface ProgressStore {
  get: () => PlayerProgress;
  set: (next: Partial<PlayerProgress>) => void;
  subscribe: (listener: () => void) => () => void;
}

export const createProgressStore = (initial: PlayerProgress): ProgressStore => {
  let state = initial;
  const listeners = new Set<() => void>();
  return {
    get: () => state,
    set: (next) => {
      const merged = { ...state, ...next };
      if (merged.currentTime === state.currentTime && merged.duration === state.duration) return;
      state = merged;
      listeners.forEach((listener) => listener());
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
};

export const PlayerProgressContext = createContext<ProgressStore | null>(null);

export const usePlayerProgress = (): PlayerProgress => {
  const store = useContext(PlayerProgressContext);
  if (!store) {
    throw new Error('usePlayerProgress must be used within a PlayerProvider');
  }
  return useSyncExternalStore(store.subscribe, store.get);
};
