// 媒体元素上与具体格式无关的等待与跳转。

/** 媒体数据就绪后跳到 startAt 秒；若在此之前已经换源（下一首），不再跳转。 */
export const seekWhenLoaded = (media: HTMLMediaElement, startAt: number): void => {
  if (startAt <= 0) return;
  const src = media.src;
  media.addEventListener('loadeddata', () => {
    if (media.src === src) media.currentTime = startAt;
  }, { once: true });
};

/** 等到 media 可以播放；元素报错、超时或 signal 中止则拒绝。结束时清理监听器与定时器。 */
export const waitUntilPlayable = (media: HTMLMediaElement, timeoutMs: number, signal?: AbortSignal): Promise<void> =>
  new Promise((resolve, reject) => {
    if (media.readyState >= HTMLMediaElement.HAVE_FUTURE_DATA) {
      resolve();
      return;
    }
    if (signal?.aborted) {
      reject(new Error('音频加载已取消'));
      return;
    }
    const finish = (error?: Error) => {
      clearTimeout(timer);
      media.removeEventListener('canplay', onReady);
      media.removeEventListener('error', onError);
      signal?.removeEventListener('abort', onAbort);
      if (error) reject(error);
      else resolve();
    };
    const onReady = () => finish();
    const onError = () => finish(new Error('音频加载失败'));
    const onAbort = () => finish(new Error('音频加载已取消'));
    const timer = setTimeout(() => finish(new Error('音频加载超时')), timeoutMs);
    media.addEventListener('canplay', onReady);
    media.addEventListener('error', onError);
    signal?.addEventListener('abort', onAbort);
  });
