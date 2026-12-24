import { useCallback, useSyncExternalStore } from 'react';

/** 媒体查询此刻是否命中，窗口尺寸变化时随之更新。用来只渲染当前布局的一棵组件树：CSS 藏起来的那棵照样挂载、照样取数据 */
export function useMediaQuery(query: string): boolean {
  const subscribe = useCallback((onChange: () => void) => {
    const list = window.matchMedia(query);
    list.addEventListener('change', onChange);
    return () => list.removeEventListener('change', onChange);
  }, [query]);
  return useSyncExternalStore(subscribe, () => window.matchMedia(query).matches);
}
