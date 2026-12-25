// 浏览器端到端测试的基础设施：真实 Chrome（CDP over pipe）、ffmpeg 生成的 HLS 夹具、vite 的 build/preview/dev 服务。
// 只依赖本机已有的 Chrome、ffmpeg 与仓库已有的 vite，不引入新的 npm 包，也不依赖 Node 的 WebSocket。
import { spawn, execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { createServer as createHttpServer } from 'node:http';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { extname, join, sep } from 'node:path';

export const makeTempDir = () => mkdtempSync(join(tmpdir(), 'bt1qfm-e2e-'));

// ---------- HLS 夹具 ----------

// 生成 AAC HLS：每个 track 一个目录，4 秒分片，与后端转码的分片时长一致。
export function makeHlsFixtures(root, tracks) {
  for (const { name, seconds, frequency } of tracks) {
    const dir = join(root, name);
    mkdirSync(dir, { recursive: true });
    execFileSync('ffmpeg', [
      '-loglevel', 'error', '-y',
      '-f', 'lavfi', '-i', `sine=frequency=${frequency}:duration=${seconds}`,
      '-c:a', 'aac', '-b:a', '128k',
      '-f', 'hls', '-hls_time', '4', '-hls_playlist_type', 'vod',
      join(dir, 'playlist.m3u8'),
    ]);
  }
}

// 带 CORS 的静态文件服务（前端与夹具不同源，hls.js 用 XHR/fetch 拉取）。
// 查询参数：?delay=<毫秒> 让该请求晚返回，用于构造"先发后到"的竞态；?status=<码> 直接返回该状态码。
// 应用按歌曲 ID 拼流地址、不带查询参数：要延迟它的请求就在 delays 里按路径登记毫秒数，
// 要让它暂时打不开就在 statuses 里按路径登记状态码（都在用完后删除）。
// requests 记录每个请求（含请求头），供测试断言。
// 同时接受 WebSocket 升级（充当房间的 /ws/room/<id>），客户端发来的每条 JSON 消息记入 wsMessages；
// send(message) 向所有已连接的客户端推送一条 JSON 消息（充当后端广播）；openSockets() 列出仍连着的 WebSocket 的请求路径；
// 与真实后端一样，接受连接后马上推送 connection_state: connected（服务端已把连接注册进房间）；
// holdRegistration() 让下一条连接不自动推送，由测试用 send 在想要的时刻推送。
// wsOpened 按顺序记录每次接受的 WebSocket 的请求路径；closeSockets(match, { abrupt }) 关闭路径匹配的连接：
// abrupt 时直接断开 TCP（浏览器看到 1006，相当于网络中断、后端崩溃），否则先发不带状态码的关闭帧再断开
// （浏览器看到 1005；与 gorilla 一样写完关闭帧就关闭连接，不等对方回关闭帧，只半关闭会让 preview 代理的连接一直挂着）。
export function serveStatic(root) {
  const types = { '.m3u8': 'application/vnd.apple.mpegurl', '.ts': 'video/mp2t' };
  const requests = [];
  const delays = new Map();
  const statuses = new Map();
  const server = createHttpServer(async (req, res) => {
    res.setHeader('Access-Control-Allow-Origin', '*');
    const url = new URL(req.url, 'http://x');
    requests.push({ method: req.method, path: url.pathname, query: Object.fromEntries(url.searchParams), headers: req.headers });
    // 与开了 CORS 的后端一样响应预检（带 Authorization 头的跨源请求会先发 OPTIONS）
    if (req.method === 'OPTIONS') {
      res.writeHead(204, {
        'Access-Control-Allow-Methods': 'GET, HEAD, OPTIONS',
        'Access-Control-Allow-Headers': 'Authorization, Content-Type',
      }).end();
      return;
    }
    await sleep(Number(url.searchParams.get('delay') ?? delays.get(url.pathname) ?? 0));
    const status = url.searchParams.get('status') ?? statuses.get(url.pathname);
    if (status) {
      // 与后端的 servePlaylistWhenPlayable 一样，503（流还在准备）带 Retry-After；这里取 1 秒，测试快些
      const code = Number(status);
      res.writeHead(code, code === 503 ? { 'Retry-After': '1' } : {}).end();
      return;
    }
    // URL 解析已消去 "..", 前缀检查再兜底
    const file = join(root, decodeURIComponent(url.pathname));
    if (!file.startsWith(root + sep) || !existsSync(file)) {
      res.writeHead(404).end();
      return;
    }
    const body = readFileSync(file);
    res.writeHead(200, { 'Content-Type': types[extname(file)] ?? 'application/octet-stream', 'Content-Length': body.length });
    res.end(req.method === 'HEAD' ? undefined : body);
  });
  const wsMessages = [];
  const sockets = new Set();
  const wsOpened = [];
  let held = 0;
  server.on('upgrade', (req, socket) => {
    socket.wsPath = req.url;
    wsOpened.push(req.url);
    acceptWebSocket(req, socket, sockets, (message) => wsMessages.push({ path: req.url, ...message }));
    if (held > 0) {
      held--;
      return;
    }
    socket.write(textFrame(JSON.stringify(connectedMessage())));
  });
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve({
    origin: `http://127.0.0.1:${server.address().port}`,
    requests,
    delays,
    statuses,
    wsMessages,
    send: (message) => sockets.forEach((socket) => socket.write(textFrame(JSON.stringify(message)))),
    openSockets: () => [...sockets].map((socket) => socket.wsPath),
    wsOpened,
    holdRegistration: () => { held++; },
    // 模拟链路已断：这些连接之后收到的一切（含客户端的关闭帧）都不处理、不回应，TCP 连接留着
    stallSockets: (match) => [...sockets].filter((socket) => match(socket.wsPath)).forEach((socket) => { socket.stalled = true; }),
    // abrupt：不发关闭帧直接断开（浏览器得到 1006）；code：关闭帧里带上关闭码（如后端拒绝接入已解散房间的 4404）
    closeSockets: (match, { abrupt = false, code } = {}) => [...sockets].filter((socket) => match(socket.wsPath)).forEach((socket) => {
      if (abrupt) {
        socket.destroy();
        return;
      }
      const payload = code === undefined ? Buffer.alloc(0) : Buffer.from([code >> 8, code & 0xff]);
      socket.write(Buffer.concat([Buffer.from([0x88, payload.length]), payload]), () => socket.destroy());
    }),
    close: () => {
      sockets.forEach((s) => s.destroy());
      return new Promise((r) => server.close(r));
    },
  })));
}

