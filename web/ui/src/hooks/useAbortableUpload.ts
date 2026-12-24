import { useCallback, useEffect, useRef } from 'react';

/**
 * 上传请求跟着表单走：点“取消”或表单被关掉（卸载）时中止（曲库上传与专辑上传共用）。
 * 原来“取消”只关掉表单，请求照样传完，过一会儿又弹出“歌曲上传成功”。
 * 文件传完之前中止，服务端收不到完整的表单，什么也不建；已经传完、服务端正在处理时中止，服务端照样处理完
 */
export function useAbortableUpload() {
  const controller = useRef<AbortController | null>(null);
  useEffect(() => () => controller.current?.abort(), []);

  /** 开始一次上传，返回交给 fetch 的 signal；上传失败时用 signal.aborted 区分是不是被取消的 */
  const begin = useCallback(() => {
    controller.current = new AbortController();
    return controller.current.signal;
  }, []);
  const abort = useCallback(() => controller.current?.abort(), []);

  return { begin, abort };
}
