// HLS 播放的唯一入口。本文件只允许 `import type` hls.js：值导入会把它（gzip 约 160 kB）拉回首屏，
// 由 scripts/check-conventions.mjs 强制。
import type Hls from 'hls.js';
import type { ErrorData, HlsConfig } from 'hls.js';
import { seekWhenLoaded } from './media';

type HlsClass = typeof Hls;

let hlsModule: Promise<HlsClass> | null = null;

// 第一次播放 HLS 时才下载 hls.js；下载失败不缓存，下次播放会重试。
const loadHls = (): Promise<HlsClass> => {
  hlsModule ??= import('hls.js').then(
    (m) => m.default,
    (error) => {
      hlsModule = null;
      throw error;
    },
  );
  return hlsModule;
};

const HLS_CONFIG: Partial<HlsConfig> = {
  debug: false,
  enableWorker: false,
  lowLatencyMode: false,
  backBufferLength: 90,
  maxBufferLength: 30,
  maxMaxBufferLength: 600,
  maxBufferSize: 60 * 1000 * 1000,
  maxBufferHole: 0.5,
};

/**
 * 一个媒体元素上的 HLS 播放：同一时刻至多一个 hls.js 实例。
 * 支持 MSE 的浏览器用 hls.js，否则交给原生 HLS（iOS Safari）。
 */
export class HlsAttachment {
  private hls: Hls | null = null;
  /** 原生 HLS 时挂了音源的元素（hls.js 的实例销毁时自己会卸下音源） */
  private nativeMedia: HTMLMediaElement | null = null;
  private generation = 0;

  /**
   * 把 url 挂到 media 上，从 startAt 秒开始。
   * 返回 false 表示等待 hls.js 下载期间又有更晚的 attach/detach，这次挂载已作废。
   */
  async attach(media: HTMLMediaElement, url: string, startAt = 0): Promise<boolean> {
    const generation = ++this.generation;
    const HlsPlayer = await loadHls();
    if (generation !== this.generation) return false;

    this.destroy();
    if (!HlsPlayer.isSupported()) {
      if (!media.canPlayType('application/vnd.apple.mpegurl')) {
        throw new Error('浏览器不支持HLS播放');
      }
      media.src = url;
      this.nativeMedia = media;
      seekWhenLoaded(media, startAt);
      return true;
    }

    const hls = new HlsPlayer({ ...HLS_CONFIG, startPosition: startAt > 0 ? startAt : -1 });
    hls.on(HlsPlayer.Events.ERROR, (_event, data) => this.recover(HlsPlayer, hls, data));
    hls.loadSource(url);
    hls.attachMedia(media);
    this.hls = hls;
    return true;
  }

  /** 卸下当前音源（之后元素的 readyState 为 HAVE_NOTHING），并作废尚未完成的 attach。 */
  detach(): void {
    this.generation++;
    this.destroy();
  }

  private destroy(): void {
    this.hls?.destroy();
    this.hls = null;
    if (this.nativeMedia) {
      this.nativeMedia.removeAttribute('src');
      this.nativeMedia.load();
      this.nativeMedia = null;
    }
  }

  private recover(HlsPlayer: HlsClass, hls: Hls, data: ErrorData): void {
    if (!data.fatal) return;
    console.error('❌ HLS致命错误:', data.type, data.details);
    switch (data.type) {
      case HlsPlayer.ErrorTypes.NETWORK_ERROR:
        hls.startLoad();
        break;
      case HlsPlayer.ErrorTypes.MEDIA_ERROR:
        hls.recoverMediaError();
        break;
      default:
        if (this.hls === hls) this.destroy();
    }
  }
}
