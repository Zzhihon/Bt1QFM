import { useCallback, useEffect, useRef, useState } from 'react';
import { FormResponse, postForm } from '../utils/http';

/** idle：没有在上传；sending：文件还在传；processing：文件已传完，等服务端处理 */
export type UploadPhase = 'idle' | 'sending' | 'processing';

/**
 * 表单上传（曲库上传与专辑上传共用），经 XHR 发出，分得清文件传完没有：
 * - sending：点“取消”或表单被关掉（卸载）时中止。服务端收不到完整的表单，什么也不建；
 * - processing：文件已传完，这时中止拦不住服务端处理、保存。所以不再中止，“取消”禁用，表单被关掉也让请求跑完。
 * 原来用 fetch，分不清这两种：传完后点取消，服务端照样收下，前端却提示已取消，用户再传一份
 */
export function useFormUpload() {
  const [phase, setPhase] = useState<UploadPhase>('idle');
  const [progress, setProgress] = useState(0); // 已发出的比例，0～1
  // 还在传时中止这次上传；传完后置空
  const abortSending = useRef<(() => void) | null>(null);
  useEffect(() => () => abortSending.current?.(), []);

  /** 上传 form；被取消时以 AbortError 结束（用 isAbortError 判断） */
  const send = useCallback(async (url: string, form: FormData): Promise<FormResponse> => {
    const controller = new AbortController();
    abortSending.current = () => controller.abort();
    setPhase('sending');
    setProgress(0);
    try {
      return await postForm(url, form, {
        signal: controller.signal,
        onProgress: setProgress,
        onSent: () => {
          abortSending.current = null;
          setPhase('processing');
        },
      });
    } finally {
      abortSending.current = null;
      setPhase('idle');
    }
  }, []);

  /** 取消还在传的上传；文件已传完时什么也不做 */
  const abort = useCallback(() => abortSending.current?.(), []);

  return { phase, progress, send, abort };
}

export const isAbortError = (error: unknown): boolean => error instanceof DOMException && error.name === 'AbortError';