// 最小的 WebSocket 服务端（RFC 6455）：握手，按帧解出客户端的文本消息（客户端帧都带掩码），收到关闭帧就断开。
// 只收不发：用例只需要观察前端发出了什么。
// 服务端发出的帧不加掩码；夹具消息都短于 64 KiB
function textFrame(text) {
  const payload = Buffer.from(text);
  const header = payload.length < 126
    ? Buffer.from([0x81, payload.length])
    : Buffer.from([0x81, 126, payload.length >> 8, payload.length & 0xff]);
  return Buffer.concat([header, payload]);
}

// connectedMessage 是服务端注册好一条房间连接后推送的通知
export function connectedMessage() {
  return { type: 'connection_state', data: { state: 'connected', reason: '', lastHeartbeat: Date.now(), serverTime: Date.now() } };
}

function acceptWebSocket(req, socket, sockets, onMessage) {
  const accept = createHash('sha1').update(req.headers['sec-websocket-key'] + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').digest('base64');
  socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
  sockets.add(socket);
  socket.on('close', () => sockets.delete(socket));
  socket.on('error', () => socket.destroy());
  let buffer = Buffer.alloc(0);
  socket.on('data', (chunk) => {
    if (socket.stalled) return;
    buffer = Buffer.concat([buffer, chunk]);
    for (;;) {
      if (buffer.length < 2) return;
      const opcode = buffer[0] & 0x0f;
      let length = buffer[1] & 0x7f;
      let offset = 2;
      if (length === 126) {
        if (buffer.length < 4) return;
        length = buffer.readUInt16BE(2);
        offset = 4;
      } else if (length === 127) {
        if (buffer.length < 10) return;
        length = Number(buffer.readBigUInt64BE(2));
        offset = 10;
      }
      if (buffer.length < offset + 4 + length) return;
      const mask = buffer.subarray(offset, offset + 4);
      const payload = Buffer.from(buffer.subarray(offset + 4, offset + 4 + length).map((byte, i) => byte ^ mask[i % 4]));
      buffer = buffer.subarray(offset + 4 + length);
      if (opcode === 0x8) {
        socket.end();
        return;
      }
      if (opcode === 0x1) onMessage(JSON.parse(payload.toString('utf8')));
    }
  });
}

// ---------- Chrome ----------

function findChrome() {
  const candidates = [
    process.env.CHROME_BIN,
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean);
  const found = candidates.find((p) => existsSync(p));
  if (!found) throw new Error(`找不到 Chrome，设置 CHROME_BIN 指向可执行文件（已尝试：${candidates.join(', ')}）`);
  return found;
}

// CDP over pipe：Chrome 从 fd 3 读命令、向 fd 4 写响应，消息以 NUL 分隔。
class Cdp {
  #nextId = 0;
  #pending = new Map();
  #listeners = new Map();

  constructor(input, output) {
    this.input = input;
    let buffer = '';
    output.setEncoding('utf8');
    output.on('data', (chunk) => {
      buffer += chunk;
      let end;
      while ((end = buffer.indexOf('\0')) >= 0) {
        this.#dispatch(JSON.parse(buffer.slice(0, end)));
        buffer = buffer.slice(end + 1);
      }
    });
  }

  send(method, params = {}, sessionId) {
    const id = ++this.#nextId;
    this.input.write(JSON.stringify({ id, method, params, sessionId }) + '\0');
    return new Promise((resolve, reject) => this.#pending.set(id, { resolve, reject, method }));
  }

  onEvent(sessionId, listener) {
    this.#listeners.set(sessionId, listener);
  }

  #dispatch(message) {
    const call = this.#pending.get(message.id);
    if (call) {
      this.#pending.delete(message.id);
      if (message.error) call.reject(new Error(`${call.method}: ${message.error.message}`));
      else call.resolve(message.result);
      return;
    }
    this.#listeners.get(message.sessionId)?.(message);
  }
}

export async function launchChrome(profileDir) {
  const args = [
    '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
    '--mute-audio', '--autoplay-policy=no-user-gesture-required',
    // 页面默认按桌面端宽度渲染：不指定时视口只有 756px，低于 md 断点（768px），房间页渲染的是移动端布局；
    // 要测移动端的用例自己用 Emulation.setDeviceMetricsOverride 改宽度
    '--window-size=1280,900',
    `--user-data-dir=${profileDir}`, '--remote-debugging-pipe',
  ];
  // GitHub Actions 的 Ubuntu 镜像限制非特权用户命名空间，Chrome 沙箱起不来；页面只加载本机夹具
  if (process.env.CI) args.push('--no-sandbox');
  const child = spawn(findChrome(), [...args, 'about:blank'], { stdio: ['ignore', 'ignore', 'pipe', 'pipe', 'pipe'] });
  let stderr = '';
  child.stderr.on('data', (d) => { stderr = (stderr + d).slice(-4000); });
  const cdp = new Cdp(child.stdio[3], child.stdio[4]);
  const { product } = await Promise.race([
    cdp.send('Browser.getVersion'),
    new Promise((_, reject) => child.once('exit', (code) => reject(new Error(`Chrome 启动失败（退出码 ${code}）：\n${stderr}`)))),
  ]);
  const pages = new Set();
  return {
    product,
    newPage: async (options) => {
      const page = await Page.open(cdp, options);
      pages.add(page);
      return page;
    },
    // 关掉至今打开的全部页面（含已关掉的，close 可重复调用）；运行器在每个用例之后调用，失败的用例来不及关的页面也一并关掉。
    // 一个页面关不掉不影响关其余的，也不留到下一个用例再关一次；关不掉的汇总成一个错误
    closePages: async () => {
      const results = await Promise.allSettled([...pages].map((page) => page.close()));
      pages.clear();
      const failures = results.filter(({ status }) => status === 'rejected').map(({ reason }) => reason.message);
      if (failures.length) throw new Error(`${failures.length} 个页面关不掉：${failures.join('；')}`);
    },
    close: () => {
      child.kill();
      return new Promise((r) => (child.exitCode !== null ? r() : child.once('exit', r)));
    },
  };
}

// 每个页面一个独立的浏览器上下文：存储、缓存、模块状态互不影响。
class Page {
  requests = [];
  exceptions = [];
  #waiters = [];
  #closed;

  // blockedUrls：拦下这些 URL（CDP 通配符，* 匹配任意串），请求以 BlockedByClient 失败；
  // responses：[{ urlPattern, body, status, delay, fail, contentType }]，匹配的请求直接以 body 应答（替身后端接口），优先于 blockedUrls；
  // body 是字符串时原样以 text/plain 应答（与后端 http.Error 回的错误一样），否则以 JSON 应答；contentType 另行指定类型
  // （如 nginx 的 502 页面是 text/html），这时字符串原样发出。
  // status 默认 200，delay（推迟应答的毫秒数）默认 0；fail 为真时请求以断网失败（fetch 抛错），默认 false。
  // 都可以是函数，按请求的 URL 与方法返回：delay 在请求到达时求值，其余在应答时求值。
  // 带令牌的跨源请求先发 OPTIONS 预检，同样经过这里。
  // 两者都经 Fetch 域实现：Network.setBlockedURLs 会在 Fetch 之前拦下请求，替身就无从应答。
  static async open(cdp, { initScript, blockedUrls = [], responses = [] } = {}) {
    const { browserContextId } = await cdp.send('Target.createBrowserContext');
    const { targetId } = await cdp.send('Target.createTarget', { url: 'about:blank', browserContextId });
    const { sessionId } = await cdp.send('Target.attachToTarget', { targetId, flatten: true });
    const page = new Page(cdp, sessionId, browserContextId, responses);
    await page.send('Network.enable');
    await page.send('Runtime.enable');
    await page.send('Page.enable');
    if (initScript) await page.send('Page.addScriptToEvaluateOnNewDocument', { source: initScript });
    const patterns = [...responses.map(({ urlPattern }) => urlPattern), ...blockedUrls];
    if (patterns.length) await page.send('Fetch.enable', { patterns: patterns.map((urlPattern) => ({ urlPattern, requestStage: 'Request' })) });
    return page;
  }

  constructor(cdp, sessionId, browserContextId, responses) {
    this.cdp = cdp;
    this.sessionId = sessionId;
    this.browserContextId = browserContextId;
    const stubs = responses.map(({ urlPattern, body, status = 200, delay = 0, fail = false, contentType }) => ({ match: wildcard(urlPattern), body, status, delay, fail, contentType }));
    cdp.onEvent(sessionId, ({ method, params }) => {
      if (method === 'Fetch.requestPaused') {
        const stub = stubs.find(({ match }) => match.test(params.request.url));
        if (!stub) {
          this.#answerPaused('Fetch.failRequest', { requestId: params.requestId, errorReason: 'BlockedByClient' });
          return;
        }
        const answer = (value) => (typeof value === 'function' ? value(new URL(params.request.url), params.request.method) : value);
        const respond = () => {
          if (answer(stub.fail)) {
            this.#answerPaused('Fetch.failRequest', { requestId: params.requestId, errorReason: 'InternetDisconnected' });
            return;
          }
          const body = answer(stub.body);
          const text = typeof body === 'string';
          this.#answerPaused('Fetch.fulfillRequest', {
            requestId: params.requestId,
            responseCode: answer(stub.status),
            // 与后端的 CORS 中间件一致：应用与后端不同源，带令牌的请求还要先过预检
            responseHeaders: [
              { name: 'Content-Type', value: answer(stub.contentType) ?? (text ? 'text/plain; charset=utf-8' : 'application/json') },
              { name: 'Access-Control-Allow-Origin', value: '*' },
              { name: 'Access-Control-Allow-Methods', value: 'GET, POST, PUT, DELETE, OPTIONS, HEAD' },
              { name: 'Access-Control-Allow-Headers', value: 'Content-Type, Authorization, Range' },
            ],
            body: Buffer.from(text ? body : JSON.stringify(body)).toString('base64'),
          });
        };
        setTimeout(respond, answer(stub.delay));
      }
      if (method === 'Network.requestWillBeSent') this.requests.push({ url: params.request.url, method: params.request.method, type: params.type, postData: params.request.postData, headers: params.request.headers });
      if (method === 'Runtime.exceptionThrown') this.exceptions.push(params.exceptionDetails.exception?.description ?? params.exceptionDetails.text);
      const ready = this.#waiters.filter((w) => w.method === method);
      this.#waiters = this.#waiters.filter((w) => w.method !== method);
      ready.forEach((w) => w.resolve(params));
    });
  }

  send(method, params) {
    return this.cdp.send(method, params, this.sessionId);
  }

  // 应答一个被拦下的请求。用例关页之后才到的请求（或延迟到期的应答）找不到会话，忽略即可；
  // 原来不接这个错误，未处理的 rejection 让整个 e2e 进程退出（偶发，取决于关页与请求的先后）。
  // 页面还开着时失败是替身自己的问题，记进 exceptions，用例照常因页面异常失败
  #answerPaused(method, params) {
    this.send(method, params).catch((error) => {
      if (!this.#closed) this.exceptions.push(`替身应答 ${method} 失败：${error.message}`);
    });
  }

  async goto(url) {
    const loaded = new Promise((resolve) => this.#waiters.push({ method: 'Page.loadEventFired', resolve }));
    await this.send('Page.navigate', { url });
    await withTimeout(loaded, 15000, `加载 ${url}`);
  }

  // 在页面里求值；表达式可以是 Promise。页面抛错时带上页面里的错误描述。
  async evaluate(expression) {
    const { result, exceptionDetails } = await this.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
    if (exceptionDetails) throw new Error(`页面内求值失败：${exceptionDetails.exception?.description ?? exceptionDetails.text}`);
    return result.value;
  }

  // 每 100ms 求值一次，直到结果为真；返回该结果。
  async waitFor(expression, label, timeoutMs = 10000) {
    const deadline = Date.now() + timeoutMs;
    let last;
    while (Date.now() < deadline) {
      last = await this.evaluate(expression);
      if (last) return last;
      await sleep(100);
    }
    throw new Error(`等待超时（${timeoutMs}ms）：${label}；最后一次结果：${JSON.stringify(last)}`);
  }

  scripts() {
    return this.requests.filter((r) => r.type === 'Script').map((r) => r.url);
  }

  // 可重复调用：用例自己关过，运行器在用例之后再关一次
  close() {
    this.#closed ??= this.cdp.send('Target.disposeBrowserContext', { browserContextId: this.browserContextId });
    return this.#closed;
  }
}

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// CDP 的 URL 通配符（* 匹配任意串）转成正则
const escapeRegExp = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const wildcard = (pattern) => new RegExp('^' + pattern.split('*').map(escapeRegExp).join('.*') + '$');

function withTimeout(promise, ms, label) {
  let timer;
  return Promise.race([
    promise,
    new Promise((_, reject) => { timer = setTimeout(() => reject(new Error(`超时（${ms}ms）：${label}`)), ms); }),
  ]).finally(() => clearTimeout(timer));
}

// Chrome 主进程退出后，辅助进程还会往 profile 里写一会儿文件，删除时撞上会报 ENOTEMPTY：
// 按线性退避重试（100ms、200ms…，最多共等约 5.5 秒）
export const removeDir = (dir) => rmSync(dir, { recursive: true, force: true, maxRetries: 10 });
