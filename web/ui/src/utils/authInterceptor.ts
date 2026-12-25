// 认证拦截器：应用里所有 fetch 都经过它（main.tsx 在渲染前安装一次）；XHR 上传（utils/http.ts 的 postForm）按同样的规则处理。
// - 给发往本站（后端与页面同源，见 utils/socket.ts 的 wsUrl）的请求附上本标签页的令牌，调用方不用自己写 Authorization 头；
// - 收到 401 时清除登录态并整页跳到登录页，调用方不用自己处理 401。
// 本标签页的登录令牌，由 AuthContext 在加载、登录、登出时设置。localStorage 由所有标签页共用：
// 另一个标签页换了账号，本页仍按本页登录的账号发请求，与本页显示的用户、房间与聊天的 WebSocket 一致；刷新后才换成最新的
let sessionToken: string | null = null;
export const setSessionToken = (token: string | null): void => {
  sessionToken = token;
};
export const getSessionToken = (): string | null => sessionToken;

// 本页是否已经为 401 跳去登录页
let leftForLogin = false;

const requestUrl = (input: RequestInfo | URL): string =>
  typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;

// 令牌只发给本站：第三方源（外部资源、上游接口）不能拿到 JWT
const carriesToken = (url: string): boolean => new URL(url, window.location.href).origin === window.location.origin;

// 登录、注册接口的 401 是“用户名或密码错误”，交给调用方显示
const ownsUnauthorized = (url: string): boolean =>
  ['/api/auth/login', '/api/auth/register', '/login', '/register'].some((path) => url.includes(path));

// 应用部署在子路径（vite base，如 /1qfm/）下，登录页路径要带上它
const appPath = (route: string): string => `${import.meta.env.BASE_URL}${route}`;

const clearSession = () => {
  sessionToken = null;
  localStorage.removeItem('authToken');
  localStorage.removeItem('currentUser');
  localStorage.removeItem('playerState');
  sessionStorage.removeItem('authToken');
  sessionStorage.removeItem('currentUser');
};

// 整页跳到登录页；已经在登录页、注册页时不跳，返回 false
const redirectToLogin = (): boolean => {
  const currentPath = window.location.pathname;
  if (currentPath === appPath('login') || currentPath === appPath('register')) return false;
  leftForLogin = true;
  window.location.href = appPath('login');
  return true;
};

/** 发往 url 的请求要带的 Authorization 头：本标签页已登录、且发往本站时才有 */
export const authorizationFor = (url: string): string | null =>
  sessionToken && carriesToken(url) ? `Bearer ${sessionToken}` : null;

/**
 * 发往 url 的请求收到了 401：清除登录态、整页跳到登录页（登录、注册接口的 401 除外，交给调用方）。
 * 跳走了返回 true：页面马上离开，这次请求的结果已经没有用了，调用方不必再处理
 */
export const handleUnauthorized = (url: string): boolean => {
  if (ownsUnauthorized(url)) return false;
  console.log('[Auth] 检测到401响应，清除登录态并跳转到登录页面');
  clearSession();
  return redirectToLogin();
};

// 页面跳走前一直不结束；调用方中止请求（如探测超时）时照常以中止的原因结束
const untilAborted = (signal: AbortSignal | null | undefined): Promise<Response> =>
  new Promise((_, reject) => {
    if (signal?.aborted) reject(signal.reason);
    signal?.addEventListener('abort', () => reject(signal.reason), { once: true });
  });

export function installAuthInterceptor(): void {
  const originalFetch = window.fetch;
  sessionToken = localStorage.getItem('authToken');

  // 跳去登录页后按后退键，浏览器可能从往返缓存里原样恢复本页：登录态已清除，还有请求停在半路，整页重新加载
  window.addEventListener('pageshow', (event) => {
    if (event.persisted && leftForLogin) window.location.reload();
  });

  window.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = requestUrl(input);
    const authorization = authorizationFor(url);
    if (authorization) {
      // 用 Headers 合并：调用方传入的 Headers 实例、数组、对象都保留；调用方自己设置的 Authorization 优先
      const headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined));
      if (!headers.has('Authorization')) headers.set('Authorization', authorization);
      init = { ...init, headers };
    }

    const response = await originalFetch(input, init);
    // 跳去登录页时不把结果交还给调用方，免得它们在跳走前提示“加载失败”
    if (response.status === 401 && handleUnauthorized(url)) {
      return untilAborted(init?.signal ?? (input instanceof Request ? input.signal : undefined));
    }
    return response;
  };
}
