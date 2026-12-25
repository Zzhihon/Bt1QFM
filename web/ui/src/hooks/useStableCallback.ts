import { useCallback, useLayoutEffect, useRef } from 'react';

/**
 * 返回一个身份始终不变的函数，调用时执行最近一次渲染传入的 fn。
 * 用于交给 React.memo 列表行的回调：回调每次渲染换一个身份，memo 就失效，每一行都跟着重渲染。
 * 只能在事件处理里调用（渲染期间调用拿到的可能是上一次的 fn）。
 */
export function useStableCallback<A extends unknown[], R>(fn: (...args: A) => R): (...args: A) => R {
  const latest = useRef(fn);
  useLayoutEffect(() => {
    latest.current = fn;
  });
  return useCallback((...args: A) => latest.current(...args), []);
}
