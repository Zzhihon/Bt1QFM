import { useCallback, useRef, useState } from 'react';

// usePendingKeys 按 key 记下进行中的异步操作：同一个 key 进行中时再调用 run 不会重复执行，直接返回 undefined；
// isPending(key) 供按钮禁用。是否进行中按 ref 判断：同一帧里的两次点击，第二次也看得到第一次的记录（state 要等重新渲染）
export function usePendingKeys<K>() {
  const pendingRef = useRef(new Set<K>());
  const [pending, setPending] = useState<ReadonlySet<K>>(() => new Set());

  const run = useCallback(async <T>(key: K, task: () => Promise<T>): Promise<T | undefined> => {
    if (pendingRef.current.has(key)) return undefined;
    pendingRef.current.add(key);
    setPending(new Set(pendingRef.current));
    try {
      return await task();
    } finally {
      pendingRef.current.delete(key);
      setPending(new Set(pendingRef.current));
    }
  }, []);

  const isPending = useCallback((key: K) => pending.has(key), [pending]);
  return { run, isPending };
}
