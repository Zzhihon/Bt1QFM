import { authorizationFor, handleUnauthorized } from './authInterceptor';

// 失败响应里能给人看的那句话。服务端用 http.Error 回错误，是 text/plain 的一句固定文案；
// 别的不是：后端重启时 nginx 回的 502/504 是一整页 HTML，原来原样显示在提示和表单里
export async function responseErrorMessage(response: Response, fallback: string): Promise<string> {
  if (!response.headers.get('Content-Type')?.startsWith('text/plain')) return fallback;
  const text = await response.text().catch(() => '');
  return text.trim() || fallback;
}

/** postForm 的结果：状态码与响应体原文 */
export interface FormResponse {
  ok: boolean;
  status: number;
  body: string;
}

interface PostFormOptions {
  signal?: AbortSignal;
  /** 请求体已发出的比例（0～1） */
  onProgress?: (sent: number) => void;
  /** 请求体全部发出：之后中止也拦不住服务端处理、保存 */
  onSent?: () => void;
}

/**
 * 用 XHR 发出一个表单（上传文件）：fetch 不报告请求体传了多少、是否传完。
 * 它不经过 authInterceptor 包装的 window.fetch，令牌与 401 按同样的规则处理（authorizationFor、handleUnauthorized）。
 * signal 中止时以 AbortError 结束，网络错误时以 TypeError 结束；收到 401 跳去登录页时一直不结束，与 fetch 一样
 */
export function postForm(url: string, form: FormData, { signal, onProgress, onSent }: PostFormOptions = {}): Promise<FormResponse> {
  return new Promise((resolve, reject) => {
    const aborted = () => new DOMException('上传已中止', 'AbortError');
    if (signal?.aborted) {
      reject(aborted());
      return;
    }
    const xhr = new XMLHttpRequest();
    xhr.open('POST', url);
    const authorization = authorizationFor(url);
    if (authorization) xhr.setRequestHeader('Authorization', authorization);
    xhr.upload.onprogress = (event) => {
      if (event.lengthComputable && event.total > 0) onProgress?.(event.loaded / event.total);
    };
    xhr.upload.onload = () => onSent?.();
    xhr.onload = () => {
      if (xhr.status === 401 && handleUnauthorized(url)) return;
      resolve({ ok: xhr.status >= 200 && xhr.status < 300, status: xhr.status, body: xhr.responseText });
    };
    xhr.onerror = () => reject(new TypeError(`上传 ${url} 失败`));
    xhr.onabort = () => reject(aborted());
    signal?.addEventListener('abort', () => xhr.abort(), { once: true });
    xhr.send(form);
  });
}
