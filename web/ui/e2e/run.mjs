// 浏览器端到端测试，由 make web-e2e 运行。用法：node e2e/run.mjs（在 web/ui 下）；
// E2E_ONLY=<名称片段> 只运行名称包含该片段的用例
//
// 覆盖播放这条核心链路上真实出过的回归：
// - 首屏不带 hls.js，懒加载路由按需拉取（批次 19、21）
// - 刷新后恢复上次的歌曲与进度，点播放能出声并从原进度继续（批次 20）
// - 登出后停止出声；连续切歌时迟到的请求不能把前一首挂回来（批次 23）
// - 令牌只发给本站与后端；401 跳到带部署前缀的登录页（批次 24）
// - 房主的歌曲结束后按房间歌单切到下一首，只切一次（批次 26）
// - 歌词页只从播放器取进度，房主上报不随每次 timeupdate 发出（批次 35、36）
// - 播放时只有进度条随进度渲染，进度至多每秒保存一次，移动端进度条与键盘能跳转（批次 37）
// - 歌词页只请求一次歌词，只在正在播放的歌换了时跟着换（批次 38）；手动滚动后暂停自动滚动（批次 40）
// - 播放地址只由歌曲的来源与 ID 派生：专辑页不用后端存的路径，房间切歌消息按 hlsUrl 区分本地歌（批次 41）
// - 房间被解散或登出时，不论在哪个页面都断开房间连接并退出听歌模式（批次 43）
// - 刷新后音源没挂上、进出听歌模式后，点播放按显示的歌与进度重新加载，加载期间再点不重复加载；
//   听歌模式切歌按切歌者的进度与播放状态加载，加载期间房主改变播放状态以最新的为准，退出听歌模式后不出声（批次 44）
// - 播放列表与 Bot 页按来源与 ID 判断同一首歌，加入与移除都经过服务端（批次 45）
// - 打乱播放列表后按服务端打乱后的顺序播放下一首；听歌模式下点添加全部，离开房间后面板显示取回的最新列表（批次 46，批次 50 修订）
// - 房间歌单以服务端发来的完整歌单为准，删歌带 songId；旧版后端的增量消息让前端重新取歌单（批次 48）
// - 拖拽排序经过服务端，请求依次发出；下一首按来源与 ID 找当前歌；听歌模式下只有房主在歌结束时切歌（批次 49）
// - 个人播放列表只有一份状态：听歌模式下面板不显示它，Bot 页照样按它判断歌在不在列表里，删歌不切房间的歌（批次 50）
// - 房间连接意外断开后自动重连且只剩一条；被同一账号的新连接替换后不重连；离开聊天助手后不再连回（批次 53）
// - 一起听的同步不随房间页卸载：听众在别的页面跟随房主，房主在别的页面上报并应答状态请求；
//   房主在聊天模式下不跟随切歌、不应答（批次 56）
// - 在线成员以服务端连着的 WebSocket 为准：连接注册好后重新取成员与歌单，有人上线、离开时更新列表（批次 57）
// - 服务端发来 connection_state: connected（连接已注册进房间）才算连上；切换模式只走 HTTP，不再发 mode_sync（批次 59）
// - HlsAttachment：从指定秒数起播；被取代的挂载作废（批次 21）
//
// 后端接口（/api/*）一律在浏览器里拦截：这里只验证前端自身的行为，不依赖后端是否在线。
import { build, preview } from 'vite';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { connectedMessage, launchChrome, makeHlsFixtures, makeTempDir, removeDir, serveStatic, sleep } from './harness.mjs';

const webDir = fileURLToPath(new URL('..', import.meta.url));
const BASE = '/1qfm';
const blockedUrls = ['*/api/*'];

const user = { id: 1, username: 'e2e', email: 'e2e@example.invalid' };
const loggedIn = (extra = '') => `
  if (!sessionStorage.getItem('e2e-seeded')) {
    sessionStorage.setItem('e2e-seeded', '1');
    localStorage.setItem('currentUser', ${JSON.stringify(JSON.stringify(user))});
    localStorage.setItem('authToken', 'e2e-token');
    ${extra}
  }`;

// hls.js 动态导入后的块：hls-<8 位哈希>.js（不含 harness 入口 hls-harness-<哈希>.js）
const isHlsChunk = (url) => /\/assets\/hls-[\w-]{8}\.js$/.test(url);
// 判断脚本里是否含有 hls.js 的代码（不看块名：静态导入会把它并进主包，块名就不存在了）。
// 'hlsManifestParsed' 是 Hls.Events.MANIFEST_PARSED 的取值，只出现在 hls.js 内部。
async function scriptsContainingHls(urls) {
  const bodies = await Promise.all(urls.map(async (url) => [url, await (await fetch(url)).text()]));
  return bodies.filter(([, body]) => body.includes('hlsManifestParsed')).map(([url]) => url);
}

const storedPlayer = `JSON.parse(localStorage.getItem('playerState') || 'null')`;

// 房间歌单 [本地歌曲 1（3 秒）, 网易云歌曲 2（30 秒）]，与夹具的流路径对应
const ROOM_PLAYLIST = [
  { songId: 'local_1', name: 'room-local', artist: 'e2e', cover: '', duration: 3, position: 0 },
  { songId: 'netease_2', name: 'room-netease', artist: 'e2e', cover: '', duration: 30, position: 1 },
];

// 本地歌曲 1（3 秒，也在房间歌单里）与 3（20 秒）
const LOCAL_SHORT = { id: '1', title: 'room-local', artist: 'e2e', source: 'local' };
const LOCAL_LONG = { id: '3', title: 'personal-long', artist: 'e2e', source: 'local' };

// 以 tracks 为个人播放列表（默认顺序播放）打开曲库页，展开播放列表并点第一首；记录派发的 player-song-change
// responses：替身接口，默认没有（播放列表接口被拦下，播放器沿用 localStorage 里的列表）
async function openPlaylistAndClickFirst(chrome, app, tracks, { responses = [], playMode = 'sequential' } = {}) {
  const playlist = tracks.map((track, position) => ({ ...track, position }));
  const saved = { currentTrack: null, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode, playlist };
  const page = await chrome.newPage({
    blockedUrls,
    responses,
    initScript: `window.__songChanges = []; window.addEventListener('player-song-change', (e) => window.__songChanges.push(e.detail.songId));`
      + loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
  });
  await page.goto(`${app}${BASE}/music-library`);
  await page.waitFor(`!!document.querySelector('button[aria-label="播放列表"]')`, '播放列表按钮出现');
  await page.evaluate(`document.querySelector('button[aria-label="播放列表"]').click()`);
  await page.waitFor(`document.querySelectorAll('[data-playlist-item] .cursor-pointer').length === ${playlist.length}`, '播放列表展开');
  await page.evaluate(`document.querySelector('[data-playlist-item] .cursor-pointer').click()`);
  return page;
}

async function openPlayingLocalTrack(chrome, app, tracks, options) {
  const page = await openPlaylistAndClickFirst(chrome, app, tracks, options);
  await page.waitFor(`${storedPlayer}.isPlaying && ${storedPlayer}.currentTrack?.title === '${tracks[0].title}'`, '开始播放第一首');
  return page;
}

// 在播放列表面板（rows 为 [data-playlist-item]）或房间歌单（[draggable]）里把第 from 首拖到第 to 首。
// 每个事件之间让出一帧：与真实拖动一样，React 先提交 dragstart 记下的被拖动项，drop 才读得到它
function dragPlaylistRow(page, from, to, rowSelector = '[data-playlist-item]') {
  return page.evaluate(`(async () => {
    const rows = [...document.querySelectorAll('${rowSelector}')];
    const dataTransfer = new DataTransfer();
    const nextFrame = () => new Promise((resolve) => requestAnimationFrame(() => setTimeout(resolve, 0)));
    for (const [row, type] of [[rows[${from}], 'dragstart'], [rows[${to}], 'dragover'], [rows[${to}], 'drop'], [rows[${from}], 'dragend']]) {
      row.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer }));
      await nextFrame();
    }
  })()`);
}

// 模拟 RoomContext 派发的房间状态（RoomPlaylistUpdate）
function dispatchRoomUpdate(page, detail) {
  return page.evaluate(`window.dispatchEvent(new CustomEvent('room-playlist-update', { detail: ${JSON.stringify(detail)} }))`);
}

function assert(condition, message) {
  if (!condition) throw new Error(message);
}

// 在测试进程这边轮询，直到 predicate() 为真
async function until(predicate, label, timeoutMs = 10000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (predicate()) return;
    await sleep(100);
  }
  throw new Error(`等待超时（${timeoutMs}ms）：${label}`);
}

// 经 React DevTools 的全局钩子统计每次提交实际渲染的组件数（生产构建同样调用这个钩子）。
// 判断规则与 DevTools 相同：子树的 child 指针没变就是整棵跳过；组件带 PerformedWork 标记（flags & 1）或首次挂载才算渲染。
const countRenders = `window.__renders = { commits: 0, components: 0 };
  window.__REACT_DEVTOOLS_GLOBAL_HOOK__ = {
    supportsFiber: true, isDisabled: false, renderers: new Map(),
    inject() { return 1; },
    onCommitFiberUnmount() {}, onPostCommitFiberRoot() {},
    onCommitFiberRoot(_id, root) {
      const isComponent = (tag) => tag === 0 || tag === 1 || tag === 11 || tag === 14 || tag === 15;
      const visit = (fiber) => {
        for (let child = fiber.child; child; child = child.sibling) {
          const prev = child.alternate;
          if (isComponent(child.tag) && (!prev || (child.flags & 1))) window.__renders.components++;
          if (!prev || child.child !== prev.child) visit(child);
        }
      };
      window.__renders.commits++;
      visit(root.current);
    },
  };`;

// 房间 123456，当前用户默认是房主（asOwner 为 false 时是没有切歌权限的成员，房主是用户 2）；
// 接口由替身应答，WebSocket 经 preview 代理连到夹具服务器（记录前端发出的消息，wsSend 可以向前端推送）
const ROOM_ID = '123456';
// roomPlaylist：房间歌单接口的应答（默认 ROOM_PLAYLIST），可以是随请求变化的函数
const roomResponses = ({ asOwner = true, roomPlaylist = ROOM_PLAYLIST } = {}) => {
  const role = asOwner ? 'owner' : 'member';
  const me = { userId: user.id, username: user.username, role, mode: 'chat', canControl: asOwner, joinedAt: 0 };
  const members = asOwner ? [me] : [{ userId: 2, username: 'owner', role: 'owner', mode: 'listen', canControl: true, joinedAt: 0 }, me];
  const ownerId = asOwner ? user.id : 2;
  return [
    { urlPattern: '*/api/rooms/join', body: { member: { id: 1, roomId: ROOM_ID, userId: user.id, role, mode: 'chat', canControl: asOwner, joinedAt: '' } } },
    { urlPattern: `*/api/rooms/${ROOM_ID}`, body: { id: ROOM_ID, name: 'e2e-room', ownerId, maxMembers: 10, status: 'active', members } },
    { urlPattern: `*/api/rooms/${ROOM_ID}/playlist`, body: roomPlaylist },
    { urlPattern: `*/api/rooms/${ROOM_ID}/messages*`, body: [] },
    { urlPattern: '*/api/rooms/mode', body: {} },
    { urlPattern: '*/api/rooms/my', body: [] },
  ];
};
const sentOfType = (messages, type) => messages.filter((m) => m.type === type);
// 本页经 POST /api/rooms/mode 切换过的模式，按发出顺序
const postedModes = (page) => page.requests
  .filter((r) => r.method === 'POST' && r.url.endsWith('/api/rooms/mode'))
  .map((r) => JSON.parse(r.postData).mode);

// 应用内切到曲库页（点导航栏，不刷新页面）：当前页面的组件随之卸载，房间连接与播放器保留
async function openLibraryInApp(page) {
  await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Library').click()`);
  await page.waitFor(`location.pathname === '${BASE}/music-library'`, '跳到曲库页');
}

// 打开房间页，用加入表单进入房间
async function enterRoom(chrome, app, { asOwner = true, saved, roomPlaylist, responses = [] } = {}) {
  const seed = saved ? `localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});` : '';
  const page = await chrome.newPage({ blockedUrls, responses: [...responses, ...roomResponses({ asOwner, roomPlaylist })], initScript: loggedIn(seed) });
  await page.goto(`${app}${BASE}/room`);
  const input = `document.querySelector('input[placeholder="输入 6 位房间号"]')`;
  await page.waitFor(`!!${input}`, '加入房间表单渲染');
  await page.evaluate(`${input}.focus()`);
  await page.send('Input.insertText', { text: ROOM_ID });
  await page.evaluate(`${input}.parentElement.querySelector('button').click()`);
  return page;
}

const isChat = (path) => path.startsWith('/ws/chat');

// 打开 Bot 页的聊天助手（聊天记录为空），等连上聊天 WebSocket；saved 是打开前的个人播放状态（localStorage 里的 playerState）
// responses：额外的替身接口，排在默认的空聊天记录之前，可以覆盖它
async function openChat(chrome, app, openSockets, { saved, responses = [] } = {}) {
  const seed = saved ? `localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});` : '';
  const page = await chrome.newPage({
    blockedUrls,
    responses: [...responses, { urlPattern: '*/api/chat/history*', body: { session: null, messages: [] } }],
    initScript: loggedIn(seed),
  });
  await page.goto(`${app}${BASE}/bot`);
  const toggle = `document.querySelector('button[title="聊天助手"]')`;
  await page.waitFor(`!!${toggle}`, 'Bot 页渲染');
  await page.evaluate(`${toggle}.click()`);
  await until(() => openSockets().some(isChat), '连上聊天 WebSocket', 5000);
  return page;
}

// 以管理员身份打开公告管理页；responses 是公告接口的替身，统计接口默认回一份
async function openAnnouncementManager(chrome, app, responses) {
  const page = await chrome.newPage({
    blockedUrls,
    responses: [...responses, { urlPattern: '*/api/announcements/stats', body: { success: true, data: { total_announcements: 1, active_announcements: 1 } } }],
    initScript: loggedIn(''),
  });
  await page.goto(`${app}${BASE}/announcements`);
  await page.waitFor(`document.body.innerText.includes('公告管理') && !document.body.innerText.includes('正在加载公告数据')`, '公告管理页渲染');
  return page;
}

// 公告管理页的弹窗（按标题找）与其中的表单项
const announcementDialog = (heading) => `[...document.querySelectorAll('h3')].find((h) => h.innerText === ${JSON.stringify(heading)})?.closest('.fixed')`;
const dialogButton = (heading, text) => `[...(${announcementDialog(heading)}?.querySelectorAll('button') ?? [])].find((b) => b.innerText.trim() === ${JSON.stringify(text)})`;

// 用加入表单进入房间，等本页切到听歌模式：房主进房后自动切换，成员要点模式按钮（title 为“切换到一起听模式”）。
// 切换只走 HTTP（批次 59 起不再另发 WebSocket 的 mode_sync）；等到服务端确认、按钮的 title 变成“切换到聊天模式”为止
// saved：进房前的个人播放状态（localStorage 里的 playerState）；responses：额外的替身接口，排在房间替身之前，可以覆盖它们
async function openListeningRoom(chrome, app, wsMessages, { asOwner = true, saved, roomPlaylist, responses = [] } = {}) {
  const since = wsMessages.length;
  const page = await enterRoom(chrome, app, { asOwner, saved, roomPlaylist, responses });
  if (!asOwner) {
    const toggle = `document.querySelector('button[title="切换到一起听模式"]')`;
    await page.waitFor(`!!${toggle}`, '模式切换按钮渲染');
    await page.evaluate(`${toggle}.click()`);
  }
  await page.waitFor(`!!document.querySelector('button[title="切换到聊天模式"]')`, '切到听歌模式');
  assert(postedModes(page).at(-1) === 'listen', `应经 HTTP 切到听歌模式，实际 ${JSON.stringify(postedModes(page))}`);
  assert(sentOfType(wsMessages.slice(since), 'mode_sync').length === 0, '切换模式不应再经 WebSocket 发 mode_sync');
  return page;
}

const tests = [
  {
    name: '登录页首屏不下载 hls.js',
    async run({ chrome, app }) {
      const page = await chrome.newPage({ blockedUrls });
      await page.goto(`${app}${BASE}/login`);
      await page.waitFor(`document.body.innerText.includes('Login to 1QFM')`, '登录表单渲染');
      await sleep(500);
      const hls = await scriptsContainingHls(page.scripts().filter((u) => u.startsWith(app)));
      assert(hls.length === 0, `登录页加载的脚本里含有 hls.js：${hls.join(', ')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '登出后打开的登录页（还留着上一位用户的播放状态）不下载 hls.js、不预缓冲他的歌',
    async run({ chrome, app }) {
      const track = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 7, duration: 0, playMode: 'sequential', playlist: [track] };
      // 登出只清登录态，playerState 留在 localStorage 里
      const page = await chrome.newPage({ blockedUrls, initScript: `localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});` });
      await page.goto(`${app}${BASE}/login`);
      await page.waitFor(`document.body.innerText.includes('Login to 1QFM')`, '登录表单渲染');
      await sleep(500);
      const streams = page.requests.filter((r) => r.url.includes('/streams/')).map((r) => r.url);
      assert(streams.length === 0, `登录页不应请求上一位用户的歌：${streams.join(', ')}`);
      const hls = await scriptsContainingHls(page.scripts().filter((u) => u.startsWith(app)));
      assert(hls.length === 0, `登录页加载的脚本里含有 hls.js：${hls.join(', ')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '懒加载路由按需拉取视图代码并渲染',
    async run({ chrome, app }) {
      const page = await chrome.newPage({ blockedUrls, initScript: loggedIn() });
      await page.goto(`${app}${BASE}/settings`);
      await page.waitFor(`document.body.innerText.includes('个人档案')`, '设置页渲染');
      const chunks = page.scripts().filter((u) => /\/assets\/SettingsView-[^/]*\.js$/.test(u));
      assert(chunks.length === 1, `应恰好请求一次 SettingsView 块，实际：${JSON.stringify(page.scripts())}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '刷新后恢复进度，点播放从原进度继续',
    async run({ chrome, app }) {
      const page = await openResumedPlayer(chrome, app);
      await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
      const progressed = await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s.isPlaying && s.currentTime > 8 ? s.currentTime : 0; })()`,
        '点播放后进度越过第 8 秒',
        8000,
      );
      assert(progressed < 15, `进度应从第 7 秒继续，实际 ${progressed}`);
      const rendered = await page.evaluate(`document.querySelectorAll('audio, video').length`);
      assert(rendered === 0, `DOM 中不应渲染媒体元素，实际 ${rendered} 个`);
      const firstSegment = page.requests.find((r) => r.url.includes('/streams/3/') && r.url.endsWith('.ts'));
      assert(firstSegment && !firstSegment.url.endsWith('/playlist0.ts'), `应从第 7 秒所在分片起拉，实际首个分片：${firstSegment?.url}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '刷新后音源没挂上（流暂时打不开）：点播放重新加载这首歌，从保存的进度继续；加载期间再点不会重新开始',
    async run({ chrome, app, backendLog, fixtureStatuses, fixtureDelays }) {
      const path = '/streams/3/playlist.m3u8';
      const track = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 7, duration: 0, playMode: 'sequential', playlist: [track] };
      const since = backendLog.length;
      fixtureStatuses.set(path, 404);
      try {
        const page = await chrome.newPage({
          blockedUrls,
          initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
        });
        await page.goto(`${app}${BASE}/music-library`);
        await page.waitFor(`!!document.querySelector('button[aria-label="播放"]')`, '播放按钮出现');
        await until(() => backendLog.slice(since).some((r) => r.path === path), '恢复路径请求过流');
        await sleep(500);
        fixtureStatuses.delete(path); // 流恢复可用，但恢复路径已经失败
        fixtureDelays.set(path, 1000); // 加载慢：加载期间再点两次播放
        const clickSince = backendLog.length;
        const clickPlay = () => page.evaluate(`document.querySelector('button[aria-label="播放"]')?.click()`);
        await clickPlay();
        await sleep(300);
        await clickPlay();
        await sleep(300);
        await clickPlay();
        await page.waitFor(`(() => { const s = ${storedPlayer}; return s.isPlaying && Math.round(s.duration) === 20; })()`, '点播放后重新加载并播放');
        const probes = backendLog.slice(clickSince).filter((r) => r.method === 'HEAD' && r.path === path);
        assert(probes.length === 1, `加载期间再点播放不应重新加载，实际探测 ${probes.length} 次`);
        await sleep(1500);
        const at = await page.evaluate(`${storedPlayer}.currentTime`);
        assert(at > 7.5 && at < 11, `应从保存的第 7 秒继续，播放约 1.5 秒后的进度：${at}`);
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      } finally {
        fixtureStatuses.delete(path);
        fixtureDelays.delete(path);
      }
    },
  },
  {
    name: '流还在准备（503 带 Retry-After）：点播时探测按间隔重试，准备好后照常播放，不提示无法播放',
    async run({ chrome, app, backendLog, fixtureStatuses }) {
      const path = '/streams/3/playlist.m3u8';
      const since = backendLog.length;
      const probes = () => backendLog.slice(since).filter((r) => r.method === 'HEAD' && r.path === path).length;
      fixtureStatuses.set(path, 503);
      try {
        const page = await openPlaylistAndClickFirst(chrome, app, [LOCAL_LONG]);
        await until(() => probes() >= 2, '收到 503 后按 Retry-After 再探测一次', 5000);
        fixtureStatuses.delete(path); // 流准备好了
        await page.waitFor(`${storedPlayer}.isPlaying && Math.round(${storedPlayer}.duration) === 20`, '准备好后播放本地歌 3（20 秒）');
        assert(!(await page.evaluate(`document.body.innerText.includes('无法播放')`)), '重试期间不应提示无法播放');
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      } finally {
        fixtureStatuses.delete(path);
      }
    },
  },
  {
    name: '聊天助手断线后等重连时点发送：提示还没连上、输入留着，不把发不出去的消息加进列表；连上时不弹提示',
    async run({ chrome, app, wsMessages, openSockets, closeSockets }) {
      const page = await openChat(chrome, app, openSockets);
      const input = `document.querySelector('textarea[placeholder="和小Q聊聊音乐吧..."]')`;
      await page.waitFor(`!!${input} && !!document.querySelector('[title="已连接"]')`, '连上聊天助手');
      await sleep(300);
      assert(!(await page.evaluate(`document.body.innerText.includes('已连接到聊天助手')`)), '连上时不应弹提示（圆点已显示连接状态）');

      // 断线：3 秒后才重连，这期间点发送
      closeSockets(isChat, { abrupt: true });
      await page.waitFor(`!!document.querySelector('[title="未连接"]')`, '显示未连接');
      const sentBefore = wsMessages.filter((m) => isChat(m.path)).length;
      await page.evaluate(`${input}.focus()`);
      await page.send('Input.insertText', { text: '断线时的消息-e2e' });
      await page.evaluate(`${input}.parentElement.querySelector('button').click()`);
      await page.waitFor(`document.body.innerText.includes('还没连上聊天助手')`, '提示还没连上');
      assert(await page.evaluate(`${input}.value === '断线时的消息-e2e' && !${input}.disabled`), '输入应留着、输入框可用');
      const listed = await page.evaluate(`[...document.querySelectorAll('p, div')].some((el) => el.children.length === 0 && el.innerText === '断线时的消息-e2e')`);
      assert(!listed, '发不出去的消息不应加进列表');
      assert(wsMessages.filter((m) => isChat(m.path)).length === sentBefore, '断线时不应发出消息');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '聊天助手回复途中断线：提示这条回复没收完，输入框恢复可用，半截回复不留在界面上',
    async run({ chrome, app, wsSend, openSockets, closeSockets }) {
      const page = await openChat(chrome, app, openSockets);
      const input = `document.querySelector('textarea[placeholder="和小Q聊聊音乐吧..."]')`;
      await page.waitFor(`!!${input}`, '输入框渲染');
      await page.evaluate(`${input}.focus()`);
      await page.send('Input.insertText', { text: '来首歌' });
      await page.evaluate(`${input}.parentElement.querySelector('button').click()`);
      await page.waitFor(`${input}.disabled`, '发出消息后等回复');
      wsSend({ type: 'start' });
      wsSend({ type: 'content', content: '半截回复-e2e' });
      await page.waitFor(`document.body.innerText.includes('半截回复-e2e')`, '收到半截回复');
      closeSockets(isChat, { abrupt: true });
      await page.waitFor(`document.body.innerText.includes('这条回复没有收完')`, '提示回复没收完');
      assert(!(await page.evaluate(`${input}.disabled`)), '断线后输入框应恢复可用');
      assert(!(await page.evaluate(`document.body.innerText.includes('半截回复-e2e')`)), '没收完的回复不应留在界面上');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '聊天助手：聊天记录回来之前输入框禁用；回来后显示记录、可以发送，记录与新消息各出现一次',
    async run({ chrome, app, wsSend, openSockets }) {
      const old = { id: 7, sessionId: 1, role: 'assistant', content: '历史回复-e2e', createdAt: '2026-01-01T00:00:00Z' };
      const page = await openChat(chrome, app, openSockets, {
        responses: [{ urlPattern: '*/api/chat/history*', delay: 2000, body: { session: { id: 1 }, messages: [old] } }],
      });
      const loading = `document.querySelector('textarea[placeholder="正在加载聊天记录..."]')`;
      await page.waitFor(`!!document.querySelector('[title="已连接"]')`, '连上聊天助手');
      assert(await page.evaluate(`!!${loading} && ${loading}.disabled`), '聊天记录回来之前输入框应禁用');

      const input = `document.querySelector('textarea[placeholder="和小Q聊聊音乐吧..."]')`;
      await page.waitFor(`!!${input} && !${input}.disabled && document.body.innerText.includes('历史回复-e2e')`, '聊天记录回来、输入框可用', 8000);
      await page.evaluate(`${input}.focus()`);
      await page.send('Input.insertText', { text: '第一句-e2e' });
      await page.evaluate(`${input}.parentElement.querySelector('button').click()`);
      await page.waitFor(`${input}.disabled`, '发出消息后等回复');
      wsSend({ type: 'start' });
      wsSend({ type: 'content', content: '小Q的答复-e2e' });
      wsSend({ type: 'end' });
      await page.waitFor(`document.body.innerText.includes('小Q的答复-e2e') && !${input}.disabled`, '收到回复');
      const count = (text) => page.evaluate(`document.body.innerText.split(${JSON.stringify(text)}).length - 1`);
      for (const text of ['历史回复-e2e', '第一句-e2e', '小Q的答复-e2e']) {
        assert(await count(text) === 1, `“${text}”应只出现一次，实际 ${await count(text)} 次`);
      }
      const at = await page.evaluate(`['历史回复-e2e', '第一句-e2e', '小Q的答复-e2e'].map((s) => document.body.innerText.indexOf(s))`);
      assert(at[0] < at[1] && at[1] < at[2], `应按 聊天记录、第一句、回复 排列，位置 ${at}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '聊天助手：聊天记录晚于 WebSocket 收到的回复回来时排在前面，不冲掉这条回复',
    async run({ chrome, app, wsSend, openSockets }) {
      const old = { id: 7, sessionId: 1, role: 'assistant', content: '历史回复-e2e', createdAt: '2026-01-01T00:00:00Z' };
      const page = await openChat(chrome, app, openSockets, {
        responses: [{ urlPattern: '*/api/chat/history*', delay: 2000, body: { session: { id: 1 }, messages: [old] } }],
      });
      wsSend({ type: 'start' });
      wsSend({ type: 'content', content: '先到的答复-e2e' });
      wsSend({ type: 'end' });
      await page.waitFor(`document.body.innerText.includes('先到的答复-e2e')`, '收到回复');
      assert(!(await page.evaluate(`document.body.innerText.includes('历史回复-e2e')`)), '用例前提：聊天记录应还没回来');

      const input = `document.querySelector('textarea[placeholder="和小Q聊聊音乐吧..."]')`;
      await page.waitFor(`!!${input} && !${input}.disabled`, '聊天记录回来', 8000);
      const at = await page.evaluate(`['历史回复-e2e', '先到的答复-e2e'].map((s) => document.body.innerText.indexOf(s))`);
      assert(at[1] >= 0, '聊天记录回来后不应冲掉已收到的回复');
      assert(at[0] >= 0 && at[0] < at[1], `聊天记录应排在前面，位置 ${at}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '聊天助手：聊天记录 5 秒没回来就放开输入框，可以照常聊',
    async run({ chrome, app, openSockets }) {
      const page = await openChat(chrome, app, openSockets, {
        responses: [{ urlPattern: '*/api/chat/history*', delay: 60000, body: { session: null, messages: [] } }],
      });
      const input = `document.querySelector('textarea[placeholder="和小Q聊聊音乐吧..."]')`;
      await page.waitFor(`!!document.querySelector('textarea[placeholder="正在加载聊天记录..."]')`, '等聊天记录时输入框禁用');
      await page.waitFor(`!!${input} && !${input}.disabled`, '超时后放开输入框', 9000);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房主解散房间失败：提示失败，仍留在房间里、仍在听歌模式',
    async run({ chrome, app, wsMessages }) {
      const page = await openListeningRoom(chrome, app, wsMessages, {
        responses: [{ urlPattern: '*/api/rooms/disband', status: 500, body: { error: 'e2e' } }],
      });
      const button = (text) => `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '${text}')`;
      await page.evaluate(`document.querySelector('button[title="离开房间"]').click()`);
      await page.waitFor(`!!${button('解散房间')}`, '离开确认弹窗');
      await page.evaluate(`${button('解散房间')}.click()`);
      await until(() => page.requests.some((r) => r.method === 'POST' && r.url.endsWith('/api/rooms/disband')), '发出解散请求');
      await sleep(800);
      const state = await page.evaluate(`({
        joinForm: !!document.querySelector('input[placeholder="输入 6 位房间号"]'),
        listening: !!document.querySelector('button[title="切换到聊天模式"]'),
        disbanded: document.body.innerText.includes('房间已解散'),
      })`);
      assert(!state.joinForm && state.listening && !state.disbanded, `解散失败时应留在房间里、仍在听歌模式：${JSON.stringify(state)}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间歌单里点一首放不了的歌：只提示无法播放，不先提示正在播放',
    async run({ chrome, app, wsMessages, fixtureStatuses }) {
      const path = '/streams/netease/2/playlist.m3u8';
      fixtureStatuses.set(path, 404);
      try {
        const page = await openListeningRoom(chrome, app, wsMessages);
        // 窄屏下聊天与歌单是两个标签页：切到歌单
        await page.evaluate(`[...document.querySelectorAll('button')].filter((b) => b.innerText.trim().startsWith('歌单')).forEach((b) => b.click())`);
        const row = `[...document.querySelectorAll('[draggable="true"]')].find((el) => el.innerText.includes('room-netease'))`;
        await page.waitFor(`!!${row}`, '房间歌单渲染');
        await page.evaluate(`${row}.click()`);
        await page.waitFor(`document.body.innerText.includes('无法播放《room-netease》')`, '提示无法播放');
        assert(!(await page.evaluate(`document.body.innerText.includes('正在播放: room-netease')`)), '放不了的歌不应提示正在播放');
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      } finally {
        fixtureStatuses.delete(path);
      }
    },
  },
  {
    name: '清空个人播放列表失败：提示失败，列表不变',
    async run({ chrome, app }) {
      const long = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: null, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [long] };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{
          urlPattern: '*/api/playlist*',
          status: (_, method) => (method === 'DELETE' ? 500 : 200),
          body: (_, method) => (method === 'DELETE' ? { error: 'e2e' } : { playlist: [long] }),
        }],
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/music-library`);
      const button = (text) => `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '${text}')`;
      await page.waitFor(`!!document.querySelector('button[aria-label="播放列表"]')`, '播放列表按钮出现');
      await page.evaluate(`document.querySelector('button[aria-label="播放列表"]').click()`);
      await page.waitFor(`document.querySelectorAll('[data-playlist-item]').length === 1 && !${button('清空')}.disabled`, '播放列表展开');
      await page.evaluate(`${button('清空')}.click()`);
      await page.waitFor(`document.body.innerText.includes('清空播放列表失败')`, '提示清空失败');
      assert(await page.evaluate(`document.querySelectorAll('[data-playlist-item]').length === 1`), '清空失败时列表应不变');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '登出后停止出声',
    async run({ chrome, app }) {
      const page = await openResumedPlayer(chrome, app);
      await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
      await page.waitFor(`${storedPlayer}.isPlaying && ${storedPlayer}.currentTime > 8`, '开始播放');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Logout').click()`);
      await page.waitFor(`location.pathname === '${BASE}/login' && ${storedPlayer}.isPlaying === false`, '登出并暂停');
      const before = await page.evaluate(`${storedPlayer}.currentTime`);
      await sleep(1000);
      const after = await page.evaluate(`${storedPlayer}.currentTime`);
      assert(before === after, `登出后进度仍在前进：${before} → ${after}`);
      await page.close();
    },
  },
  {
    name: '连续切歌：前一首迟到的 HEAD 不能把它挂回来',
    async run({ chrome, app, fixtureDelays }) {
      // A（本地歌 3，20 秒）的请求晚 800ms 返回：先点 A 再点 B（网易云歌曲 2，30 秒），B 先挂上，A 的 HEAD 随后才到
      const a = { id: 3, title: 'fixture-a', artist: 'e2e', source: 'local', position: 0 };
      const b = { id: 2, neteaseId: 2, title: 'fixture-b', artist: 'e2e', source: 'netease', position: 1 };
      fixtureDelays.set('/streams/3/playlist.m3u8', 800);
      const saved = { currentTrack: null, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [a, b] };
      const page = await chrome.newPage({
        blockedUrls,
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`!!document.querySelector('button[aria-label="播放列表"]')`, '播放列表按钮出现');
      await page.evaluate(`document.querySelector('button[aria-label="播放列表"]').click()`);
      await page.waitFor(`document.querySelectorAll('[data-playlist-item] .cursor-pointer').length === 2`, '播放列表展开');
      await page.evaluate(`(() => {
        const items = document.querySelectorAll('[data-playlist-item] .cursor-pointer');
        items[0].click();
        items[1].click();
      })()`);
      const playingB = `(() => { const s = ${storedPlayer}; return s.isPlaying && s.currentTrack?.title === 'fixture-b' && Math.round(s.duration) === 30; })()`;
      await page.waitFor(playingB, '播放 B').catch(async (error) => {
        const s = await page.evaluate(storedPlayer);
        throw new Error(`${error.message}\n实际：${JSON.stringify({ title: s.currentTrack?.title, isPlaying: s.isPlaying, duration: s.duration, currentTime: s.currentTime })}\n页面异常：${page.exceptions.join(' | ')}`);
      });
      await sleep(2000); // A 的 HEAD 在 800ms 后到达；若它把 A 挂回来，时长会变成 20 秒
      const s = await page.evaluate(storedPlayer);
      fixtureDelays.delete('/streams/3/playlist.m3u8');
      assert(s.currentTrack?.title === 'fixture-b' && Math.round(s.duration) === 30 && s.isPlaying,
        `应仍在播放 B（30 秒），实际：${s.currentTrack?.title}，时长 ${s.duration}，isPlaying=${s.isPlaying}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '令牌只发给本站（后端与页面同源），调用方的请求头不丢',
    async run({ chrome, app, backendLog, thirdParty, thirdPartyLog }) {
      const page = await openLoggedIn(chrome, app);
      await page.evaluate(`(async () => {
        await fetch('/streams/1/playlist.m3u8?probe=plain', { method: 'HEAD' });
        await fetch('/streams/1/playlist.m3u8?probe=headers', { method: 'HEAD', headers: new Headers({ 'Content-Type': 'application/json' }) });
        await fetch('${thirdParty}/a/playlist.m3u8?probe=third', { method: 'HEAD' });
      })()`);
      const probe = (log, name) => log.find((r) => r.method === 'HEAD' && r.query.probe === name)?.headers;
      assert(probe(backendLog, 'plain')?.authorization === 'Bearer e2e-token', `后端请求应带令牌：${JSON.stringify(probe(backendLog, 'plain'))}`);
      const withHeaders = probe(backendLog, 'headers');
      assert(withHeaders?.authorization === 'Bearer e2e-token' && withHeaders?.['content-type'] === 'application/json',
        `传入 Headers 实例时应同时保留调用方的请求头与令牌：${JSON.stringify(withHeaders)}`);
      const third = probe(thirdPartyLog, 'third');
      assert(third && third.authorization === undefined, `第三方源不应收到令牌：${JSON.stringify(third)}`);
      await page.close();
    },
  },
  {
    name: '从登录表单登录：之后的请求带上登录接口给的令牌；登出后不再带令牌',
    async run({ chrome, app }) {
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/auth/login', body: { token: 'fresh-token', user } }],
      });
      await page.goto(`${app}${BASE}/login`);
      await page.waitFor(`!!document.querySelector('#username')`, '登录表单渲染');
      for (const [id, text] of [['username', 'e2e'], ['password', 'secret']]) {
        await page.evaluate(`document.querySelector('#${id}').focus()`);
        await page.send('Input.insertText', { text });
      }
      await page.evaluate(`document.querySelector('button[type="submit"]').click()`);
      await page.waitFor(`location.pathname === '${BASE}/music-library'`, '登录后进入曲库页');
      const auth = (r) => Object.entries(r.headers ?? {}).find(([name]) => name.toLowerCase() === 'authorization')?.[1];
      await until(() => page.requests.some((r) => new URL(r.url).pathname === '/api/tracks'), '曲库页请求歌曲');
      const tracks = page.requests.find((r) => new URL(r.url).pathname === '/api/tracks');
      assert(auth(tracks) === 'Bearer fresh-token', `登录后的请求应带登录接口给的令牌，实际 ${auth(tracks)}`);

      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Logout').click()`);
      await page.waitFor(`location.pathname === '${BASE}/login'`, '登出后到登录页');
      const since = page.requests.length;
      await page.evaluate(`fetch('/api/announcements').catch(() => {})`);
      const after = page.requests.slice(since).find((r) => new URL(r.url).pathname === '/api/announcements');
      assert(after && !auth(after), `登出后不应再带令牌，实际 ${after && auth(after)}`);
      await page.close();
    },
  },
  {
    name: '登录或注册失败：表单留在原处，显示服务端给的错误；后端重启时 nginx 回的 502 页面不原样显示',
    async run({ chrome, app }) {
      // 与后端 http.Error 一样，错误是一段 text/plain 文字；后端重启期间 nginx 回一整页 HTML
      let gatewayDown = false;
      const nginx502 = '<html><head><title>502 Bad Gateway</title></head><body><center><h1>502 Bad Gateway</h1></center><hr><center>nginx</center></body></html>';
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/auth/login', status: () => (gatewayDown ? 502 : 401), contentType: () => (gatewayDown ? 'text/html' : undefined), body: () => (gatewayDown ? nginx502 : 'Invalid username/email or password\n') },
          { urlPattern: '*/api/auth/register', status: 409, body: 'Username or email already exists\n' },
        ],
      });
      for (const [path, fields, error] of [
        ['login', ['username', 'password'], 'Invalid username/email or password'],
        ['register', ['usernameReg', 'emailReg', 'passwordReg'], 'Username or email already exists'],
      ]) {
        await page.goto(`${app}${BASE}/${path}`);
        await page.waitFor(`!!document.querySelector('#${fields[0]}')`, `${path} 表单渲染`);
        for (const id of fields) {
          await page.evaluate(`document.querySelector('#${id}').focus()`);
          await page.send('Input.insertText', { text: id === 'emailReg' ? 'e2e@example.invalid' : 'e2e' });
        }
        await page.evaluate(`document.querySelector('button[type="submit"]').click()`);
        await page.waitFor(`document.body.innerText.includes('${error}')`, `${path} 失败时显示服务端的错误`);
        assert(await page.evaluate(`location.pathname === '${BASE}/${path}' && document.querySelector('#${fields[0]}').value === 'e2e'`),
          `${path} 失败后应留在表单上并保留输入`);
      }

      // 后端重启：nginx 回 502 的 HTML 页面，显示通用的失败文案，不把整页 HTML 当错误信息
      gatewayDown = true;
      await page.goto(`${app}${BASE}/login`);
      await page.waitFor(`!!document.querySelector('#username')`, '登录表单渲染');
      for (const id of ['username', 'password']) {
        await page.evaluate(`document.querySelector('#${id}').focus()`);
        await page.send('Input.insertText', { text: 'e2e' });
      }
      await page.evaluate(`document.querySelector('button[type="submit"]').click()`);
      await page.waitFor(`document.body.innerText.includes('Login failed')`, '502 时显示通用的登录失败');
      const shown = await page.evaluate(`document.body.innerText`);
      assert(!shown.includes('502 Bad Gateway') && !shown.includes('<html>'), `502 时不应显示 nginx 的页面，实际页面文字：${shown}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '注册成功即已登录：进曲库页并留在那里，不再过两秒跳回登录页',
    async run({ chrome, app }) {
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/auth/register', body: { token: 'fresh-token', user } }],
      });
      await page.goto(`${app}${BASE}/register`);
      await page.waitFor(`!!document.querySelector('#usernameReg')`, '注册表单渲染');
      for (const [id, text] of [['usernameReg', 'e2e'], ['emailReg', 'e2e@example.invalid'], ['passwordReg', 'secret']]) {
        await page.evaluate(`document.querySelector('#${id}').focus()`);
        await page.send('Input.insertText', { text });
      }
      await page.evaluate(`document.querySelector('button[type="submit"]').click()`);
      await page.waitFor(`location.pathname === '${BASE}/music-library' && localStorage.getItem('authToken') === 'fresh-token'`, '注册后进入曲库页');
      // 原来的表单在 2 秒后 navigate('/login')：用户这时可能已经去了别的页，会被拽回来
      await page.evaluate(`[...document.querySelectorAll('a, button')].find((b) => b.innerText.trim() === 'Albums').click()`);
      await page.waitFor(`location.pathname === '${BASE}/albums'`, '去专辑页');
      await sleep(2500);
      const path = await page.evaluate('location.pathname');
      assert(path === `${BASE}/albums`, `注册后停在专辑页，实际被带到 ${path}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库在底部删一首：重取期间保留原列表，不换成加载页，滚动位置不跳回顶部；重取失败时提示，列表留着',
    async run({ chrome, app }) {
      const deleted = new Set();
      let refetchFails = false;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{
          urlPattern: '*/api/tracks*',
          delay: (url, method) => (method === 'GET' && deleted.size > 0 ? 500 : 0), // 删歌后的重取慢一些
          status: (url, method) => (method === 'GET' && refetchFails ? 500 : 200),
          body: (url, method) => {
            if (method === 'DELETE') {
              deleted.add(Number(url.pathname.split('/').pop()));
              return {};
            }
            return Array.from({ length: 300 }, (_, i) => ({ id: 100 + i, title: `scroll-${i}`, artist: 'e2e', source: 'local' })).filter(({ id }) => !deleted.has(id));
          },
        }],
        initScript: loggedIn('') + 'window.confirm = () => true;',
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`document.body.innerText.includes('scroll-299')`, '曲库渲染');
      // 记下加载页是否出现过
      await page.evaluate(`window.__loadingShown = false; new MutationObserver(() => {
        if (document.body.innerText.includes('Loading music library')) window.__loadingShown = true;
      }).observe(document.body, { childList: true, subtree: true })`);
      const deleteButton = (title) => `[...document.querySelectorAll('h3')].find((h) => h.innerText === ${JSON.stringify(title)}).closest('div.rounded-lg').querySelector('button[title="删除"]')`;
      for (const [title, fails] of [['scroll-290', false], ['scroll-280', true]]) {
        refetchFails = fails;
        await page.evaluate(`${deleteButton(title)}.scrollIntoView({ block: 'center' })`);
        await sleep(200);
        const before = await page.evaluate(`window.scrollY`);
        assert(before > 2000, `应已滚到曲库底部，实际 scrollY=${before}`);
        await page.evaluate(`${deleteButton(title)}.click()`);
        await page.waitFor(`document.body.innerText.includes('歌曲已删除')`, `${title} 删除成功`);
        if (fails) await page.waitFor(`document.body.innerText.includes('刷新曲库失败')`, '重取失败时提示');
        else await page.waitFor(`![...document.querySelectorAll('h3')].some((h) => h.innerText === ${JSON.stringify(title)})`, `${title} 从列表消失`, 5000);
        await sleep(700);
        const after = await page.evaluate(`window.scrollY`);
        assert(!(await page.evaluate(`window.__loadingShown`)), `${title}：重取期间不应换成加载页`);
        assert(Math.abs(after - before) < 600, `${title}：滚动位置应留在原处，${before} → ${after}`);
        assert(await page.evaluate(`document.body.innerText.includes('scroll-299')`), `${title}：列表应还在`);
      }
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库批量删除：服务端回 404 的歌（别的标签页刚删过）算已删除，不报失败；逐首发出删除请求',
    async run({ chrome, app }) {
      const tracks = [1, 2, 3].map((id) => ({ id, title: `lib-${id}`, artist: 'e2e', source: 'local' }));
      const deleted = [];
      let inFlight = 0;
      let maxInFlight = 0;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{
          urlPattern: '*/api/tracks*',
          // 删除请求到达时记下同时在途的请求数，应答后再减掉
          delay: (url, method) => {
            if (method !== 'DELETE') return 0;
            maxInFlight = Math.max(maxInFlight, ++inFlight);
            return 50;
          },
          status: (url, method) => {
            if (method !== 'DELETE') return 200;
            inFlight--;
            const id = Number(url.pathname.split('/').pop());
            deleted.push(id);
            return id === 2 ? 404 : 200;
          },
          body: (url, method) => (method === 'DELETE' ? {} : tracks.filter(({ id }) => !deleted.includes(id))),
        }],
        initScript: loggedIn('') + 'window.confirm = () => true;',
      });
      const clickButton = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes(${JSON.stringify(text)})).click()`);
      const hasButton = (text) => `[...document.querySelectorAll('button')].some((b) => b.innerText.includes(${JSON.stringify(text)}))`;
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`document.body.innerText.includes('lib-3')`, '曲库列出三首歌');
      await clickButton('批量操作');
      await page.waitFor(hasButton('全选'), '进入批量操作');
      await clickButton('全选');
      await page.waitFor(hasButton('删除 3 首'), '选中三首');
      await clickButton('删除 3 首');
      await page.waitFor(`document.body.innerText.includes('成功删除')`, '提示删除结果');
      const text = await page.evaluate('document.body.innerText');
      assert(text.includes('成功删除 3 首歌曲') && !text.includes('失败'), `404 的那首应算已删除，实际提示：${text.match(/成功删除[^\n]*/)?.[0]}`);
      assert(deleted.join() === '1,2,3' && maxInFlight === 1, `应逐首删除 1、2、3，实际 ${deleted.join()}，最多同时 ${maxInFlight} 个请求`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库删掉一首在个人播放列表里的歌：重取播放列表，面板里不再有它',
    async run({ chrome, app }) {
      const tracks = [1, 2].map((id) => ({ id, title: `lib-${id}`, artist: 'e2e', source: 'local' }));
      const deleted = [];
      // 与服务端一样：删曲目时把它从主人的播放列表里删掉（cache.PurgeFromPlaylist）
      const playlist = () => tracks.filter(({ id }) => !deleted.includes(id)).map(({ id, title }, position) => ({ trackId: id, title, artist: 'e2e', position }));
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          {
            urlPattern: '*/api/tracks*',
            body: (url, method) => {
              if (method !== 'DELETE') return tracks.filter(({ id }) => !deleted.includes(id));
              deleted.push(Number(url.pathname.split('/').pop()));
              return {};
            },
          },
          { urlPattern: '*/api/playlist', body: () => ({ playlist: playlist() }) },
        ],
        initScript: loggedIn('') + 'window.confirm = () => true;',
      });
      const storedTitles = `(JSON.parse(localStorage.getItem('playerState') || '{}').playlist || []).map((t) => t.title).join(',')`;
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`document.body.innerText.includes('lib-2') && ${storedTitles} === 'lib-1,lib-2'`, '曲库与播放列表都有两首');
      await page.evaluate(`document.querySelector('button[title="删除"]').click()`);
      await page.waitFor(`document.body.innerText.includes('歌曲已删除')`, '提示删除成功');
      await page.waitFor(`${storedTitles} === 'lib-2'`, '重取后播放列表只剩 lib-2');
      assert(deleted.join() === '1', `应删除 lib-1，实际 ${deleted.join()}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库删掉正在放的歌：与从播放列表删歌一样接着放它后面的那首，不从第一首放起',
    async run({ chrome, app }) {
      // 播放列表：30 秒的网易云歌曲 2、20 秒的本地歌 3（要删的）、网易云歌曲 4；曲库里只有本地歌 3
      const netease2 = { neteaseId: 2, title: 'room-netease', artist: 'e2e', source: 'netease' };
      const netease4 = { neteaseId: 4, title: 'short-netease', artist: 'e2e', source: 'netease' };
      let deleted = '';
      const responses = [
        {
          urlPattern: '*/api/tracks*',
          body: (url, method) => {
            if (method !== 'DELETE') return deleted ? [] : [{ id: 3, title: LOCAL_LONG.title, artist: 'e2e', source: 'local' }];
            deleted = url.pathname;
            return {};
          },
        },
        // 与服务端一样：删曲目时把它从主人的播放列表里删掉（cache.PurgeFromPlaylist）
        { urlPattern: '*/api/playlist', body: () => ({ playlist: (deleted ? [netease2, netease4] : [netease2, LOCAL_LONG, netease4]).map((t, position) => ({ ...t, position })) }) },
      ];
      const page = await openPlayingLocalTrack(chrome, app, [netease2, LOCAL_LONG, netease4], { responses });
      await page.evaluate(`[...document.querySelectorAll('[data-playlist-item] .cursor-pointer')][1].click()`);
      await page.waitFor(`${storedPlayer}.isPlaying && ${storedPlayer}.currentTrack?.title === '${LOCAL_LONG.title}'`, '在放列表中间的本地歌 3');
      await page.evaluate(`window.confirm = () => true`);
      await page.waitFor(`!!document.querySelector('button[title="删除"]')`, '曲库显示本地歌 3');
      await page.evaluate(`document.querySelector('button[title="删除"]').click()`);
      await page.waitFor(`document.body.innerText.includes('歌曲已删除')`, '提示删除成功');
      await page.waitFor(`${storedPlayer}.currentTrack?.title === 'short-netease' && ${storedPlayer}.playlist.map((t) => t.title).join() === 'room-netease,short-netease'`, '接着放它后面的网易云歌曲 4，列表里没有本地歌 3');
      assert(deleted === '/api/tracks/3', `应删除曲目 3，实际 ${deleted}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库删掉暂停中的当前歌：换上它后面的那首，但不出声',
    async run({ chrome, app }) {
      // 播放列表：30 秒的网易云歌曲 2、20 秒的本地歌 3（暂停后删掉）、网易云歌曲 4；曲库里只有本地歌 3
      const netease2 = { neteaseId: 2, title: 'room-netease', artist: 'e2e', source: 'netease' };
      const netease4 = { neteaseId: 4, title: 'short-netease', artist: 'e2e', source: 'netease' };
      let deleted = false;
      const responses = [
        {
          urlPattern: '*/api/tracks*',
          body: (_url, method) => {
            if (method === 'DELETE') { deleted = true; return {}; }
            return deleted ? [] : [{ id: 3, title: LOCAL_LONG.title, artist: 'e2e', source: 'local' }];
          },
        },
        // 与服务端一样：删曲目时把它从主人的播放列表里删掉（cache.PurgeFromPlaylist）
        { urlPattern: '*/api/playlist', body: () => ({ playlist: (deleted ? [netease2, netease4] : [netease2, LOCAL_LONG, netease4]).map((t, position) => ({ ...t, position })) }) },
      ];
      const page = await openPlayingLocalTrack(chrome, app, [netease2, LOCAL_LONG, netease4], { responses });
      await page.evaluate(`[...document.querySelectorAll('[data-playlist-item] .cursor-pointer')][1].click()`);
      await page.waitFor(`${storedPlayer}.isPlaying && ${storedPlayer}.currentTrack?.title === '${LOCAL_LONG.title}'`, '在放本地歌 3');
      const button = (text) => `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '${text}')`;
      await page.waitFor(`!!${button('Now Playing')}`, '曲库卡片显示 Now Playing');
      await page.evaluate(`${button('Now Playing')}.click()`);
      await page.waitFor(`!${storedPlayer}.isPlaying`, '暂停本地歌 3');
      await page.evaluate(`window.confirm = () => true`);
      await page.evaluate(`document.querySelector('button[title="删除"]').click()`);
      await page.waitFor(`${storedPlayer}.currentTrack?.title === 'short-netease'`, '换上本地歌 3 后面的网易云歌曲 4');
      await sleep(1500); // 网易云歌曲 4 早已加载完：出声的话这时 isPlaying 已为 true
      assert(!(await page.evaluate(`${storedPlayer}.isPlaying`)), '暂停中删掉当前歌，换上的下一首不应出声');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库里点正在放的那首（显示着暂停图标）：暂停而不是从头重放，再点从原来的进度继续',
    async run({ chrome, app }) {
      const responses = [{ urlPattern: '*/api/tracks*', body: [{ id: 3, title: LOCAL_LONG.title, artist: 'e2e', source: 'local' }] }];
      const page = await openPlayingLocalTrack(chrome, app, [LOCAL_LONG], { responses });
      const button = (text) => `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '${text}')`;
      await page.waitFor(`!!${button('Now Playing')} && ${storedPlayer}.currentTime > 1`, '曲库卡片显示 Now Playing，放过 1 秒');
      await page.evaluate(`${button('Now Playing')}.click()`);
      await page.waitFor(`!${storedPlayer}.isPlaying`, '点正在放的那首后暂停');
      const pausedAt = await page.evaluate(`${storedPlayer}.currentTime`);
      assert(pausedAt > 1, `暂停时应停在原来的进度，实际 ${pausedAt} 秒（从头重放了）`);
      await page.waitFor(`!!${button('Play')}`, '暂停后卡片显示 Play');
      await page.evaluate(`${button('Play')}.click()`);
      await page.waitFor(`${storedPlayer}.isPlaying`, '再点继续播放');
      await sleep(300);
      const resumedAt = await page.evaluate(`${storedPlayer}.currentTime`);
      assert(resumedAt >= pausedAt, `应从 ${pausedAt} 秒继续，实际 ${resumedAt} 秒`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库批量删掉正在放的歌和它前面的歌：接着放它后面的那首，不多跳一首',
    async run({ chrome, app }) {
      // 播放列表：本地歌 1、本地歌 3（在放）、30 秒的网易云歌曲 2、网易云歌曲 4；曲库里是本地歌 1 与 3，一起删掉
      const netease2 = { neteaseId: 2, title: 'room-netease', artist: 'e2e', source: 'netease' };
      const netease4 = { neteaseId: 4, title: 'short-netease', artist: 'e2e', source: 'netease' };
      const local = [LOCAL_SHORT, LOCAL_LONG];
      const deleted = new Set();
      const responses = [
        {
          urlPattern: '*/api/tracks*',
          body: (url, method) => {
            if (method === 'DELETE') {
              deleted.add(url.pathname.split('/').pop());
              return {};
            }
            return local.filter((t) => !deleted.has(t.id)).map((t) => ({ id: Number(t.id), title: t.title, artist: 'e2e', source: 'local' }));
          },
        },
        // 与服务端一样：删曲目时把它从主人的播放列表里删掉（cache.PurgeFromPlaylist）
        { urlPattern: '*/api/playlist', body: () => ({ playlist: [...local.filter((t) => !deleted.has(t.id)), netease2, netease4].map((t, position) => ({ ...t, position })) }) },
      ];
      const page = await openPlayingLocalTrack(chrome, app, [LOCAL_SHORT, LOCAL_LONG, netease2, netease4], { responses });
      await page.evaluate(`[...document.querySelectorAll('[data-playlist-item] .cursor-pointer')][1].click()`);
      await page.waitFor(`${storedPlayer}.isPlaying && ${storedPlayer}.currentTrack?.title === '${LOCAL_LONG.title}'`, '在放第二首本地歌 3');
      await page.evaluate(`window.confirm = () => true`);
      const clickButton = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes(${JSON.stringify(text)})).click()`);
      const hasButton = (text) => `[...document.querySelectorAll('button')].some((b) => b.innerText.includes(${JSON.stringify(text)}))`;
      await page.waitFor(`document.body.innerText.includes('${LOCAL_SHORT.title}')`, '曲库列出两首本地歌');
      await clickButton('批量操作');
      await page.waitFor(hasButton('全选'), '进入批量操作');
      await clickButton('全选');
      await page.waitFor(hasButton('删除 2 首'), '选中两首');
      await clickButton('删除 2 首');
      await page.waitFor(`document.body.innerText.includes('成功删除 2 首歌曲')`, '提示删除成功');
      await page.waitFor(`${storedPlayer}.playlist.map((t) => t.title).join() === 'room-netease,short-netease'`, '播放列表只剩两首网易云歌曲');
      await page.waitFor(`${storedPlayer}.currentTrack?.title !== '${LOCAL_LONG.title}'`, '换掉已删除的本地歌 3');
      const now = await page.evaluate(`${storedPlayer}.currentTrack?.title`);
      assert(now === 'room-netease', `应接着放本地歌 3 后面的网易云歌曲 2，实际 ${now}`);
      assert([...deleted].sort().join() === '1,3', `应删除曲目 1 与 3，实际 ${[...deleted].join()}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库批量加入播放列表：已在列表的不发，其余一个批量请求加入，按实际结果提示一次、只重取一次播放列表；后端没有批量接口（404）时逐首 POST',
    async run({ chrome, app }) {
      const tracks = [1, 2, 3].map((id) => ({ id, title: `lib-${id}`, artist: 'e2e', source: 'local' }));
      const playlist = [{ trackId: 2, title: 'lib-2', artist: 'e2e', position: 0 }]; // lib-2 已在播放列表里
      for (const batchSupported of [true, false]) {
        const backend = batchSupported ? '有批量接口' : '没有批量接口';
        const page = await chrome.newPage({
          blockedUrls,
          responses: [
            { urlPattern: '*/api/tracks*', body: tracks },
            // 前端先于后端上线时，旧后端没有这条路由：落到静态文件服务，回 404
            { urlPattern: '*/api/playlist/batch', status: batchSupported ? 200 : 404, body: batchSupported ? { results: [{ added: true }, { added: true }] } : {} },
            {
              urlPattern: '*/api/playlist',
              body: (_url, method) => {
                if (method === 'POST') return { message: 'ok' };
                return { playlist };
              },
            },
          ],
          initScript: loggedIn(''),
        });
        const clickButton = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes(${JSON.stringify(text)})).click()`);
        const hasButton = (text) => `[...document.querySelectorAll('button')].some((b) => b.innerText.includes(${JSON.stringify(text)}))`;
        await page.goto(`${app}${BASE}/music-library`);
        await page.waitFor(`document.body.innerText.includes('lib-3')`, '曲库列出三首歌');
        await until(() => page.requests.some((r) => r.method === 'GET' && new URL(r.url).pathname === '/api/playlist'), '取回播放列表');
        await page.waitFor(`JSON.parse(localStorage.getItem('playerState') || '{}').playlist?.length === 1`, '播放列表里有 lib-2');
        const since = page.requests.length;
        await clickButton('批量操作');
        await page.waitFor(hasButton('全选'), '进入批量操作');
        await clickButton('全选');
        await page.waitFor(hasButton('添加 3 首'), '选中三首');
        await clickButton('添加 3 首');
        await page.waitFor(hasButton('个人播放列表'), '打开添加菜单');
        await clickButton('个人播放列表');
        await page.waitFor(`document.body.innerText.includes('已添加 2 首到播放列表')`, `${backend}：提示添加结果`);
        await sleep(300);
        const text = await page.evaluate('document.body.innerText');
        assert(text.includes('已添加 2 首到播放列表，1 首已在列表中'), `${backend}：提示应按实际结果，实际：${text.match(/已添加[^\n]*/g)}`);
        assert(!text.includes('《lib-1》已添加') && !text.includes('已在播放列表中'), `${backend}：批量添加不应逐首提示`);
        const api = page.requests.slice(since).filter((r) => r.method !== 'OPTIONS');
        const posted = (path) => api.filter((r) => r.method === 'POST' && new URL(r.url).pathname === path).map((r) => JSON.parse(r.postData));
        const batches = posted('/api/playlist/batch').map((body) => body.items.map((item) => item.trackId).join());
        const singles = posted('/api/playlist').map((body) => body.trackId).join();
        const gets = api.filter((r) => r.method === 'GET' && new URL(r.url).pathname === '/api/playlist').length;
        const expected = batchSupported ? { batches: '1,3', singles: '' } : { batches: '1,3', singles: '1,3' };
        assert(batches.join('|') === expected.batches && singles === expected.singles && gets === 1,
          `${backend}：应批量 POST [${expected.batches}]、逐首 POST [${expected.singles}]、重取一次播放列表，实际批量 [${batches.join('|')}]、逐首 [${singles}]、GET ${gets} 次`);
        assert(await page.evaluate(`![...document.querySelectorAll('button')].some((b) => b.innerText.includes('取消选择'))`), `${backend}：添加后退出批量操作`);
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      }
    },
  },
  {
    name: '未知地址回到首页而不是一片空白；专辑页没有指向不存在页面的编辑按钮',
    async run({ chrome, app }) {
      const album = { id: 1, userId: 1, name: 'e2e-album', artist: 'e2e', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/tracks*', body: [] },
          { urlPattern: '*/api/albums', body: [album] },
          { urlPattern: '*/api/albums/1', body: { ...album, tracks: [] } },
        ],
        initScript: loggedIn(''),
      });
      // 原来的编辑按钮跳到这里：没有这条路由，也没有兜底，主区域空白
      await page.goto(`${app}${BASE}/album/1/edit`);
      await page.waitFor(`location.pathname === '${BASE}/music-library'`, '未知地址被带到曲库页');

      await page.goto(`${app}${BASE}/albums`);
      await page.waitFor(`document.body.innerText.includes('e2e-album')`, '专辑列表渲染');
      await page.goto(`${app}${BASE}/album/1`);
      await page.waitFor(`document.body.innerText.includes('歌曲列表')`, '专辑详情渲染');
      assert(!(await page.evaluate(`document.body.innerText.includes('编辑专辑')`)), '专辑详情不应再有“编辑专辑”按钮');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '创建专辑：封面上传失败时不建专辑、表单原样留着；专辑请求失败后重试不再传一份封面；专辑请求还没回来时再点“创建”也只建一个，“取消”也点不了',
    async run({ chrome, app }) {
      const created = { id: 9, userId: 1, name: 'e2e-new', artist: 'e2e', coverPath: '/static/covers/x.png', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' };
      let coverFails = true;
      let albumFails = true;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/tracks*', body: [] },
          { urlPattern: '*/api/upload/cover', status: () => (coverFails ? 500 : 200), body: () => (coverFails ? { error: 'Failed to upload cover' } : { coverPath: created.coverPath }) },
          {
            urlPattern: '*/api/albums',
            delay: (_url, method) => (method === 'POST' ? 800 : 0),
            status: (_url, method) => (method === 'POST' && albumFails ? 500 : 200),
            body: (_url, method) => (method !== 'POST' ? [] : albumFails ? { error: 'Failed to create album' } : { album: created }),
          },
          { urlPattern: '*/api/albums/9', body: { ...created, tracks: [] } },
          { urlPattern: '*/api/albums/9/tracks', body: [] },
        ],
        initScript: loggedIn(''),
      });
      const postsTo = (path) => page.requests.filter((r) => r.method === 'POST' && new URL(r.url).pathname === path);
      const posts = (path) => postsTo(path).length;
      const submit = `document.querySelector('button[type="submit"]')`;
      await page.goto(`${app}${BASE}/albums`);
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.includes('创建新专辑'))`, '专辑页渲染');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes('创建新专辑')).click()`);
      await page.waitFor(`!!document.querySelector('#cover-upload')`, '创建表单展开');
      for (const [index, text] of [[0, 'e2e'], [1, 'e2e-new']]) {
        await page.evaluate(`document.querySelectorAll('form input[type="text"]')[${index}].focus()`);
        await page.send('Input.insertText', { text });
      }
      await page.evaluate(`(() => {
        const input = document.querySelector('#cover-upload');
        const files = new DataTransfer();
        files.items.add(new File(['x'], 'cover.png', { type: 'image/png' }));
        input.files = files.files;
        input.dispatchEvent(new Event('change', { bubbles: true }));
      })()`);

      await page.evaluate(`${submit}.click()`);
      await page.waitFor(`document.body.innerText.includes('封面上传失败，专辑没有创建')`, '封面上传失败的提示');
      await sleep(300);
      assert(posts('/api/albums') === 0, `封面没传上去不应创建专辑，实际发了 ${posts('/api/albums')} 次 POST /api/albums`);
      assert(await page.evaluate(`!${submit}.disabled && document.querySelector('form').innerText.includes('cover.png')
        && document.querySelectorAll('form input[type="text"]')[1].value === 'e2e-new'`), '失败后表单、已选封面和填好的字段都应留着，可以直接再点创建');

      // 封面传上去了、专辑没建成：重试时用已经传好的封面，不再上传一份（每次上传都是新对象）
      coverFails = false;
      await page.evaluate(`${submit}.click()`);
      await page.waitFor(`document.body.innerText.includes('创建专辑失败')`, '专辑请求失败的提示');
      await page.waitFor(`!${submit}.disabled`, '专辑请求失败后可以再点创建');
      albumFails = false;
      await page.evaluate(`${submit}.click()`);
      await until(() => posts('/api/albums') === 2, '第三次点创建发出 POST /api/albums');
      const coverPaths = postsTo('/api/albums').map((r) => JSON.parse(r.postData).coverPath);
      assert(JSON.stringify(coverPaths) === JSON.stringify([created.coverPath, created.coverPath]), `两次建专辑都应带上传好的封面，实际 ${JSON.stringify(coverPaths)}`);
      assert(await page.evaluate(`${submit}.disabled && ${submit}.innerText.includes('创建中')`), '专辑请求进行中提交按钮应禁用并显示“创建中…”');
      // 请求照样完成并跳到新专辑页，这时能取消只会让人以为没建
      assert(await page.evaluate(`[...document.querySelectorAll('form button')].find((b) => b.innerText.trim() === '取消').disabled`), '专辑请求进行中“取消”应禁用');
      assert(await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes('创建新专辑')).disabled`), '专辑请求进行中“创建新专辑”（收起表单）应禁用');
      await page.evaluate(`${submit}.click()`);
      await page.waitFor(`location.pathname === '${BASE}/album/9'`, '创建成功后进入新专辑页');
      await sleep(300);
      assert(posts('/api/albums') === 2, `请求进行中再点创建不应再建一个专辑，实际发了 ${posts('/api/albums')} 次 POST /api/albums`);
      assert(posts('/api/upload/cover') === 2, `封面应上传两次（失败一次、成功一次，专辑失败后的重试复用），实际 ${posts('/api/upload/cover')} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '文件还没传完时点“取消”中止上传：提示已取消、不重取列表，之后不再弹出“歌曲上传成功”（曲库上传与专辑上传）',
    async run({ chrome, app }) {
      const album = { id: 7, userId: 1, artist: 'e2e', name: 'e2e-album', coverPath: '', genre: '' };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/tracks*', body: [] },
          { urlPattern: '*/api/upload', delay: 1500, status: 201, body: { message: 'Track upload started', trackId: 5 } },
          { urlPattern: '*/api/albums/7', body: album },
          { urlPattern: '*/api/albums/7/tracks', body: [] },
          { urlPattern: '*/api/albums/upload-tracks', delay: 1500, body: { message: 'Tracks uploaded successfully', count: 1, failed: 0 } },
        ],
        initScript: loggedIn(''),
      });
      const button = (text) => `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === ${JSON.stringify(text)})`;
      const requestsTo = (path) => page.requests.filter((r) => r.method !== 'OPTIONS' && new URL(r.url).pathname === path).length;
      // 请求真的被中止了：替身到点应答时，CDP 因为请求已不存在报 Invalid InterceptionId
      const abortedRequests = () => page.exceptions.filter((e) => e.includes('Invalid InterceptionId')).length;

      for (const [index, { path, open, endpoint, list }] of [
        { path: '/music-library', open: '上传音乐', endpoint: '/api/upload', list: '/api/tracks' },
        { path: '/album/7', open: '添加单曲', endpoint: '/api/albums/upload-tracks', list: '/api/albums/7/tracks' },
      ].entries()) {
        await page.goto(`${app}${BASE}${path}`);
        await page.waitFor(`!!${button(open)}`, `${path} 渲染`);
        await page.evaluate(`${button(open)}.click()`);
        await page.waitFor(`!!document.querySelector('#track-upload')`, `${path} 上传表单展开`);
        await page.evaluate(`(() => {
          const input = document.querySelector('#track-upload');
          const files = new DataTransfer();
          files.items.add(new File(['x'], 'song.mp3', { type: 'audio/mpeg' }));
          input.files = files.files;
          input.dispatchEvent(new Event('change', { bubbles: true }));
        })()`);
        await page.waitFor(`${button('上传')} && !${button('上传')}.disabled`, `${path} 选好文件后可以上传`);
        await page.evaluate(`${button('上传')}.click()`);
        await until(() => requestsTo(endpoint) === 1, `${path} 发出 POST ${endpoint}`);
        const listLoads = requestsTo(list);

        // CDP 拦截下 XHR 只触发 upload.loadstart、不触发 upload.load：表单一直处在“文件还在传”
        await page.evaluate(`${button('取消')}.click()`);
        await page.waitFor(`document.body.innerText.includes('已取消上传')`, `${path} 提示已取消上传`);
        await sleep(2000);
        assert(!(await page.evaluate(`document.body.innerText.includes('歌曲上传成功')`)), `${path} 取消后替身应答到了也不应提示“歌曲上传成功”`);
        // 文件没传完，服务端什么也不建：不用重取列表
        assert(requestsTo(list) === listLoads, `${path} 取消后不应重取 ${list}，实际 ${requestsTo(list) - listLoads} 次`);
        assert(abortedRequests() === index + 1, `${path} 点取消应中止 POST ${endpoint}，替身照常应答了它`);
      }
      const exceptions = page.exceptions.filter((e) => !e.includes('Invalid InterceptionId'));
      assert(exceptions.length === 0, `页面异常：${exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '上传经真实的本地服务：文件传完、等服务端处理时“取消”禁用并显示“服务端处理中”，处理完提示成功；请求带本页的令牌，收到 401 跳到登录页（曲库上传与专辑上传）',
    async run({ chrome, app, backendLog, fixtureStatuses, fixtureDelays }) {
      const album = { id: 7, userId: 1, artist: 'e2e', name: 'e2e-album', coverPath: '', genre: '' };
      // 上传接口不拦截：经 preview 代理发到夹具服务器，XHR 的 upload.load 才会触发（CDP 拦截下不触发）
      const page = await chrome.newPage({
        responses: [
          { urlPattern: '*/api/tracks*', body: [] },
          { urlPattern: '*/api/albums/7', body: album },
          { urlPattern: '*/api/albums/7/tracks', body: [] },
        ],
        initScript: loggedIn(''),
      });
      const button = (text) => `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === ${JSON.stringify(text)})`;
      const forms = [
        { path: '/music-library', open: '上传音乐', endpoint: '/api/upload', status: 201 },
        { path: '/album/7', open: '添加单曲', endpoint: '/api/albums/upload-tracks', status: 200 },
      ];
      const startUpload = async (path, open) => {
        await page.goto(`${app}${BASE}${path}`);
        await page.waitFor(`!!${button(open)}`, `${path} 渲染`);
        await page.evaluate(`${button(open)}.click()`);
        await page.waitFor(`!!document.querySelector('#track-upload')`, `${path} 上传表单展开`);
        await page.evaluate(`(() => {
          const input = document.querySelector('#track-upload');
          const files = new DataTransfer();
          files.items.add(new File([new Uint8Array(64 * 1024)], 'song.mp3', { type: 'audio/mpeg' }));
          input.files = files.files;
          input.dispatchEvent(new Event('change', { bubbles: true }));
        })()`);
        await page.waitFor(`${button('上传')} && !${button('上传')}.disabled`, `${path} 选好文件后可以上传`);
        await page.evaluate(`${button('上传')}.click()`);
      };
      try {
        for (const { path, open, endpoint, status } of forms) {
          fixtureStatuses.set(endpoint, status);
          fixtureDelays.set(endpoint, 1500); // 服务端处理 1.5 秒
          const since = backendLog.length;
          await startUpload(path, open);
          await page.waitFor(`${button('服务端处理中…')}?.disabled && ${button('取消')}?.disabled`, `${path} 文件传完后显示服务端处理中，“取消”禁用`);
          await page.waitFor(`document.body.innerText.includes('歌曲上传成功')`, `${path} 处理完提示上传成功`);
          const posted = backendLog.slice(since).find((r) => r.method === 'POST' && r.path === endpoint);
          assert(posted?.headers.authorization === 'Bearer e2e-token', `${path} 上传应带本页的令牌，实际 ${posted?.headers.authorization}`);
          fixtureDelays.delete(endpoint);
        }
        fixtureStatuses.set('/api/upload', 401);
        await startUpload('/music-library', '上传音乐');
        await page.waitFor(`location.pathname === '${BASE}/login'`, '上传收到 401 跳到登录页');
        assert(await page.evaluate(`localStorage.getItem('authToken') === null`), '收到 401 应清除登录态');
      } finally {
        for (const { endpoint } of forms) {
          fixtureStatuses.delete(endpoint);
          fixtureDelays.delete(endpoint);
        }
      }
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '上传表单：封面只收服务端接受的 JPEG、PNG、GIF、WebP；选 SVG 当场提示，不等上传后被拒',
    async run({ chrome, app }) {
      const page = await chrome.newPage({ blockedUrls, responses: [{ urlPattern: '*/api/tracks*', body: [] }], initScript: loggedIn('') });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.includes('上传音乐'))`, '上传按钮出现');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes('上传音乐')).click()`);
      await page.waitFor(`!!document.querySelector('#cover-upload')`, '上传表单展开');
      // 与用户在文件对话框里选文件一样：给 input 换上文件列表并触发 change
      const chooseCover = (name, type) => page.evaluate(`(() => {
        const input = document.querySelector('#cover-upload');
        const files = new DataTransfer();
        files.items.add(new File(['x'], ${JSON.stringify(name)}, { type: ${JSON.stringify(type)} }));
        input.files = files.files;
        input.dispatchEvent(new Event('change', { bubbles: true }));
      })()`);
      const coverLabel = `document.querySelector('label[for="cover-upload"]').parentElement.innerText`;

      await chooseCover('evil.svg', 'image/svg+xml');
      await page.waitFor(`document.body.innerText.includes('封面只支持 JPEG、PNG、GIF、WebP 图片')`, '选 SVG 时提示支持的格式');
      assert(!(await page.evaluate(`${coverLabel}.includes('evil.svg')`)), 'SVG 不应被选为封面');

      await chooseCover('cover.png', 'image/png');
      await page.waitFor(`${coverLabel}.includes('cover.png')`, 'PNG 被选为封面');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '公告弹窗里点“我知道了”后铃铛的未读数立即清零（原来要重新打开下拉才更新）',
    async run({ chrome, app }) {
      let read = false;
      const announcement = () => ({ id: 'a1', title: '新版本上线', content: '内容', version: '2.0', type: 'info', isRead: read, createdAt: '2026-12-24T00:00:00Z', updatedAt: '2026-12-24T00:00:00Z' });
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/announcements/a1/read', body: (_url, method) => { if (method === 'PUT') read = true; return { success: true }; } },
          { urlPattern: '*/api/announcements', body: () => ({ success: true, data: [announcement()] }) },
        ],
        initScript: loggedIn(),
      });
      await page.goto(`${app}${BASE}/music-library`);
      const bell = `[...document.querySelectorAll('button')].find((b) => b.offsetWidth > 0 && b.querySelector('.lucide-bell'))`;
      await page.waitFor(`${bell}?.querySelector('span')?.innerText === '1'`, '铃铛显示 1 条未读');
      await page.evaluate(`${bell}.click()`);
      await page.waitFor(`[...document.querySelectorAll('span')].some((s) => s.innerText === '新版本上线')`, '下拉列出公告');
      await page.evaluate(`[...document.querySelectorAll('span')].find((s) => s.innerText === '新版本上线').click()`);
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '我知道了')`, '公告弹窗打开');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '我知道了').click()`);
      await page.waitFor(`![...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '我知道了')`, '弹窗关闭');
      await page.waitFor(`!${bell}.querySelector('span')`, '铃铛的未读数清零');
      assert(read, '应向服务端标记已读');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '公告管理页：接口失败时显示服务端给的原因（如“需要管理员权限”），不是 HTTP 状态码',
    async run({ chrome, app }) {
      const denied = { success: false, message: '需要管理员权限' };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/announcements*', status: 403, body: denied }],
        initScript: loggedIn(''),
      });
      await page.goto(`${app}${BASE}/announcements`);
      await page.waitFor(`document.body.innerText.includes('需要管理员权限')`, '显示服务端给的原因').catch(async (error) => {
        throw new Error(`${error.message}\n页面：${(await page.evaluate('document.body.innerText')).slice(0, 300)}`);
      });
      assert(!(await page.evaluate(`document.body.innerText.includes('HTTP 403')`)), '不应只显示 HTTP 状态码');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '公告管理：标题留空点“发布公告”，浏览器按 required 在弹窗里拦下，不发请求',
    async run({ chrome, app }) {
      const page = await openAnnouncementManager(chrome, app, [
        { urlPattern: '*/api/announcements', body: { success: true, data: [] } },
      ]);
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '发布公告').click()`);
      await page.waitFor(`!!${announcementDialog('发布新公告')}`, '弹窗打开');
      const dialog = announcementDialog('发布新公告');
      await page.evaluate(`(() => {
        const d = ${dialog};
        d.querySelector('input[placeholder="请输入公告标题"]').addEventListener('invalid', () => { window.__titleInvalid = true; });
        d.querySelector('input[placeholder="例如: 1.2.0"]').focus();
      })()`);
      await page.send('Input.insertText', { text: '2.0' });
      await page.evaluate(`${dialog}.querySelector('textarea').focus()`);
      await page.send('Input.insertText', { text: '内容-e2e' });
      const since = page.requests.length;
      await page.evaluate(`${dialogButton('发布新公告', '发布公告')}.click()`);
      await sleep(300);
      assert(await page.evaluate('window.__titleInvalid === true'), '标题留空时浏览器应按 required 拦下（标题输入框应触发 invalid）');
      assert(!page.requests.slice(since).some((r) => r.method === 'POST'), '不应发出请求');
      assert(await page.evaluate(`!!${dialog}`), '弹窗应留着');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '公告管理：发布失败时原因显示在弹窗里、填好的内容留着；再点发布成功后弹窗关掉并提示成功',
    async run({ chrome, app }) {
      let posts = 0;
      const created = { id: 'n1', title: '新版本-e2e', content: '内容-e2e', version: '2.0', type: 'info', isRead: false, createdAt: '2026-12-25T00:00:00Z', updatedAt: '2026-12-25T00:00:00Z' };
      const page = await openAnnouncementManager(chrome, app, [{
        urlPattern: '*/api/announcements',
        // 夹具先取 body 再取 status：计数在 body 里加
        body: (_url, method) => {
          if (method !== 'POST') return { success: true, data: posts > 1 ? [created] : [] };
          posts += 1;
          return posts === 1 ? { success: false, message: '请求参数错误' } : { success: true, data: created };
        },
        status: (_url, method) => (method === 'POST' && posts === 1 ? 400 : 200),
      }]);
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '发布公告').click()`);
      await page.waitFor(`!!${announcementDialog('发布新公告')}`, '弹窗打开');
      const dialog = announcementDialog('发布新公告');
      const fill = async (selector, text) => {
        await page.evaluate(`${dialog}.querySelector(${JSON.stringify(selector)}).focus()`);
        await page.send('Input.insertText', { text });
      };
      await fill('input[placeholder="请输入公告标题"]', '新版本-e2e');
      await fill('input[placeholder="例如: 1.2.0"]', '2.0');
      await fill('textarea', '内容-e2e');

      await page.evaluate(`${dialogButton('发布新公告', '发布公告')}.click()`);
      await page.waitFor(`${dialog}?.innerText.includes('请求参数错误')`, '弹窗里显示失败原因').catch(async (error) => {
        throw new Error(`${error.message}\n页面：${(await page.evaluate('document.body.innerText')).slice(0, 300)}`);
      });
      assert(await page.evaluate(`${dialog}.querySelector('input[placeholder="请输入公告标题"]').value === '新版本-e2e'`), '失败后填好的标题应留着');

      await page.evaluate(`${dialogButton('发布新公告', '发布公告')}.click()`);
      await page.waitFor(`!${dialog} && document.body.innerText.includes('公告创建成功')`, '发布成功后弹窗关掉并提示成功');
      const sent = page.requests.filter((r) => r.method === 'POST' && new URL(r.url).pathname === '/api/announcements');
      assert(sent.length === 2 && JSON.parse(sent[1].postData).title === '新版本-e2e', `应发出 2 次发布请求且带上标题，实际 ${sent.length} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '公告管理：保存途中点遮罩或“取消”关不掉弹窗，失败原因仍显示在弹窗里',
    async run({ chrome, app }) {
      const page = await openAnnouncementManager(chrome, app, [{
        urlPattern: '*/api/announcements',
        delay: (_url, method) => (method === 'POST' ? 1500 : 0),
        body: (_url, method) => (method === 'POST' ? { success: false, message: '请求参数错误' } : { success: true, data: [] }),
        status: (_url, method) => (method === 'POST' ? 400 : 200),
      }]);
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '发布公告').click()`);
      await page.waitFor(`!!${announcementDialog('发布新公告')}`, '弹窗打开');
      const dialog = announcementDialog('发布新公告');
      for (const [selector, text] of [['input[placeholder="请输入公告标题"]', '标题-e2e'], ['input[placeholder="例如: 1.2.0"]', '2.0'], ['textarea', '内容-e2e']]) {
        await page.evaluate(`${dialog}.querySelector(${JSON.stringify(selector)}).focus()`);
        await page.send('Input.insertText', { text });
      }
      await page.evaluate(`${dialogButton('发布新公告', '发布公告')}.click()`);
      await page.waitFor(`!!${dialogButton('发布新公告', '发布中...')}`, '保存中');
      await page.evaluate(`${dialog}.click()`); // 点遮罩
      assert(await page.evaluate(`!!${dialog}`), '保存途中点遮罩不应关掉弹窗');
      await page.evaluate(`${dialogButton('发布新公告', '取消')}.click()`);
      assert(await page.evaluate(`!!${dialog}`), '保存途中点“取消”不应关掉弹窗');
      await page.waitFor(`${dialog}?.innerText.includes('请求参数错误')`, '弹窗里显示失败原因', 8000);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '公告管理：编辑公告改标题后点“更新公告”，PUT 带上改过的标题与原来的其他内容，弹窗关掉并提示更新成功',
    async run({ chrome, app }) {
      const a1 = { id: 'a1', title: '旧标题-e2e', content: '原来的内容', version: '1.0', type: 'warning', isRead: false, createdAt: '2026-12-24T00:00:00Z', updatedAt: '2026-12-24T00:00:00Z' };
      const page = await openAnnouncementManager(chrome, app, [
        { urlPattern: '*/api/announcements/a1', body: { success: true, data: { ...a1, title: '新标题-e2e' } } },
        { urlPattern: '*/api/announcements', body: { success: true, data: [a1] } },
      ]);
      await page.evaluate(`document.querySelector('button[title="编辑公告"]').click()`);
      await page.waitFor(`!!${announcementDialog('编辑公告')}`, '编辑弹窗打开');
      const dialog = announcementDialog('编辑公告');
      await page.evaluate(`(() => { const input = ${dialog}.querySelector('input[placeholder="请输入公告标题"]'); input.focus(); input.select(); })()`);
      await page.send('Input.insertText', { text: '新标题-e2e' });
      await page.evaluate(`${dialogButton('编辑公告', '更新公告')}.click()`);
      await page.waitFor(`!${dialog} && document.body.innerText.includes('公告更新成功')`, '更新成功后弹窗关掉并提示成功');
      const put = page.requests.find((r) => r.method === 'PUT' && new URL(r.url).pathname === '/api/announcements/a1');
      const body = put && JSON.parse(put.postData);
      assert(body && body.title === '新标题-e2e' && body.content === '原来的内容' && body.version === '1.0' && body.type === 'warning',
        `PUT 应带上改过的标题与原来的其他内容，实际 ${put?.postData}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '主题：保存的主题按类名套用当前定义的颜色（旧版存下的颜色不再沿用），在设置页换主题后保存成旧版页面也能读的形状',
    async run({ chrome, app }) {
      // 旧版存的是整个主题对象；这里的颜色是过时的，应以当前定义为准
      const stale = { name: '暗夜模式', className: 'theme-dark', colors: { 'cyber-bg': '#123456', 'cyber-text': '#654321' } };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/user/profile', body: { success: true, data: {} } }],
        initScript: loggedIn(`localStorage.setItem('selectedTheme', ${JSON.stringify(JSON.stringify(stale))});`),
      });
      // 断言用户实际看到的颜色：背景取 body 的计算值，红色取一个 text-cyber-red 元素的计算值。
      // 全局 transition 让颜色在 0.3 秒里渐变，要等到最终值
      const bodyBg = `getComputedStyle(document.body).backgroundColor`;
      const redText = `(() => { const el = document.createElement('span'); el.className = 'text-cyber-red'; document.body.append(el); const c = getComputedStyle(el).color; el.remove(); return c; })()`;
      await page.goto(`${app}${BASE}/settings`);
      await page.waitFor(`document.body.innerText.includes('界面样式')`, '设置页渲染');
      assert(await page.evaluate(`document.documentElement.classList.contains('theme-dark')`), '应套用保存的 theme-dark');
      await page.waitFor(`${bodyBg} === 'rgb(26, 26, 26)'`, '暗夜模式的背景是当前定义的 #1A1A1A');
      // --cyber-red 原来只由 index.css 的 .theme-dark 给出
      await page.waitFor(`${redText} === 'rgb(248, 81, 73)'`, '暗夜模式的红色是 #F85149');

      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes('界面样式')).click()`);
      await page.waitFor(`[...document.querySelectorAll('h3')].some((h) => h.innerText === '复古风格')`, '显示主题列表');
      await page.evaluate(`[...document.querySelectorAll('h3')].find((h) => h.innerText === '复古风格').parentElement.click()`);
      await page.waitFor(`document.documentElement.classList.contains('theme-retro') && !document.documentElement.classList.contains('theme-dark')`, '换成复古风格');
      const saved = await page.evaluate(`JSON.parse(localStorage.getItem('selectedTheme'))`);
      // 旧版页面启动时读 className 与 colors：保存的形状不能变
      assert(saved.className === 'theme-retro' && saved.colors?.['cyber-bg'] === '#2C1810', `保存的主题：${JSON.stringify(saved)}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();

      // 没有保存过主题：极简主义
      const fresh = await chrome.newPage({ blockedUrls, initScript: loggedIn('') });
      await fresh.goto(`${app}${BASE}/music-library`);
      await fresh.waitFor(`document.documentElement.classList.contains('theme-minimal')`, '默认套用极简主义');
      await fresh.waitFor(`${bodyBg} === 'rgb(255, 255, 255)'`, '极简主义的背景是 #FFFFFF');
      await fresh.close();
    },
  },
  {
    name: '设置页：只绑了网易云 UID 也显示“已绑定”（与个人资料页、收藏页同一条规则）；都没绑时提示去绑定',
    async run({ chrome, app }) {
      for (const [binding, bound] of [[{ neteaseUsername: null, neteaseUID: '123' }, true], [{ neteaseUsername: null, neteaseUID: null }, false]]) {
        const page = await chrome.newPage({
          blockedUrls,
          responses: [{ urlPattern: '*/api/user/profile', body: { success: true, data: { ...user, ...binding } } }],
          initScript: loggedIn(),
        });
        await page.goto(`${app}${BASE}/settings`);
        await page.waitFor(`document.body.innerText.includes('网易云音乐')`, '设置页渲染');
        await page.waitFor(`document.body.innerText.includes(${JSON.stringify(bound ? '网易云账号已绑定' : '还未绑定网易云账号')})`,
          bound ? '只绑了 UID：显示已绑定' : '都没绑：提示去绑定');
        assert(!(await page.evaluate(`document.body.innerText.includes(${JSON.stringify(bound ? '还未绑定网易云账号' : '网易云账号已绑定')})`)), '两种提示不应同时出现');
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      }
    },
  },
  {
    name: '个人资料页：用户名、邮箱校验不过时在那一栏下面说明原因（简化视图与完整档案都是），改了那一栏错误就消失',
    async run({ chrome, app }) {
      for (const full of [false, true]) {
        const page = await chrome.newPage({
          blockedUrls,
          responses: [{ urlPattern: '*/api/user/profile', body: { success: true, data: { ...user, neteaseUsername: null, neteaseUID: null } } }],
          initScript: loggedIn(),
        });
        const view = full ? '完整档案' : '简化视图';
        const clickText = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === ${JSON.stringify(text)}).click()`);
        const setValue = (selector, value) => page.evaluate(`(() => {
          const input = document.querySelector(${JSON.stringify(selector)});
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(input, ${JSON.stringify(value)});
          input.dispatchEvent(new Event('input', { bubbles: true }));
        })()`);
        const has = (text) => page.evaluate(`document.body.innerText.includes(${JSON.stringify(text)})`);
        await page.goto(`${app}${BASE}/profile`);
        await page.waitFor(`document.body.innerText.includes('查看完整档案')`, `${view}：资料页渲染`);
        if (full) {
          await clickText('查看完整档案');
          await page.waitFor(`document.body.innerText.includes('基本信息')`, '打开完整档案');
        }
        await clickText(full ? '编辑资料' : '编辑');
        await page.waitFor(`document.querySelector('input[type="email"]')?.value === '${user.email}'`, `${view}：编辑表单按当前资料填好`);
        await setValue('input[placeholder="输入用户名"]', '');
        await setValue('input[type="email"]', 'not-an-email');
        await clickText(full ? '保存更改' : '保存');
        await page.waitFor(`document.body.innerText.includes('用户名不能为空')`, `${view}：用户名一栏说明为空`);
        assert(await has('请输入有效的邮箱地址'), `${view}：邮箱一栏应说明格式不对`);
        await setValue('input[type="email"]', 'ok@example.invalid');
        await page.waitFor(`!document.body.innerText.includes('请输入有效的邮箱地址')`, `${view}：改了邮箱，邮箱的错误消失`);
        assert(await has('用户名不能为空'), `${view}：没改的用户名一栏错误应还在`);
        assert(!page.requests.some((r) => r.method === 'PUT'), `${view}：校验不过不应提交`);
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      }
    },
  },
  {
    name: '个人资料页：没在编辑时网易云两栏显示已保存的绑定；改了一半点取消，回到已保存的值、校验错误一起清掉；只绑了 UID 也显示“已绑定”',
    async run({ chrome, app }) {
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/user/profile', body: { success: true, data: { ...user, email: 'e2e@example.invalid', neteaseUsername: null, neteaseUID: '123' } } }],
        initScript: loggedIn(),
      });
      const clickText = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === ${JSON.stringify(text)}).click()`);
      const uid = `document.querySelector('input[placeholder^="输入您的网易云UID"]')`;
      const nickname = `document.querySelector('input[placeholder^="输入您的网易云用户名"]')`;
      const email = `document.querySelector('input[type="email"]')`;
      const uidError = '绑定网易云账号时UID为必填项';
      await page.goto(`${app}${BASE}/profile`);
      await page.waitFor(`${uid}?.value === '123'`, '简化视图没在编辑时，UID 一栏显示已保存的 123');

      // 填了网易云用户名、清空 UID：保存时校验不过，UID 一栏下面提示必填
      await clickText('编辑');
      await page.waitFor(`${email}?.value === 'e2e@example.invalid'`, '编辑表单按当前资料填好');
      await page.evaluate(`${nickname}.focus()`);
      await page.send('Input.insertText', { text: 'nick' });
      await page.evaluate(`(() => {
        const input = ${uid};
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(input, '');
        input.dispatchEvent(new Event('input', { bubbles: true }));
      })()`);
      await clickText('保存');
      await page.waitFor(`document.body.innerText.includes('${uidError}')`, 'UID 必填的校验提示');
      await clickText('取消');
      await page.waitFor(`!${email}`, '退出编辑');
      const fields = await page.evaluate(`JSON.stringify([${nickname}.value, ${uid}.value])`);
      assert(fields === JSON.stringify(['', '123']), `取消后网易云两栏应回到已保存的 ['', '123']，实际 ${fields}`);
      assert(!(await page.evaluate(`document.body.innerText.includes('${uidError}')`)), '取消编辑后不应还挂着校验错误');

      await clickText('查看完整档案');
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '返回简化版')`, '完整档案渲染');
      assert(await page.evaluate(`${uid}.value === '123' && document.body.innerText.includes('已绑定网易云账号')`), '只绑了 UID 时完整档案应显示 123 与“已绑定网易云账号”');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '个人资料页：保存成功后等取回新资料再退出编辑，退出时显示的就是新值，不闪回改之前的值',
    async run({ chrome, app }) {
      let saved = { ...user, email: 'e2e@example.invalid', neteaseUsername: null, neteaseUID: '123' };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{
          urlPattern: '*/api/user/profile',
          // 保存之后的取回晚 800ms 才到：退出编辑若不等它，这段时间显示的是改之前的资料
          delay: (_url, method) => (method === 'GET' && saved.neteaseUsername ? 800 : 0),
          body: (_url, method) => {
            if (method === 'PUT') saved = { ...saved, neteaseUsername: 'nick' };
            return { success: true, data: saved };
          },
        }],
        initScript: loggedIn(),
      });
      const clickText = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === ${JSON.stringify(text)}).click()`);
      const nickname = `document.querySelector('input[placeholder^="输入您的网易云用户名"]')`;
      const editing = `!!document.querySelector('input[type="email"]')`;
      await page.goto(`${app}${BASE}/profile`);
      await page.waitFor(`document.querySelector('input[placeholder^="输入您的网易云UID"]')?.value === '123'`, '个人资料页按已保存的资料渲染');
      await clickText('编辑');
      await page.waitFor(editing, '进入编辑');
      await page.evaluate(`${nickname}.focus()`);
      await page.send('Input.insertText', { text: 'nick' });

      // 逐帧记下退出编辑后网易云用户名一栏的值
      await page.evaluate(`(() => {
        window.__shown = [];
        const tick = () => {
          if (!(${editing}) && ${nickname}) window.__shown.push(${nickname}.value);
          if (window.__shown.length < 10) requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
      })()`);
      await clickText('保存');
      await page.waitFor(`window.__shown.length >= 10`, '保存后退出编辑');
      const shown = await page.evaluate(`JSON.stringify([...new Set(window.__shown)])`);
      assert(shown === JSON.stringify(['nick']), `退出编辑后网易云用户名一栏应一直是保存的 nick，实际出现过 ${shown}`);
      assert(await page.evaluate(`document.body.innerText.includes('资料更新成功')`), '保存成功的提示');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '注册与改资料的输入框按 users 表的列宽截断（用户名 100、邮箱 255、手机 20、网易云 UID 64），密码按 bcrypt 的 72，不把超长的值交给服务端',
    async run({ chrome, app }) {
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/user/profile', body: { success: true, data: { ...user, email: 'e2e@example.invalid' } } }],
      });
      const typeInto = async (selector, text) => {
        await page.evaluate(`document.querySelector(${JSON.stringify(selector)}).focus()`);
        await page.send('Input.insertText', { text });
        return page.evaluate(`document.querySelector(${JSON.stringify(selector)}).value.length`);
      };
      await page.goto(`${app}${BASE}/register`);
      await page.waitFor(`!!document.querySelector('#usernameReg')`, '注册表单渲染');
      for (const [selector, max] of [['#usernameReg', 100], ['#emailReg', 255], ['#phoneReg', 20], ['#passwordReg', 72]]) {
        const length = await typeInto(selector, 'x'.repeat(max + 10));
        assert(length === max, `${selector} 应截断到 ${max} 个字符，实际 ${length}`);
      }
      await page.close();

      const profile = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/user/profile', body: { success: true, data: { ...user, email: 'e2e@example.invalid' } } }],
        initScript: loggedIn(),
      });
      await profile.goto(`${app}${BASE}/profile`);
      await profile.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '编辑')`, '个人资料页渲染');
      await profile.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '编辑').click()`);
      const uid = 'input[placeholder^="输入您的网易云UID"]';
      await profile.waitFor(`!document.querySelector('${uid}').disabled`, '进入编辑');
      await profile.evaluate(`document.querySelector('${uid}').focus()`);
      await profile.send('Input.insertText', { text: '9'.repeat(70) });
      const length = await profile.evaluate(`document.querySelector('${uid}').value.length`);
      assert(length === 64, `网易云 UID 应截断到 64 个字符，实际 ${length}`);
      assert(page.exceptions.length === 0 && profile.exceptions.length === 0, `页面异常：${[...page.exceptions, ...profile.exceptions].join('\n')}`);
      await profile.close();
    },
  },
  {
    name: '个人资料页的完整档案里点退出：留在应用里（带 /1qfm 前缀）的登录页，不整页跳到站点根下的 /login',
    async run({ chrome, app }) {
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/user/profile', body: { success: true, data: { username: 'e2e', email: 'e2e@example.invalid' } } }],
        initScript: loggedIn(),
      });
      await page.goto(`${app}${BASE}/profile`);
      const clickText = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === ${JSON.stringify(text)}).click()`);
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '查看完整档案')`, '个人资料页渲染');
      await clickText('查看完整档案');
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '退出')`, '完整档案渲染');
      await clickText('退出');
      await page.waitFor(`location.pathname === '${BASE}/login' && document.body.innerText.includes('Login to 1QFM')`, '退出后到应用里的登录页');
      assert(await page.evaluate(`localStorage.getItem('authToken') === null`), '退出后应清除令牌');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '改资料后顶栏的档案卡与保存的登录用户立即是新邮箱（原来顶栏要重新登录才更新）',
    async run({ chrome, app }) {
      let email = user.email;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{
          urlPattern: '*/api/user/profile',
          body: (_url, method) => {
            if (method === 'PUT') {
              email = 'new@example.invalid';
              return { success: true };
            }
            return { success: true, data: { ...user, email } };
          },
        }],
        initScript: loggedIn(),
      });
      await page.goto(`${app}${BASE}/profile`);
      const clickText = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === ${JSON.stringify(text)}).click()`);
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '编辑')`, '个人资料页渲染');
      await clickText('编辑');
      await page.waitFor(`document.querySelector('input[type="email"]')?.value === ${JSON.stringify(user.email)}`, '编辑表单按当前资料填好');
      await page.evaluate(`document.querySelector('input[type="email"]').select()`);
      await page.send('Input.insertText', { text: 'new@example.invalid' });
      await clickText('保存');
      await page.waitFor(`document.body.innerText.includes('资料更新成功')`, '保存成功');
      const put = page.requests.find((r) => r.method === 'PUT' && new URL(r.url).pathname === '/api/user/profile');
      assert(JSON.parse(put.postData).email === 'new@example.invalid', `PUT 的内容：${put.postData}`);
      await page.waitFor(`JSON.parse(localStorage.getItem('currentUser')).email === 'new@example.invalid'`, '保存的登录用户更新');

      // 顶栏的档案卡在鼠标移到 Settings 按钮上时出现
      const point = await page.evaluate(`(() => {
        const rect = [...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Settings').getBoundingClientRect();
        return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
      })()`);
      await page.send('Input.dispatchMouseEvent', { type: 'mouseMoved', ...point });
      await page.waitFor(`[...document.querySelectorAll('h3')].some((h) => h.innerText === 'e2e' && h.parentElement.innerText.includes('new@example.invalid'))`, '档案卡显示新邮箱');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '循环播放时删掉列表里唯一在放的歌：停下，不把刚删的歌再放一遍',
    async run({ chrome, app }) {
      let deleted = false;
      const page = await openPlayingLocalTrack(chrome, app, [LOCAL_LONG], {
        playMode: 'repeat_all',
        responses: [{
          urlPattern: '*/api/playlist*',
          body: (_url, method) => {
            if (method === 'DELETE') deleted = true;
            return method === 'DELETE' ? {} : { playlist: deleted ? [] : [{ ...LOCAL_LONG, position: 0 }] };
          },
        }],
      });
      await page.evaluate(`document.querySelector('button[aria-label="从播放列表移除"]').click()`);
      await page.waitFor(`document.body.innerText.includes('已从播放列表移除')`, '提示已移除');
      await page.waitFor(`!${storedPlayer}.isPlaying`, '停止播放');
      await sleep(1500); // 旧代码在这段时间里重新加载并播放刚删的歌
      assert(await page.evaluate(`!${storedPlayer}.isPlaying`), '不应再播放刚删掉的歌');
      assert(await page.evaluate(`${storedPlayer}.playlist.length === 0`), '播放列表应为空');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '加入房间时取不到房间信息：提示失败、留在加入表单，不提示“加入房间成功”',
    async run({ chrome, app }) {
      const page = await enterRoom(chrome, app, { responses: [{ urlPattern: `*/api/rooms/${ROOM_ID}`, status: 500, body: 'boom' }] });
      await page.waitFor(`document.body.innerText.includes('获取房间信息失败')`, '提示获取房间信息失败');
      const text = await page.evaluate(`document.body.innerText`);
      assert(!text.includes('加入房间成功'), '取不到房间信息时不应提示加入成功');
      assert(await page.evaluate(`!!document.querySelector('input[placeholder="输入 6 位房间号"]')`), '应留在加入房间表单');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '加入房间失败只提示一次：切到曲库再回房间页，不再弹出上次的失败消息',
    async run({ chrome, app }) {
      const page = await enterRoom(chrome, app, { responses: [{ urlPattern: '*/api/rooms/join', status: 404, body: '房间不存在' }] });
      await page.waitFor(`document.body.innerText.includes('房间不存在')`, '提示房间不存在');
      // 从这里起数新出现的提示：第一条可能还没消失，只看回到房间页后有没有再弹
      await page.evaluate(`window.__staleToasts = 0; new MutationObserver((records) => records.forEach((r) => r.addedNodes.forEach((n) => {
        if (n.nodeType === 1 && n.textContent.includes('房间不存在')) window.__staleToasts += 1;
      }))).observe(document.body, { childList: true, subtree: true })`);
      await openLibraryInApp(page);
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Room').click()`);
      await page.waitFor(`!!document.querySelector('input[placeholder="输入 6 位房间号"]')`, '回到加入房间表单');
      await sleep(500);
      const stale = await page.evaluate(`window.__staleToasts`);
      assert(stale === 0, `回到房间页又弹出了上次的失败消息 ${stale} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '另一个标签页换了账号：本页仍按本页登录的令牌发请求，与本页显示的用户和 WebSocket 一致',
    async run({ chrome, app, backendLog }) {
      const page = await openLoggedIn(chrome, app);
      // localStorage 由所有标签页共用：另一个标签页登录别的账号时改写的就是它（同一页里改写不会触发 storage 事件，与别的标签页改写一样）
      await page.evaluate(`localStorage.setItem('authToken', 'other-tab-token')`);
      await page.evaluate(`fetch('/streams/1/playlist.m3u8?probe=after-other-tab', { method: 'HEAD' }).then(() => {})`);
      const probe = backendLog.find((r) => r.method === 'HEAD' && r.query.probe === 'after-other-tab');
      assert(probe?.headers.authorization === 'Bearer e2e-token', `应带本页登录时的令牌，实际 ${probe?.headers.authorization}`);
      await page.close();
    },
  },
  {
    name: '401 跳到带部署前缀的登录页并清除登录态',
    async run({ chrome, app }) {
      const page = await openLoggedIn(chrome, app);
      await page.evaluate(`void fetch('/streams/whatever?status=401')`); // 跳转登录页时这次请求不会结束
      await page.waitFor(`location.pathname === '${BASE}/login' && localStorage.getItem('authToken') === null`, '跳到登录页');
      await page.waitFor(`document.body.innerText.includes('Login to 1QFM')`, '登录表单渲染');
      await page.close();
    },
  },
  {
    name: '401 要跳登录页时不把响应交还给调用方（调用方不必自己处理 401）；已经在登录页时照常返回',
    async run({ chrome, app }) {
      // pending 时顺带看登录态清了没有：清了说明 401 已经到了，只是没交还给调用方
      const race = (init = '{}') => `Promise.race([
        fetch('/streams/whatever?status=401', ${init}).then((r) => 'returned ' + r.status, (e) => 'rejected ' + e.name),
        new Promise((resolve) => setTimeout(() => resolve('pending, token ' + (localStorage.getItem('authToken') ? 'kept' : 'cleared')), 500)),
      ])`;
      // 登录页晚 1.5 秒才返回：这期间旧页面还在，看得到这次请求有没有交还给调用方
      const raceOnLibrary = async (init) => {
        const page = await chrome.newPage({
          blockedUrls,
          responses: [{ urlPattern: `*${BASE}/login`, delay: 1500, body: '' }],
          initScript: loggedIn(),
        });
        await page.goto(`${app}${BASE}/music-library`);
        await page.waitFor(`!!document.querySelector('button[aria-label="播放"]')`, '曲库页渲染');
        const outcome = await page.evaluate(race(init));
        // 等推迟的登录页返回、页面跳过去再关：否则替身的定时器会向已关闭的页面应答
        await page.waitFor(`location.pathname === '${BASE}/login'`, '跳到登录页');
        await page.close();
        return outcome;
      };
      const outcome = await raceOnLibrary();
      assert(outcome === 'pending, token cleared', `要跳登录页时 401 不应交还给调用方，实际 ${outcome}`);
      // 调用方中止请求时照常结束（探测流地址的 HEAD 带超时）
      const aborted = await raceOnLibrary('{ signal: AbortSignal.timeout(200) }');
      assert(aborted === 'rejected TimeoutError', `中止的请求应以中止原因结束，实际 ${aborted}`);

      const loginPage = await chrome.newPage({ blockedUrls });
      await loginPage.goto(`${app}${BASE}/login`);
      await loginPage.waitFor(`document.body.innerText.includes('Login to 1QFM')`, '登录表单渲染');
      const onLogin = await loginPage.evaluate(race());
      assert(onLogin === 'returned 401', `已经在登录页时不跳转，401 应照常返回，实际 ${onLogin}`);
      await loginPage.close();
    },
  },
  {
    name: '组件发出的接口请求都由拦截器带上令牌：组件不再自己写 Authorization 头',
    async run({ chrome, app, wsMessages }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      await page.waitFor(`document.body.innerText.includes('e2e-room')`, '房间信息渲染');
      // 再走几个各自发请求的页面（接口没有替身，请求被拦下，但已经发出、记下了请求头）
      for (const route of ['music-library', 'albums', 'album/1', 'profile', 'settings', 'collections']) {
        await page.evaluate(`history.pushState(null, '', '${BASE}/${route}'); dispatchEvent(new PopStateEvent('popstate'))`);
        await sleep(400);
      }
      const auth = (r) => Object.entries(r.headers ?? {}).find(([name]) => name.toLowerCase() === 'authorization')?.[1];
      // 跨源的后端请求先发 CORS 预检，预检按规范不带令牌
      const api = page.requests.filter((r) => r.method !== 'OPTIONS' && new URL(r.url).pathname.startsWith('/api/'));
      const paths = new Set(api.map((r) => `${r.method} ${new URL(r.url).pathname}`));
      for (const want of ['POST /api/rooms/join', `GET /api/rooms/${ROOM_ID}`, `GET /api/rooms/${ROOM_ID}/playlist`, 'POST /api/rooms/mode',
        'GET /api/tracks', 'GET /api/albums', 'GET /api/albums/1', 'GET /api/user/profile']) {
        assert(paths.has(want), `应发出 ${want}，实际：${[...paths].join(', ')}`);
      }
      const missing = api.filter((r) => auth(r) !== 'Bearer e2e-token').map((r) => `${r.method} ${r.url}`);
      assert(missing.length === 0, `这些请求没带令牌：${missing.join(', ')}`);
      await page.close();
    },
  },
  {
    name: '房间模式：房主的歌结束后切到房间歌单的下一首，只切一次',
    async run({ chrome, app, backendLog }) {
      // 播放途中才收到房间歌单，与重新加入一个我仍在听歌模式的房间时 RoomContext 派发的更新同一路径
      const since = backendLog.length;
      const page = await openPlayingLocalTrack(chrome, app, [LOCAL_SHORT]);
      assert(await page.evaluate(`document.querySelector('button[aria-label="下一首"]').disabled`), '个人列表只有一首时下一首应不可用');
      await dispatchRoomUpdate(page, { playlist: ROOM_PLAYLIST, isOwner: true, isListenMode: true, canControl: true });
      await page.waitFor(`!document.querySelector('button[aria-label="下一首"]').disabled`, '房主在听歌模式下可以切歌');

      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s.isPlaying && s.currentTrack?.title === 'room-netease' && Math.round(s.duration) === 30; })()`,
        '歌曲结束后切到房间歌单的下一首',
      ).catch(async (error) => {
        const s = await page.evaluate(storedPlayer);
        throw new Error(`${error.message}\n实际：${JSON.stringify({ title: s.currentTrack?.title, isPlaying: s.isPlaying, duration: s.duration })}`);
      });
      await sleep(1000);
      const changes = await page.evaluate('window.__songChanges');
      assert(JSON.stringify(changes) === '["2"]', `应只派发一次切歌事件（songId 2），实际：${JSON.stringify(changes)}`);
      const heads = backendLog.slice(since).filter((r) => r.method === 'HEAD' && r.path === '/streams/netease/2/playlist.m3u8');
      assert(heads.length === 1, `下一首只应发起一次播放（HEAD 一次），实际 ${heads.length} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间模式：上一首、下一首按来源与 ID 找当前歌，本地歌 3 不当作排在前面的同号网易云歌曲 3',
    async run({ chrome, app }) {
      // 歌单：网易云歌曲 3、本地歌 3、网易云歌曲 2；正在放本地歌 3（第 2 首）。都是 20 秒以上的歌，点按钮期间不会放完自动切歌
      const roomPlaylist = [
        { songId: 'netease_3', name: 'netease-three', artist: 'e2e', cover: '', duration: 20, position: 0 },
        { songId: 'local_3', name: LOCAL_LONG.title, artist: 'e2e', cover: '', duration: 20, position: 1 },
        { ...ROOM_PLAYLIST[1], position: 2 },
      ];
      const page = await openPlayingLocalTrack(chrome, app, [LOCAL_LONG]);
      await dispatchRoomUpdate(page, { playlist: roomPlaylist, isOwner: true, isListenMode: true, canControl: true });
      const step = async (label, title) => {
        await page.waitFor(`!document.querySelector('button[aria-label="${label}"]').disabled`, `${label}可用`);
        await page.evaluate(`document.querySelector('button[aria-label="${label}"]').click()`);
        await page.waitFor(`${storedPlayer}.currentTrack?.title === '${title}'`, `点${label}后放 ${title}`).catch(async (error) => {
          throw new Error(`${error.message}\n实际：${(await page.evaluate(storedPlayer)).currentTrack?.title}`);
        });
      };
      await step('上一首', 'netease-three');
      await step('下一首', LOCAL_LONG.title);
      await step('下一首', 'room-netease');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间模式：有切歌权限的成员的歌结束后不自己切歌，等房主的切歌消息',
    async run({ chrome, app }) {
      // 个人列表里本地歌 1 后面还有一首：按个人列表的规则会去"切下一首"，而听歌模式下切的是房间的歌
      const page = await openPlayingLocalTrack(chrome, app, [LOCAL_SHORT, LOCAL_LONG]);
      await dispatchRoomUpdate(page, { playlist: ROOM_PLAYLIST, isOwner: false, isListenMode: true, canControl: true });
      await page.waitFor(`!document.querySelector('button[aria-label="下一首"]').disabled`, '有切歌权限的成员在听歌模式下可以切歌');
      // 重新加入仍在听歌模式的房间时，面板与从房间页进入时一样不显示个人列表
      const rows = await page.evaluate(`document.querySelectorAll('[data-playlist-item]').length`);
      assert(rows === 0, `听歌模式下面板不应显示个人列表，实际 ${rows} 行`);
      // 本地歌 1 只有 3 秒；房主那边同时放完，会由房主切歌
      await sleep(5000);
      const changes = await page.evaluate('window.__songChanges');
      assert(JSON.stringify(changes) === '[]', `成员不应自己切歌（房主与他各切一次，房间跳过一首），实际派发：${JSON.stringify(changes)}`);
      const title = await page.evaluate(`${storedPlayer}.currentTrack?.title`);
      assert(title === 'room-local', `当前歌应仍是本地歌 1，实际：${title}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间模式：房间消失后退出听歌模式，暂停并按个人播放列表切歌',
    async run({ chrome, app, backendLog }) {
      const since = backendLog.length;
      const page = await openPlayingLocalTrack(chrome, app, [LOCAL_LONG, LOCAL_SHORT]);
      await dispatchRoomUpdate(page, { playlist: ROOM_PLAYLIST, isOwner: true, isListenMode: true, canControl: true });
      // 听歌模式下只有歌单或权限变化：仍在听歌模式，不打断播放；失去切歌权限后下一首不可用
      await dispatchRoomUpdate(page, { playlist: ROOM_PLAYLIST.slice(0, 1), isOwner: false, isListenMode: true, canControl: false });
      await page.waitFor(`document.querySelector('button[aria-label="下一首"]').disabled`, '没有切歌权限时下一首不可用');
      assert(await page.evaluate(`${storedPlayer}.isPlaying`), '歌单更新不应打断播放');

      // 不在房间：RoomContext 派发空歌单与 isListenMode=false（在其他页面时离开了房间）。
      // 20 秒的歌离放完还早，暂停只能来自退出听歌模式
      await dispatchRoomUpdate(page, { playlist: [], isOwner: false, isListenMode: false, canControl: false });
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return !s.isPlaying && s.currentTrack?.title === 'personal-long' && s.playlist.length === 2; })()`,
        '暂停并恢复个人播放状态',
      );

      // 下一首按个人列表走（仍在听歌模式时，没有切歌权限会什么都不做）
      await page.evaluate(`document.querySelector('button[aria-label="下一首"]').click()`);
      await page.waitFor(`${storedPlayer}.isPlaying && ${storedPlayer}.currentTrack?.title === 'room-local'`, '切到个人列表的下一首');
      const changes = await page.evaluate('window.__songChanges');
      assert(changes.length === 0, `不应派发房间切歌事件，实际：${JSON.stringify(changes)}`);
      const roomHeads = backendLog.slice(since).filter((r) => r.path === '/streams/netease/2/playlist.m3u8');
      assert(roomHeads.length === 0, `不应请求房间歌单里的歌，实际 ${roomHeads.length} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间模式：房主按事件与每 5 秒上报一次，不随每次 timeupdate 上报',
    async run({ chrome, app, wsMessages }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      await page.evaluate(`[...document.querySelectorAll('[draggable]')].find((el) => el.innerText.includes('room-netease')).click()`);
      await page.waitFor(`${storedPlayer}?.isPlaying && ${storedPlayer}.currentTrack?.title === 'room-netease'`, '房主开始播放房间歌曲');
      const start = wsMessages.length;
      await sleep(6000);
      const reports = sentOfType(wsMessages.slice(start), 'master_report');
      // 6 秒的持续播放里没有播放、暂停、拖动、切歌事件，只该有一次 5 秒兜底上报
      assert(reports.length >= 1 && reports.length <= 2, `6 秒内上报 ${reports.length} 次 master_report：${JSON.stringify(reports.map((r) => r.data.position))}`);
      const last = reports.at(-1).data;
      assert(last.songId === '2' && last.isPlaying && last.position > 3 && Math.round(last.duration / 1000) === 30, `上报内容：${JSON.stringify(last)}`);

      // 暂停事件触发立即上报，内容为已暂停
      const beforePause = wsMessages.length;
      await page.evaluate(`document.querySelector('button[aria-label="暂停"]').click()`);
      await until(() => sentOfType(wsMessages.slice(beforePause), 'master_report').length > 0, '暂停后上报');
      const paused = sentOfType(wsMessages.slice(beforePause), 'master_report')[0].data;
      assert(!paused.isPlaying, `暂停后的第一条上报仍是播放中：${JSON.stringify(paused)}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '歌词页：只请求一次歌词；从别处打开的其他歌不跳走，正在播放的歌换了才跟着换（跨过本地歌）',
    async run({ chrome, app }) {
      const neteaseTrack = (id, title, position) => ({ id, neteaseId: id, title, artist: 'e2e', source: 'netease', coverArtPath: `http://cover.invalid/${id}.jpg`, position });
      // 中间夹一首本地歌：它没有歌词，歌词页停在原处，下一首网易云歌曲照样跟上
      const playlist = [neteaseTrack(2, 'netease-2', 0), { ...LOCAL_LONG, position: 1 }, neteaseTrack(4, 'netease-4', 2)];
      const saved = { currentTrack: playlist[0], isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist };
      const lyric = (text) => ({ code: 200, lrc: { version: 1, lyric: `[00:00.00]${text}` } });
      const page = await chrome.newPage({
        blockedUrls,
        responses: [2, 4, 5].map((id) => ({ urlPattern: `*/api/netease/lyric/new?id=${id}`, body: lyric(`歌词-${id}`) })),
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      // 只数 GET：带 Authorization 的跨源请求另有一次 OPTIONS 预检
      const lyricRequests = (id) => page.requests.filter((r) => r.method === 'GET' && r.url.endsWith(`/api/netease/lyric/new?id=${id}`)).length;
      const lyricLog = () => JSON.stringify(page.requests.filter((r) => r.url.includes('/lyric/new')).map((r) => `${r.method} ${r.type} ${r.url.slice(-8)}`));

      // 像 Bot 回复里的“查看歌词”一样打开另一首歌（播放器里是歌曲 2）：停在歌曲 5，标题不取播放器里的歌
      await page.goto(`${app}${BASE}/lyric/5`);
      await page.waitFor(`document.body.innerText.includes('歌词-5')`, '歌曲 5 的歌词渲染');
      await sleep(1000);
      const shown = await page.evaluate(`({ path: location.pathname, title: document.body.innerText.includes('歌曲 5'), playerCover: [...document.querySelectorAll('img')].some((img) => img.src.endsWith('/2.jpg') && !img.closest('.fixed')) })`); // .fixed 是底部播放器条
      assert(shown.path === `${BASE}/lyric/5`, `歌词页跳到了正在播放的歌：${shown.path}`);
      assert(shown.title, '标题应为“歌曲 5”（不是播放器里的歌）');
      assert(!shown.playerCover, '歌词页显示了播放器里那首歌的封面');
      assert(lyricRequests(5) === 1, `歌曲 5 的歌词请求了 ${lyricRequests(5)} 次：${lyricLog()}`);

      // 打开正在播放的歌的歌词页，点下一首：歌词页跟着换到歌曲 4
      await page.goto(`${app}${BASE}/lyric/2`);
      await page.waitFor(`document.body.innerText.includes('歌词-2') && !!document.querySelector('button[aria-label="下一首"]:not([disabled])')`, '歌曲 2 的歌词与下一首按钮');
      await page.evaluate(`document.querySelector('button[aria-label="下一首"]').click()`);
      await page.waitFor(`${storedPlayer}?.currentTrack?.title === '${LOCAL_LONG.title}'`, '切到本地歌');
      await sleep(500);
      assert(await page.evaluate(`location.pathname`) === `${BASE}/lyric/2`, '切到本地歌时歌词页不应跳走');
      await page.evaluate(`document.querySelector('button[aria-label="下一首"]').click()`);
      await page.waitFor(`location.pathname === '${BASE}/lyric/4' && document.body.innerText.includes('歌词-4')`, '跟着换到歌曲 4 的歌词');
      assert(lyricRequests(2) === 1 && lyricRequests(4) === 1, `歌词请求次数：歌曲 2 ${lyricRequests(2)} 次，歌曲 4 ${lyricRequests(4)} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '网易云歌曲的详情：拉取歌单后一次批量请求补全歌手与封面',
    async run({ chrome, app }) {
      // 后端的歌单接口不给网易云歌曲的封面，前端按 ID 查详情补全
      const playlist = Array.from({ length: 30 }, (_, i) => ({ neteaseId: 300 + i, title: `stored-${300 + i}`, artist: '', album: '', position: i }));
      const detail = (id) => ({ id: Number(id), name: `详情-${id}`, ar: [{ name: `歌手-${id}` }], al: { name: `专辑-${id}`, picUrl: `http://cover.invalid/${id}.jpg` } });
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/playlist', body: { playlist } },
          { urlPattern: '*/api/netease/song/detail?ids=*', body: (url) => ({ success: true, data: detail(url.searchParams.get('ids').split(',')[0]) }) },
          { urlPattern: '*/api/netease/song/details?ids=*', body: (url) => ({ success: true, data: url.searchParams.get('ids').split(',').map(detail) }) },
        ],
        // 当前歌曲的 ID 不是数字（房间听众按房主上报的 "undefined" 构造过这样的歌）：不能混进批量请求，
        // 后端对整批里任何一个非法 ID 都回 400
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify({
          currentTrack: { id: 'undefined', source: 'netease', title: 'broken', position: 0 },
          isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [],
        }))});`),
      });
      const detailRequests = () => page.requests.filter((r) => r.method === 'GET' && /\/api\/netease\/song\/details?\?/.test(r.url)).map((r) => new URL(r.url));
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`!!document.querySelector('button[aria-label="播放列表"]')`, '播放列表按钮出现');
      await page.evaluate(`document.querySelector('button[aria-label="播放列表"]').click()`);
      await page.waitFor(`document.body.innerText.includes('歌手-329') && !!document.querySelector('img[src="http://cover.invalid/329.jpg"]')`, '歌单补全了歌手与封面');
      await sleep(1500);
      // 原先逐首请求 /song/detail，30 首歌 30 次（串行）
      const onLoad = detailRequests();
      const batch = onLoad.length === 1 && onLoad[0].pathname.endsWith('/song/details') ? onLoad[0].searchParams.get('ids').split(',') : [];
      assert(batch.length === 30 && batch.every((id) => /^\d+$/.test(id)), `拉取歌单后的详情请求：${onLoad.map((url) => url.pathname + url.search).join(' ')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '歌词页：用滚轮手动滚动后 2 秒内不被自动滚动拉回，之后恢复跟随',
    async run({ chrome, app }) {
      const track = { id: 2, neteaseId: 2, title: 'room-netease', artist: 'e2e', source: 'netease', position: 0 };
      const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [track] };
      // 每 0.5 秒一行，测量期间当前行一直在变：自动滚动若没被暂停，就会把手动滚开的位置拉回去
      const lines = Array.from({ length: 60 }, (_, i) => `[00:${String(Math.floor(i / 2)).padStart(2, '0')}.${i % 2 ? '50' : '00'}]第${i}行`);
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/netease/lyric/new?id=2', body: { code: 200, lrc: { version: 1, lyric: lines.join('\n') } } }],
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
      await page.goto(`${app}${BASE}/lyric/2`);
      await page.waitFor(`document.body.innerText.includes('第59行') && ${storedPlayer}?.duration > 29`, '歌词渲染、音源就绪');
      await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
      const container = `document.querySelector('[aria-current="true"]')?.closest('.overflow-y-auto')`;
      await page.waitFor(`${container}?.scrollTop > 0`, '播放后自动滚动到当前行');
      // 滚轮事件要落在歌词容器上：先让容器整个出现在窗口里
      const point = await page.evaluate(`(() => {
        const el = ${container};
        el.scrollIntoView({ block: 'center' });
        const r = el.getBoundingClientRect();
        return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
      })()`);
      await page.send('Input.dispatchMouseEvent', { type: 'mouseWheel', ...point, deltaX: 0, deltaY: 1500 });
      await sleep(300);
      const scrolled = await page.evaluate(`${container}.scrollTop`);
      await sleep(1200);
      const held = await page.evaluate(`${container}.scrollTop`);
      assert(Math.abs(held - scrolled) < 5, `手动滚动后 1.2 秒内被拉回：${scrolled} → ${held}`);
      // 2 秒后恢复跟随：下一次换行把当前行滚回容器中间
      await page.waitFor(`Math.abs(${container}.scrollTop - ${scrolled}) > 200`, '2 秒后恢复自动跟随', 5000);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '播放时只有进度条随进度渲染：曲库页 30 首歌',
    async run({ chrome, app }) {
      const library = Array.from({ length: 30 }, (_, i) => ({ id: 100 + i, title: `library-${i}`, artist: 'e2e' }));
      const track = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 2, duration: 0, playMode: 'sequential', playlist: [track] };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/tracks?*', body: library }],
        initScript: countRenders + loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`document.body.innerText.includes('library-29') && ${storedPlayer}?.duration > 19`, '曲库渲染、恢复的音源就绪');
      await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
      await page.waitFor(`${storedPlayer}?.isPlaying`, '开始播放');
      await sleep(500);
      const sample = `({ ...window.__renders, t: performance.now(), position: Number(document.querySelector('[role="slider"]').getAttribute('aria-valuenow')) })`;
      const before = await page.evaluate(sample);
      await sleep(3000);
      const after = await page.evaluate(sample);
      assert(after.position - before.position >= 2, `测量期间进度没有前进：${before.position} → ${after.position}`);
      const seconds = (after.t - before.t) / 1000;
      const perSecond = (k) => Math.round((after[k] - before[k]) / seconds);
      // 进度放在 PlayerContext 的 state 里时，每秒 14 次提交、3600 多次组件渲染（整页随每次 timeupdate 重渲染）；
      // 现在每次进度变化只渲染两个进度条与两处时间
      const perCommit = (after.components - before.components) / Math.max(1, after.commits - before.commits);
      assert(perCommit <= 4, `播放时每次提交渲染 ${perCommit.toFixed(1)} 个组件（每秒 ${perSecond('commits')} 次提交），进度条以外的组件在随进度重渲染`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库页 300 首歌时暂停：只有当前那张卡片重渲染，其余卡片不动',
    async run({ chrome, app }) {
      const library = Array.from({ length: 300 }, (_, i) => ({ id: 100 + i, title: `library-${i}`, artist: 'e2e' }));
      const track = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 2, duration: 0, playMode: 'sequential', playlist: [track] };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/tracks?*', body: library }],
        initScript: countRenders + loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`document.body.innerText.includes('library-299') && ${storedPlayer}?.duration > 19`, '曲库渲染、恢复的音源就绪');
      await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
      await page.waitFor(`${storedPlayer}?.isPlaying`, '开始播放');
      await sleep(500);
      const before = await page.evaluate(`window.__renders.components`);
      await page.evaluate(`document.querySelector('button[aria-label="暂停"]').click()`);
      await page.waitFor(`!${storedPlayer}?.isPlaying`, '暂停');
      await sleep(300);
      const rendered = (await page.evaluate(`window.__renders.components`)) - before;
      // 卡片写在曲库页的 map 里时，暂停一次渲染 4870 个组件（每张卡片约 16 个）；现在约 70 个：播放器、曲库页本身与当前那张卡片
      assert(rendered < 150, `暂停一次渲染了 ${rendered} 个组件，曲库的卡片在随播放状态重渲染`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '收藏页打开 300 首的歌单时暂停：歌单里的行不随播放状态重渲染',
    async run({ chrome, app }) {
      const songs = Array.from({ length: 300 }, (_, i) => ({ id: 1000 + i, name: `fav-${i}`, ar: [{ id: 1, name: 'e2e' }], al: { id: 1, name: 'e2e', picUrl: '' }, dt: 30000, alia: [] }));
      const summary = { id: 78, name: '大歌单-e2e', coverImgUrl: '', playCount: 0, description: '', trackCount: songs.length, updateTime: 0 };
      const track = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 2, duration: 0, playMode: 'sequential', playlist: [track] };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/user/profile*', body: { success: true, data: { ...user, neteaseUID: '123' } } },
          { urlPattern: '*/api/netease/user/playlist*', body: { success: true, data: { playlist: [summary] } } },
          { urlPattern: '*/api/netease/playlist/detail*', body: { success: true, data: { playlist: { ...summary, createTime: 0, creator: { nickname: 'e2e' }, tracks: songs } } } },
          { urlPattern: '*/api/netease/song/details*', body: { data: [] } },
          { urlPattern: '*/api/playlist*', body: { playlist: [] } },
        ],
        initScript: countRenders + loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/collections`);
      const card = `[...document.querySelectorAll('div.cursor-pointer')].find((el) => el.innerText.includes('大歌单-e2e'))`;
      await page.waitFor(`!!${card}`, '显示收藏的歌单');
      await page.evaluate(`${card}.click()`);
      await page.waitFor(`document.body.innerText.includes('fav-299') && ${storedPlayer}?.duration > 19`, '300 首都列出、恢复的音源就绪');
      await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
      await page.waitFor(`${storedPlayer}?.isPlaying`, '开始播放');
      await sleep(500);
      const before = await page.evaluate(`window.__renders.components`);
      await page.evaluate(`document.querySelector('button[aria-label="暂停"]').click()`);
      await page.waitFor(`!${storedPlayer}?.isPlaying`, '暂停');
      await sleep(300);
      const rendered = (await page.evaluate(`window.__renders.components`)) - before;
      // 行写在收藏页的 map 里时，暂停一次渲染 3682 个组件（每行约 12 个）；现在约 80 个
      assert(rendered < 150, `暂停一次渲染了 ${rendered} 个组件，歌单里的行在随播放状态重渲染`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '歌词页按播放器的进度高亮；进度至多每秒保存一次，暂停后跳转立即保存',
    async run({ chrome, app }) {
      const track = { id: 2, neteaseId: 2, title: 'room-netease', artist: 'e2e', source: 'netease', position: 0 };
      const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 1, duration: 0, playMode: 'sequential', playlist: [track] };
      const lyric = { code: 200, lrc: { version: 1, lyric: ['[00:00.00]第一行', '[00:02.00]第二行', '[00:04.00]第三行', '[00:30.00]末行'].join('\n') } };
      // 统计 playerState 的读写次数
      const countStorage = `window.__counts = { get: 0, set: 0 };
        const { getItem, setItem } = Storage.prototype;
        Storage.prototype.getItem = function (key) { if (key === 'playerState') window.__counts.get++; return getItem.call(this, key); };
        Storage.prototype.setItem = function (key, value) { if (key === 'playerState') window.__counts.set++; return setItem.call(this, key, value); };`;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/netease/lyric/new?id=2', body: lyric }],
        initScript: countStorage + loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/lyric/2`);
      await page.waitFor(`document.body.innerText.includes('第二行') && !!document.querySelector('button[aria-label="播放"]')`, '歌词与播放按钮渲染');
      // 恢复路径跳到第 1 秒触发 timeupdate，时长随之写回
      await page.waitFor(`${storedPlayer}?.duration > 29`, '恢复的音源加载出元数据');
      await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
      await page.waitFor(`document.querySelector('[aria-current="true"]')?.innerText.includes('第一行')`, '开始播放后高亮第一行');
      // 从第二行量到第三行：起播时的时长变化、恢复跳转各保存一次，不计入稳定播放
      await page.waitFor(`document.querySelector('[aria-current="true"]')?.innerText.includes('第二行')`, '播到第 2 秒高亮第二行');
      const sample = '({ ...window.__counts, t: performance.now() })';
      const before = await page.evaluate(sample);
      await page.waitFor(`document.querySelector('[aria-current="true"]')?.innerText.includes('第三行')`, '播到第 4 秒高亮第三行', 10000);
      const after = await page.evaluate(sample);
      const [reads, writes] = ['get', 'set'].map((k) => after[k] - before[k]);
      const seconds = (after.t - before.t) / 1000;
      assert(reads === 0, `播放期间读取了 ${reads} 次 playerState（应为 0：进度来自播放器）`);
      // 原先每次 timeupdate 都保存整个播放器状态（含整张歌单）
      assert(writes <= Math.ceil(seconds) + 1, `播放 ${seconds.toFixed(1)} 秒写入 ${writes} 次 playerState（进度至多每秒保存一次）`);

      // 暂停后没有每秒一次的保存：点歌词跳回第 2 秒，高亮与保存的进度都要立即跟上
      await page.evaluate(`document.querySelector('button[aria-label="暂停"]').click()`);
      await page.waitFor(`${storedPlayer}?.isPlaying === false`, '暂停');
      await page.evaluate(`[...document.querySelectorAll('div')].filter((el) => el.innerText.trim() === '第二行').pop().click()`);
      await page.waitFor(`document.querySelector('[aria-current="true"]')?.innerText.includes('第二行')`, '跳转后高亮第二行');
      await page.waitFor(`Math.abs(${storedPlayer}.currentTime - 2) < 0.1`, '跳转后的进度已保存');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '进度条：移动端点按跳到对应位置，键盘 ← 跳回 5 秒',
    async run({ chrome, app }) {
      const page = await openResumedPlayer(chrome, app);
      await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 1, mobile: true });
      // 移动端与桌面端各有一个进度条，当前宽度下只有一个可见；两者曾共用一个 ref，移动端量到的是隐藏的桌面端进度条（宽 0）
      const point = await page.evaluate(`(() => {
        const bar = [...document.querySelectorAll('[role="slider"]')].find((el) => el.offsetWidth > 0);
        const rect = bar.getBoundingClientRect();
        return { x: rect.left + rect.width * 0.75, y: rect.top + rect.height / 2 };
      })()`);
      for (const type of ['mousePressed', 'mouseReleased']) {
        await page.send('Input.dispatchMouseEvent', { type, ...point, button: 'left', clickCount: 1 });
      }
      await page.waitFor(`Math.abs(${storedPlayer}.currentTime / ${storedPlayer}.duration - 0.75) < 0.05`, '跳到四分之三处并保存');
      await page.evaluate(`[...document.querySelectorAll('[role="slider"]')].find((el) => el.offsetWidth > 0).focus()`);
      const target = await page.evaluate(`${storedPlayer}.currentTime - 5`);
      await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowLeft', code: 'ArrowLeft', windowsVirtualKeyCode: 37 });
      await page.waitFor(`Math.abs(${storedPlayer}.currentTime - ${target}) < 0.3`, '← 跳回 5 秒并保存');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '专辑页的简介：新后端的字符串照常显示，旧后端的 {String, Valid} 取出文字，没有简介显示“暂无简介”，都不显示 [object Object]',
    async run({ chrome, app }) {
      for (const [description, want] of [
        ['一张专辑的简介', '一张专辑的简介'],
        [{ String: '旧后端的简介', Valid: true }, '旧后端的简介'],
        [{ String: '', Valid: false }, '暂无简介'],
        [null, '暂无简介'],
      ]) {
        const page = await chrome.newPage({
          blockedUrls,
          responses: [
            { urlPattern: '*/api/albums/7', body: { id: 7, userId: 1, artist: 'e2e', name: 'e2e-album', coverPath: '', genre: '', description } },
            { urlPattern: '*/api/albums/7/tracks', body: [] },
          ],
          initScript: loggedIn(),
        });
        await page.goto(`${app}${BASE}/album/7`);
        await page.waitFor(`document.body.innerText.includes('e2e-album')`, '专辑页渲染');
        const text = await page.evaluate('document.body.innerText');
        assert(text.includes(want) && !text.includes('[object Object]'), `简介 ${JSON.stringify(description)} 应显示“${want}”`);
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      }
    },
  },
  {
    name: '专辑页把歌移出专辑：按钮、确认框、提示都说“移出专辑”，并说明歌仍在曲库里（原来都写“删除歌曲”，实际只删专辑里的这一项）',
    async run({ chrome, app }) {
      const albumTrack = { id: 3, userId: 1, title: 'album-track', artist: 'e2e', album: 'e2e-album', coverArtPath: '', hlsPlaylistPath: '', duration: 20, source: 'album' };
      let removed = false;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/albums/7', body: { id: 7, userId: 1, artist: 'e2e', name: 'e2e-album', coverPath: '', genre: '' } },
          { urlPattern: '*/api/albums/7/tracks/3', body: (_url, method) => { removed = method === 'DELETE' || removed; return { message: 'Track removed from album successfully' }; } },
          { urlPattern: '*/api/albums/7/tracks', body: () => (removed ? [] : [albumTrack]) },
        ],
        initScript: loggedIn(),
      });
      await page.goto(`${app}${BASE}/album/7`);
      const remove = `document.querySelector('button[title="移出专辑"]')`;
      await page.waitFor(`!!${remove}`, '专辑里的歌带“移出专辑”按钮');
      assert(!(await page.evaluate(`!!document.querySelector('button[title="删除歌曲"]')`)), '不应再有“删除歌曲”按钮');
      await page.evaluate(`${remove}.click()`);
      await page.waitFor(`document.body.innerText.includes('把《album-track》移出专辑？歌曲仍留在曲库里')`, '确认框说明是移出专辑、歌仍在曲库里');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '移出').click()`);
      await page.waitFor(`document.body.innerText.includes('已移出专辑')`, '提示已移出专辑');
      assert(page.requests.some((r) => r.method === 'DELETE' && new URL(r.url).pathname === '/api/albums/7/tracks/3'), '应发出 DELETE /api/albums/7/tracks/3');
      assert(!(await page.evaluate(`document.body.innerText.includes('歌曲已删除')`)), '不应提示“歌曲已删除”');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '专辑页的歌按曲目 ID 播放，不用后端存的 hlsPlaylistPath',
    async run({ chrome, app, backendLog }) {
      // 后端专辑接口的 hlsPlaylistPath 取自数据库：按文件名拼的 /static/streams/<文件名>/，而流按曲目 ID 存放
      const albumTrack = { id: 3, userId: 1, title: 'album-track', artist: 'e2e', album: 'e2e-album', coverArtPath: '', hlsPlaylistPath: '/static/streams/e2e_album_track/playlist.m3u8', duration: 20, source: 'album' };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/albums/7', body: { id: 7, userId: 1, artist: 'e2e', name: 'e2e-album', coverPath: '', genre: '' } },
          { urlPattern: '*/api/albums/7/tracks', body: [albumTrack] },
        ],
        initScript: loggedIn(),
      });
      const since = backendLog.length;
      await page.goto(`${app}${BASE}/album/7`);
      const row = `[...document.querySelectorAll('.cursor-pointer')].find((el) => el.innerText.includes('album-track'))`;
      await page.waitFor(`!!${row}`, '专辑里的歌渲染');
      await page.evaluate(`${row}.click()`);
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s?.isPlaying && s.currentTrack?.title === 'album-track' && Math.round(s.duration) === 20; })()`,
        '播放本地歌 3（20 秒）',
      );
      const staticRequests = page.requests.filter((r) => r.url.includes('/static/'));
      assert(staticRequests.length === 0, `不应请求数据库里存的路径：${staticRequests.map((r) => r.url).join(', ')}`);
      assert(backendLog.slice(since).some((r) => r.method === 'HEAD' && r.path === '/streams/3/playlist.m3u8'), '应探测 /streams/3/playlist.m3u8');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间页只渲染当前宽度的布局：桌面端与移动端各只取一次聊天记录，一条聊天消息只显示一次；窗口变窄后换成移动端的标签页',
    async run({ chrome, app, wsSend, openSockets }) {
      const isRoom = (path) => path.startsWith(`/ws/room/${ROOM_ID}`);
      const historyFetches = (page) => page.requests.filter((r) => r.url.includes(`/api/rooms/${ROOM_ID}/messages`)).length;
      // textContent 连 CSS 藏起来的元素也算：原来移动端那棵也挂着，消息在两份 RoomChat 里各有一份
      const shown = (text) => `document.body.textContent.split('${text}').length - 1`;
      // 移动端的标签页里有一个只写着“聊天”的按钮，桌面端没有（桌面端的“聊天”是标题，按钮是“聊天模式”）
      const mobileTabs = `[...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '聊天')`;
      for (const [width, mobile] of [[1280, false], [390, true]]) {
        const page = await chrome.newPage({ blockedUrls, responses: roomResponses(), initScript: loggedIn('') });
        await page.send('Emulation.setDeviceMetricsOverride', { width, height: 900, deviceScaleFactor: 1, mobile });
        await page.goto(`${app}${BASE}/room`);
        const input = `document.querySelector('input[placeholder="输入 6 位房间号"]')`;
        await page.waitFor(`!!${input}`, '加入房间表单渲染');
        await page.evaluate(`${input}.focus()`);
        await page.send('Input.insertText', { text: ROOM_ID });
        await page.evaluate(`${input}.parentElement.querySelector('button').click()`);
        await until(() => openSockets().filter(isRoom).length === 1, `${width}px：进房后连着一条房间连接`);
        await page.waitFor(`!!document.querySelector('textarea[placeholder="发送消息..."]')`, `${width}px：聊天框渲染`);
        await sleep(300);
        assert(historyFetches(page) === 1, `${width}px：应只取一次聊天记录，实际 ${historyFetches(page)} 次`);
        const text = `hello-${width}`;
        wsSend({ type: 'chat', roomId: ROOM_ID, userId: 2, username: 'owner', timestamp: Date.now(), data: { content: text } });
        await page.waitFor(`${shown(text)} > 0`, `${width}px：显示聊天消息`);
        await sleep(200);
        assert(await page.evaluate(`${shown(text)} === 1`), `${width}px：一条聊天消息应只出现一次，实际 ${await page.evaluate(shown(text))} 次`);
        if (!mobile) {
          // 窗口变窄：换成移动端的标签页
          await page.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 900, deviceScaleFactor: 1, mobile: true });
          await page.waitFor(mobileTabs, '变窄后显示移动端的聊天、歌单、成员标签');
        }
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
        await until(() => openSockets().filter(isRoom).length === 0, '关页后房间连接断开');
      }
    },
  },
  {
    name: '进房时聊天记录晚到：之前收到的广播不丢，记录里已有的只显示一次（广播早到、晚到都一样），按时间先后排列',
    async run({ chrome, app, wsSend, openSockets }) {
      const isRoom = (path) => path.startsWith(`/ws/room/${ROOM_ID}`);
      const stored = (id, content) => ({ id, roomId: ROOM_ID, userId: 2, username: 'owner', content, messageType: 'text', createdAt: new Date().toISOString() });
      // 服务端查记录时 stored-msg、late-bc 已入库（stored-msg 的广播先到了前端，late-bc 的晚于记录），live-msg 还没有
      const page = await enterRoom(chrome, app, {
        responses: [{ urlPattern: `*/api/rooms/${ROOM_ID}/messages*`, delay: 1500, body: [stored(6, 'history-only'), stored(7, 'stored-msg'), stored(8, 'late-bc')] }],
      });
      await until(() => openSockets().filter(isRoom).length === 1, '进房后连着一条房间连接');
      const shown = (text) => `document.body.textContent.split('${text}').length - 1`;
      const broadcast = (id, content) => wsSend({ type: 'chat', roomId: ROOM_ID, userId: 2, username: 'owner', timestamp: Date.now(), data: { id, content } });
      broadcast(7, 'stored-msg');
      broadcast(9, 'live-msg');
      await page.waitFor(`${shown('live-msg')} === 1`, '记录回来之前显示广播');
      await page.waitFor(`${shown('history-only')} === 1`, '聊天记录回来');
      broadcast(8, 'late-bc');
      await sleep(300);
      const texts = ['history-only', 'stored-msg', 'late-bc', 'live-msg'];
      const counts = await page.evaluate(`[${texts.map(shown).join(', ')}]`);
      assert(counts.join() === '1,1,1,1', `每条应只显示一次（${texts.join('、')}），实际 ${counts.join()}`);
      const order = await page.evaluate(`${JSON.stringify(texts)}.map((t) => document.body.textContent.indexOf(t))`);
      assert(order.every((at, i) => i === 0 || order[i - 1] < at), `应按时间先后排列，实际位置 ${order.join()}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间聊天断线重连后补上断线期间别人的发言：已显示的不重复，按先后排列',
    async run({ chrome, app, wsSend, openSockets, closeSockets }) {
      const isRoom = (path) => path.startsWith(`/ws/room/${ROOM_ID}`);
      const stored = (id, content) => ({ id, roomId: ROOM_ID, userId: 2, username: 'owner', content, messageType: 'text', createdAt: new Date().toISOString() });
      let history = [stored(1, 'first-stored')];
      const page = await enterRoom(chrome, app, { responses: [{ urlPattern: `*/api/rooms/${ROOM_ID}/messages*`, body: () => history }] });
      const shown = (text) => `document.body.textContent.split('${text}').length - 1`;
      await page.waitFor(`${shown('first-stored')} === 1`, '进房后显示聊天记录');
      await until(() => openSockets().filter(isRoom).length === 1, '连着一条房间连接');
      wsSend({ type: 'chat', roomId: ROOM_ID, userId: 2, username: 'owner', timestamp: Date.now(), data: { id: 2, content: 'live-pre-drop' } });
      await page.waitFor(`${shown('live-pre-drop')} === 1`, '显示断线前的广播');

      // 断线期间别人说了一句：服务端已入库，广播没送到
      history = [stored(1, 'first-stored'), stored(2, 'live-pre-drop'), stored(3, 'missed-while-away')];
      closeSockets(isRoom, { abrupt: true });
      await until(() => openSockets().filter(isRoom).length === 0, '房间连接已断开');
      await page.waitFor(`${shown('missed-while-away')} === 1`, '重连后补上断线期间的发言', 10000);
      const texts = ['first-stored', 'live-pre-drop', 'missed-while-away'];
      const counts = await page.evaluate(`[${texts.map(shown).join(', ')}]`);
      assert(counts.join() === '1,1,1', `每条应只显示一次（${texts.join('、')}），实际 ${counts.join()}`);
      const order = await page.evaluate(`${JSON.stringify(texts)}.map((t) => document.body.textContent.indexOf(t))`);
      assert(order.every((at, i) => i === 0 || order[i - 1] < at), `应按先后排列，实际位置 ${order.join()}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间聊天里自己的消息以服务端广播回来的为准：以 / 开头的普通消息自己也看得到，普通消息只显示一次，同一账号在另一个标签页发的也显示',
    async run({ chrome, app, wsMessages, wsSend }) {
      const page = await enterRoom(chrome, app);
      const textarea = `document.querySelector('textarea[placeholder="发送消息..."]')`;
      await page.waitFor(`!!${textarea} && !${textarea}.disabled`, '聊天框可用');
      const shown = (text) => `document.body.textContent.split(${JSON.stringify(text)}).length - 1`;
      // 与服务端一样：收到的聊天（/netease 搜歌命令以外）原样广播给房间里所有人，含发送者自己
      const broadcast = (content) => wsSend({ type: 'chat', roomId: ROOM_ID, userId: user.id, username: user.username, timestamp: Date.now(), data: { content } });
      for (const text of ['/哈哈', 'hello-self']) {
        const since = wsMessages.length;
        await page.evaluate(`${textarea}.focus()`);
        await page.send('Input.insertText', { text });
        await page.evaluate(`${textarea}.parentElement.querySelector('button').click()`);
        await until(() => sentOfType(wsMessages.slice(since), 'chat').some((m) => m.data?.content === text), `发出 ${text}`);
        broadcast(text);
        await page.waitFor(`${shown(text)} > 0`, `显示自己发的 ${text}`);
        await sleep(200);
        assert(await page.evaluate(`${shown(text)} === 1`), `${text} 应只显示一次，实际 ${await page.evaluate(shown(text))} 次`);
      }
      broadcast('from-other-tab'); // 同一账号在另一个标签页发的
      await page.waitFor(`${shown('from-other-tab')} === 1`, '显示同一账号在另一个标签页发的消息');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间成员切换模式（member_mode）：成员列表里那一行的模式图标跟着变',
    async run({ chrome, app, wsSend }) {
      // 成员：房主 2 在一起听模式，我 1 在聊天模式
      const page = await enterRoom(chrome, app, { asOwner: false });
      const count = (title) => `document.querySelectorAll('span[title="${title}"]').length`;
      // 成员列表在左栏的“成员”标签下
      const membersTab = `[...document.querySelectorAll('button')].find((b) => b.innerText.trim().startsWith('成员'))`;
      await page.waitFor(`!!${membersTab}`, '房间页渲染出成员标签');
      await page.evaluate(`${membersTab}.click()`);
      await page.waitFor(`${count('一起听模式')} === 1 && ${count('聊天模式')} === 1`, '成员列表显示房主一起听、我聊天');
      wsSend({ type: 'member_mode', roomId: ROOM_ID, timestamp: Date.now(), data: { userId: 2, mode: 'chat' } });
      await page.waitFor(`${count('一起听模式')} === 0 && ${count('聊天模式')} === 2`, '房主那一行换成聊天模式');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间里只发给我的提示（notice，如搜歌没结果）：弹出提示，不放进聊天列表',
    async run({ chrome, app, wsSend }) {
      const page = await enterRoom(chrome, app);
      await page.waitFor(`!!document.querySelector('textarea[placeholder="发送消息..."]')`, '聊天框渲染');
      const text = '没有找到相关歌曲: zzz-e2e';
      wsSend({ type: 'notice', roomId: ROOM_ID, userId: user.id, timestamp: Date.now(), data: { content: text } });
      const shown = `document.body.textContent.split(${JSON.stringify(text)}).length - 1`;
      await page.waitFor(`${shown} > 0`, '弹出提示');
      await sleep(200);
      assert(await page.evaluate(`${shown} === 1`), `提示应只出现一次（不放进聊天列表），实际 ${await page.evaluate(shown)} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间聊天没发出去（notice 带着 draft）：原文放回已清空的输入框；输入框里已经有字时接在后面，不覆盖也不丢',
    async run({ chrome, app, wsSend, wsMessages }) {
      const since = wsMessages.length;
      const page = await enterRoom(chrome, app);
      const textarea = `document.querySelector('textarea[placeholder="发送消息..."]')`;
      await page.waitFor(`!!${textarea}`, '聊天框渲染');
      const text = '一段打了很久的话-e2e';
      await page.evaluate(`${textarea}.focus()`);
      await page.send('Input.insertText', { text });
      await page.evaluate(`${textarea}.parentElement.querySelector('button').click()`);
      await until(() => sentOfType(wsMessages.slice(since), 'chat').some((m) => m.data?.content === text), '发出这条聊天');
      await page.waitFor(`${textarea}.value === ''`, '发送后输入框清空');

      // 与后端 RoomManager 相同：存不进聊天记录时不广播，只给发送者一条带着原文的提示
      const notice = { type: 'notice', roomId: ROOM_ID, userId: user.id, timestamp: Date.now(), data: { content: '消息没有发出去，请稍后再试', draft: text } };
      wsSend(notice);
      await page.waitFor(`${textarea}.value === ${JSON.stringify(text)}`, '原文放回输入框');

      await page.evaluate(`${textarea}.select()`);
      await page.send('Input.insertText', { text: '下一条' });
      wsSend(notice);
      await page.waitFor(`document.body.textContent.split('消息没有发出去').length - 1 >= 1`, '提示照样弹出');
      await sleep(200);
      const expected = `下一条\n${text}`;
      assert(await page.evaluate(`${textarea}.value === ${JSON.stringify(expected)}`), `已经在打下一条时应接在后面，实际 ${await page.evaluate(`${textarea}.value`)}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间里我的权限变了（授权、收回、成为房主）：歌单的操作立即按新权限显示；断线期间错过的授权按重连后的成员快照补上',
    async run({ chrome, app, wsMessages, wsSend, closeSockets, openSockets }) {
      // 重连后取的成员快照：granted 之后我有切歌权限
      let granted = false;
      const owner = { userId: 2, username: 'owner', role: 'owner', mode: 'listen', canControl: true, joinedAt: 0 };
      const info = () => ({ id: ROOM_ID, name: 'e2e-room', ownerId: 2, maxMembers: 10, status: 'active',
        members: [owner, { userId: user.id, username: user.username, role: 'member', mode: 'listen', canControl: granted, joinedAt: 0 }] });
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false, responses: [{ urlPattern: `*/api/rooms/${ROOM_ID}`, body: info }] });
      const isRoom = (path) => path.startsWith(`/ws/room/${ROOM_ID}`);
      const removable = `document.querySelectorAll('button[aria-label="从房间歌单移除"]').length`;
      await page.waitFor(`[...document.querySelectorAll('[draggable]')].some((el) => el.innerText.includes('${ROOM_PLAYLIST[0].name}'))`, '显示房间歌单');
      assert(await page.evaluate(`${removable} === 0`), '没有切歌权限时不应显示移除按钮');

      const control = (userId, data) => wsSend({ type: data.role ? 'role_update' : 'grant_control', roomId: ROOM_ID, data: { userId, ...data } });
      control(5, { canControl: true });
      await sleep(300);
      assert(await page.evaluate(`${removable} === 0`), '授权给别人不应改变我的权限');
      control(user.id, { canControl: true });
      await page.waitFor(`${removable} > 0`, '被授权后立即显示移除按钮');
      control(user.id, { canControl: false });
      await page.waitFor(`${removable} === 0`, '被收回权限后不再显示移除按钮');

      // 转让房主：服务端按 TransferOwner 的顺序发两条 role_update，各带改后的控制权限（新房主有、原房主没有）
      const transfer = (from, to) => {
        control(to, { role: 'owner', canControl: true });
        control(from, { role: 'member', canControl: false });
      };
      wsSend({ type: 'master_sync', data: { songId: '1', songName: 'room-local', artist: 'e2e', cover: '', duration: 3000, hlsUrl: '/streams/1/playlist.m3u8',
        position: 0, isPlaying: false, serverTime: Date.now(), masterId: 2, masterName: 'owner' } });
      await page.waitFor(`${storedPlayer}?.currentTrack?.title === 'room-local'`, '听众放房主的歌');
      control(user.id, { canControl: true });
      await page.waitFor(`${removable} > 0`, '再次被授权');
      const beforeOwner = wsMessages.length;
      transfer(2, user.id);
      // 一起听按我是不是房主决定要不要上报播放进度：原来按 currentRoom.ownerId，转让后没有更新，新房主从不上报
      await until(() => sentOfType(wsMessages.slice(beforeOwner), 'master_report').length > 0, '成为房主后上报播放进度');
      assert(await page.evaluate(`${removable} > 0`), '成为房主后显示移除按钮');
      transfer(user.id, 2);
      // 原来 role_update 只带角色，转让前授予的切歌权限留在页面上
      await page.waitFor(`${removable} === 0`, '转出房主后失去切歌权限，不显示移除按钮');

      // 断线期间被授权：错过了 grant_control，重连后的成员快照里我已有权限
      granted = true;
      closeSockets(isRoom, { abrupt: true });
      await until(() => openSockets().filter(isRoom).length === 0, '房间连接已断开');
      await page.waitFor(`${removable} > 0`, '重连后按成员快照补上授权', 10000);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间歌单：按服务端发来的完整歌单显示，删除时经 HTTP 带上这首歌的位置与 songId；旧版后端的增量消息让前端重新取歌单',
    async run({ chrome, app, wsMessages, wsSend }) {
      const added = { songId: 'netease_4', name: 'room-added', artist: 'e2e', cover: '', duration: 5, position: 2 };
      let served = ROOM_PLAYLIST;
      let fetches = 0;
      const page = await openListeningRoom(chrome, app, wsMessages, {
        roomPlaylist: () => { fetches++; return served; },
        responses: [{ urlPattern: `*/api/rooms/${ROOM_ID}/playlist?*`, body: {} }],
      });
      const since = wsMessages.length;
      const rows = `[...document.querySelectorAll('button[aria-label="从房间歌单移除"]')].map((b) => b.closest('[draggable]').innerText)`;
      await page.waitFor(`${rows}.length === 2`, '显示进房时取到的 2 首歌');

      // 新版后端：有人加了一首歌，发来写入后的完整歌单
      wsSend({ type: 'playlist', roomId: ROOM_ID, data: [...ROOM_PLAYLIST, added] });
      await page.waitFor(`${rows}.length === 3 && ${rows}[2].includes('room-added')`, '显示服务端歌单里新加的第 3 首');
      await page.evaluate(`[...document.querySelectorAll('button[aria-label="从房间歌单移除"]')].find((b) => b.closest('[draggable]').innerText.includes('room-added')).click()`);
      await page.waitFor(`document.body.innerText.includes('已移除 "room-added"')`, '服务端删除成功后提示已移除');
      const deletes = page.requests.filter((r) => r.method === 'DELETE').map((r) => new URL(r.url).pathname + new URL(r.url).search);
      assert(JSON.stringify(deletes) === JSON.stringify([`/api/rooms/${ROOM_ID}/playlist?position=2&songId=netease_4`]), `应按位置 2 与 songId netease_4 删除，实际：${JSON.stringify(deletes)}`);
      assert(sentOfType(wsMessages.slice(since), 'song_del').length === 0, '删歌不应再经 WebSocket 发出');
      wsSend({ type: 'playlist', roomId: ROOM_ID, data: ROOM_PLAYLIST });
      await page.waitFor(`${rows}.length === 2 && !${rows}.some((r) => r.includes('room-added'))`, '删除后显示服务端的 2 首歌');

      // 旧版后端只发增量消息：前端按服务端歌单重新取一次
      const fetchesBefore = fetches;
      served = [...ROOM_PLAYLIST, added];
      wsSend({ type: 'song_add', roomId: ROOM_ID, userId: 2, data: { songId: 'netease_4', name: 'room-added', artist: 'e2e' } });
      await page.waitFor(`${rows}.length === 3 && ${rows}[2].includes('room-added')`, '收到旧版 song_add 后按重新取到的歌单显示 3 首');
      served = ROOM_PLAYLIST;
      wsSend({ type: 'song_del', roomId: ROOM_ID, data: { position: 2 } });
      await page.waitFor(`${rows}.length === 2`, '收到旧版 song_del 后按重新取到的歌单显示 2 首');
      assert(fetches - fetchesBefore === 2, `两条增量消息应各重新取一次歌单，实际 ${fetches - fetchesBefore} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间歌单删歌与拖动排序经 HTTP 按结果提示：服务端拒绝（歌单已被别人改过）时提示失败，按服务端重取的歌单显示；断网时退回拖动前的顺序',
    async run({ chrome, app, wsMessages }) {
      let status = 409;
      let offline = false;
      let fetches = 0;
      const changes = []; // 删歌与排序请求：方法、路径与请求体
      const page = await openListeningRoom(chrome, app, wsMessages, {
        roomPlaylist: () => { fetches++; return ROOM_PLAYLIST; },
        responses: [{
          urlPattern: `*/api/rooms/${ROOM_ID}/playlist*`,
          status: (url, method) => (method === 'GET' ? 200 : status),
          fail: () => offline,
          body: (url, method) => {
            if (method === 'GET') { fetches++; return ROOM_PLAYLIST; }
            changes.push({ method, path: url.pathname + url.search });
            return status === 200 ? {} : '歌单已经变了，请按最新的歌单再试';
          },
        }],
      });
      const since = wsMessages.length;
      const rows = `[...document.querySelectorAll('[draggable]')].map((el) => el.innerText.includes('room-local') ? 'local' : 'netease')`;
      await page.waitFor(`${rows}.join() === 'local,netease'`, '显示房间歌单');

      let before = fetches;
      await page.evaluate(`document.querySelector('button[aria-label="从房间歌单移除"]').click()`);
      await page.waitFor(`document.body.innerText.includes('移除 "room-local" 失败')`, '服务端拒绝删歌时提示失败');
      await until(() => fetches > before, '删歌失败后重取房间歌单');
      assert(!(await page.evaluate(`document.body.innerText.includes('已移除')`)), '删歌失败时不应提示已移除');

      // 断网：排序请求与之后的重取都失败，界面要退回拖动前的顺序，不停在服务端没有的顺序上
      offline = true;
      before = fetches;
      await dragPlaylistRow(page, 0, 1, '[draggable]');
      await page.waitFor(`document.body.innerText.includes('调整顺序失败')`, '断网时提示排序失败');
      await page.waitFor(`${rows}.join() === 'local,netease'`, '断网时退回拖动前的顺序');
      assert(fetches === before, '断网时重取不应成功');
      offline = false;
      await page.waitFor(`!document.body.innerText.includes('调整顺序失败')`, '断网的失败提示消失');

      before = fetches;
      await dragPlaylistRow(page, 0, 1, '[draggable]');
      await page.waitFor(`document.body.innerText.includes('调整顺序失败')`, '服务端拒绝排序时提示失败');
      await until(() => fetches > before, '排序失败后重取房间歌单');
      await page.waitFor(`${rows}.join() === 'local,netease'`, '恢复成服务端的顺序');

      status = 200;
      await dragPlaylistRow(page, 0, 1, '[draggable]');
      await page.waitFor(`document.body.innerText.includes('已调整歌曲顺序')`, '服务端执行后提示已调整');
      const sent = changes.map((c) => `${c.method} ${c.path}`);
      assert(JSON.stringify(sent) === JSON.stringify([
        `DELETE /api/rooms/${ROOM_ID}/playlist?position=0&songId=local_1`,
        `PUT /api/rooms/${ROOM_ID}/playlist`,
        `PUT /api/rooms/${ROOM_ID}/playlist`,
      ]), `删歌与排序请求：${JSON.stringify(sent)}`);
      const puts = page.requests.filter((r) => r.method === 'PUT' && r.url.endsWith(`/api/rooms/${ROOM_ID}/playlist`)).map((r) => JSON.parse(r.postData));
      assert(puts.every((b) => b.fromIndex === 0 && b.toIndex === 1 && b.songId === 'local_1'), `排序请求体：${JSON.stringify(puts)}`);
      const viaSocket = ['song_del', 'playlist_reorder'].flatMap((type) => sentOfType(wsMessages.slice(since), type));
      assert(viaSocket.length === 0, `删歌与排序不应再经 WebSocket 发出，实际 ${JSON.stringify(viaSocket)}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房主给成员授权经 HTTP 按结果提示：服务端失败时提示失败，不提示已授权',
    async run({ chrome, app, wsMessages }) {
      let status = 500;
      const me = { userId: user.id, username: user.username, role: 'owner', mode: 'listen', canControl: true, joinedAt: 0 };
      const guest = { userId: 5, username: 'guest', role: 'member', mode: 'chat', canControl: false, joinedAt: 0 };
      const page = await openListeningRoom(chrome, app, wsMessages, {
        responses: [
          { urlPattern: `*/api/rooms/${ROOM_ID}`, body: { id: ROOM_ID, name: 'e2e-room', ownerId: user.id, maxMembers: 10, status: 'active', members: [me, guest] } },
          { urlPattern: '*/api/rooms/control', status: () => status, body: () => (status === 200 ? { message: '授权成功' } : '修改控制权限失败') },
        ],
      });
      const since = wsMessages.length;
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes('成员')).click()`);
      const grant = async () => {
        await page.waitFor(`!!document.querySelector('button[aria-label="管理 guest"]')`, '成员列表里有 guest 的管理按钮');
        await page.evaluate(`document.querySelector('button[aria-label="管理 guest"]').click()`);
        await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.includes('授权控制播放'))`, '打开管理菜单');
        await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes('授权控制播放')).click()`);
      };
      await grant();
      await page.waitFor(`document.body.innerText.includes('修改 guest 的控制权限失败')`, '服务端失败时提示失败');
      assert(!(await page.evaluate(`document.body.innerText.includes('已授权 guest')`)), '失败时不应提示已授权');

      status = 200;
      await grant();
      await page.waitFor(`document.body.innerText.includes('已授权 guest 控制播放')`, '服务端执行后提示已授权');
      const posts = page.requests.filter((r) => r.method === 'POST' && r.url.endsWith('/api/rooms/control')).map((r) => JSON.parse(r.postData));
      assert(posts.length === 2 && posts.every((b) => b.roomId === ROOM_ID && b.targetUserId === 5 && b.canControl === true), `授权请求：${JSON.stringify(posts)}`);
      assert(sentOfType(wsMessages.slice(since), 'grant_control').length === 0, '授权不应再经 WebSocket 发出');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间歌单的“正在播放”按来源与 ID 判断：本地歌 1 亮起，同号的网易云歌曲 1 不亮；点播网易云歌曲 1 发出它的切歌消息',
    async run({ chrome, app, wsMessages, wsSend }) {
      const roomPlaylist = [
        { songId: 'local_1', name: 'room-local', artist: 'e2e', cover: '', duration: 3, position: 0 },
        { songId: 'netease_1', name: 'netease-one', artist: 'e2e', cover: 'http://cover.invalid/1.jpg', duration: 30, position: 1 },
      ];
      const page = await openListeningRoom(chrome, app, wsMessages, { roomPlaylist });
      await page.evaluate(`[...document.querySelectorAll('button')].filter((b) => b.innerText.trim().startsWith('歌单')).forEach((b) => b.click())`);
      await page.waitFor(`document.body.innerText.includes('netease-one')`, '房间歌单渲染');
      const highlighted = `[...document.querySelectorAll('[class*="bg-cyber-primary/10"]')].map((row) => row.innerText).join('|')`;

      wsSend({
        type: 'song_change',
        data: { songId: '1', songName: 'room-local', artist: 'e2e', cover: '', duration: 3000, hlsUrl: '/streams/1/playlist.m3u8', position: 0, isPlaying: true, changedBy: 2, changedByName: 'member', timestamp: Date.now() },
      });
      await page.waitFor(`${storedPlayer}?.currentTrack?.title === 'room-local'`, '跟着切到本地歌 1');
      await page.waitFor(`${highlighted}.includes('room-local')`, '本地歌 1 显示为正在播放');
      assert(!(await page.evaluate(highlighted)).includes('netease-one'), '同号的网易云歌曲 1 不应显示为正在播放');

      const since = wsMessages.length;
      await page.evaluate(`[...document.querySelectorAll('h4, p, span, div')].find((el) => el.childElementCount === 0 && el.innerText.trim() === 'netease-one').click()`);
      await until(() => sentOfType(wsMessages.slice(since), 'song_change').length > 0, '点播后发出切歌消息');
      const [change] = sentOfType(wsMessages.slice(since), 'song_change');
      assert(change.data.songId === '1' && change.data.hlsUrl === '/streams/netease/1/playlist.m3u8' && change.data.duration === 30000,
        `切歌消息应是网易云歌曲 1（时长 30000 毫秒）：${JSON.stringify(change.data)}`);
      await page.waitFor(`${highlighted}.includes('netease-one') && !${highlighted}.includes('room-local')`, '点播后网易云歌曲 1 显示为正在播放');
      await page.close();
    },
  },
  {
    name: '房间歌单补查的封面只给网易云歌曲：没有封面的本地歌 1 不显示同号网易云歌曲 1 的封面',
    async run({ chrome, app, wsMessages }) {
      const roomPlaylist = [
        { songId: 'netease_1', name: 'netease-one', artist: 'e2e', cover: '', duration: 5, position: 0 },
        { songId: 'local_1', name: 'room-local', artist: 'e2e', cover: '', duration: 3, position: 1 },
      ];
      const detail = { id: 1, name: 'netease-one', ar: [{ name: 'e2e' }], al: { name: '', picUrl: 'http://cover.invalid/netease-1.jpg' } };
      const page = await openListeningRoom(chrome, app, wsMessages, {
        roomPlaylist,
        responses: [{ urlPattern: '*/api/netease/song/details?ids=*', body: { success: true, data: [detail] } }],
      });
      await page.evaluate(`[...document.querySelectorAll('button')].filter((b) => b.innerText.trim().startsWith('歌单')).forEach((b) => b.click())`);
      const covers = `JSON.stringify([...document.querySelectorAll('img[src="http://cover.invalid/netease-1.jpg"]')].map((img) => img.alt))`;
      await page.waitFor(`${covers} !== '[]'`, '网易云歌曲 1 补上封面');
      await sleep(300);
      const shown = JSON.parse(await page.evaluate(covers));
      assert(shown.every((name) => name === 'netease-one'), `补查的封面只应显示在网易云歌曲 1 上，实际显示在：${shown.join(', ')}`);
      await page.close();
    },
  },
  {
    name: '本地歌没有歌词：点播放器封面不打开歌词页；歌词页上同号的网易云歌曲不当作正在播放的这首',
    async run({ chrome, app }) {
      const saved = { currentTrack: { ...LOCAL_LONG, position: 0 }, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [{ ...LOCAL_LONG, position: 0 }] };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/netease/lyric/new?id=3', body: { code: 200, lrc: { version: 1, lyric: '[00:00.00]网易云歌曲3的歌词' } } }],
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`!!document.querySelector('[title="点击查看歌词"]')`, '播放器条渲染');
      await page.evaluate(`document.querySelector('[title="点击查看歌词"]').click()`);
      await page.waitFor(`document.body.innerText.includes('本地歌曲没有歌词')`, '提示本地歌曲没有歌词');
      assert(await page.evaluate(`location.pathname`) === `${BASE}/music-library`, '不应打开歌词页');
      assert(!page.requests.some((r) => r.url.includes('/api/netease/lyric/new')), '不应请求歌词');

      // 从别处打开网易云歌曲 3 的歌词页（播放器里是本地歌 3）：标题不取播放器里的歌
      await page.goto(`${app}${BASE}/lyric/3`);
      await page.waitFor(`document.body.innerText.includes('网易云歌曲3的歌词')`, '网易云歌曲 3 的歌词渲染');
      assert(await page.evaluate(`document.body.innerText.includes('歌曲 3')`), '标题应为“歌曲 3”：歌词页把本地歌 3 当成了正在播放的这首');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '歌词时间按小数位数换算：三位小数的行不错序，与两位小数的翻译对得上；逐字歌词按行显示并带翻译',
    async run({ chrome, app }) {
      // 原来小数一律乘 10：[00:12.570] 成了 17.7 秒、[00:12.900] 成了 21 秒，排到 [00:20.050] 之后；
      // 两位小数的翻译 [00:12.57] 是 12.57 秒，与之对不上
      const lrc = ['[00:12.570]甲行', '[00:12.900]乙行', '[00:20.050]丙行'].join('\n');
      const tlyric = ['[00:12.57]译甲', '[00:20.05]译丙'].join('\n');
      const yrc = ['[1500,2000](1500,500,0)戊(2000,500,0)己', '[4000,1000](4000,500,0)庚'].join('\n');
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/netease/lyric/new?id=2', body: { code: 200, lrc: { version: 1, lyric: lrc }, tlyric: { version: 1, lyric: tlyric } } },
          { urlPattern: '*/api/netease/lyric/new?id=4', body: { code: 200, lrc: { version: 1, lyric: '[00:01.50]戊己' }, yrc: { version: 1, lyric: yrc }, ytlrc: { version: 1, lyric: '[00:01.500]译戊己' } } },
        ],
        initScript: loggedIn(''),
      });
      const shownLines = async () => (await page.evaluate('document.body.innerText')).split('\n').map((line) => line.trim());

      await page.goto(`${app}${BASE}/lyric/2`);
      await page.waitFor(`document.body.innerText.includes('丙行')`, '歌曲 2 的歌词渲染');
      let lines = await shownLines();
      const order = ['甲行', '乙行', '丙行'].map((line) => lines.indexOf(line));
      assert(order[0] < order[1] && order[1] < order[2], `行序应为甲、乙、丙，实际位置 ${order}`);
      assert(lines.includes('译甲') && lines.includes('译丙'), `两位小数的翻译应对上三位小数的行：${JSON.stringify(lines.filter((l) => l.startsWith('译')))}`);

      await page.goto(`${app}${BASE}/lyric/4`);
      await page.waitFor(`document.body.innerText.includes('庚')`, '歌曲 4 的逐字歌词渲染');
      lines = await shownLines();
      assert(lines.includes('戊己') && lines.includes('译戊己'), `逐字歌词应按行显示“戊己”并带翻译：${JSON.stringify(lines.filter((l) => /戊|庚/.test(l)))}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间模式：切歌消息里的本地歌按 hlsUrl 播放，房主随后上报它的 ID 与地址',
    async run({ chrome, app, wsMessages, wsSend, backendLog }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      const since = backendLog.length;
      const wsSince = wsMessages.length;
      // 有切歌权限的成员切到房间歌单里的本地歌 3：songId 不带来源，来源只在 hlsUrl 里
      const sentAt = Date.now();
      wsSend({
        type: 'song_change',
        data: { songId: '3', songName: 'personal-long', artist: 'e2e', cover: '', duration: 20000, hlsUrl: '/streams/3/playlist.m3u8', position: 0, isPlaying: true, changedBy: 2, changedByName: 'member', timestamp: Date.now() },
      });
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s?.isPlaying && s.currentTrack?.title === 'personal-long' && Math.round(s.duration) === 20; })()`,
        '按 hlsUrl 播放本地歌 3（20 秒）',
      );
      const neteaseStreams = backendLog.slice(since).filter((r) => r.path.startsWith('/streams/netease/'));
      assert(neteaseStreams.length === 0, `不应请求网易云的流：${neteaseStreams.map((r) => r.path).join(', ')}`);
      // 收到切歌后房主暂停上报 3 秒，恢复时立即上报一次新歌
      const reports = () => sentOfType(wsMessages.slice(wsSince), 'master_report');
      await until(() => reports().some((r) => r.data.songId === '3'), '房主上报本地歌 3', 6000);
      const pausedFor = Date.now() - sentAt;
      assert(pausedFor >= 2500, `收到切歌后的 3 秒内不应上报，实际 ${pausedFor}ms 后就上报了`);
      const report = reports().find((r) => r.data.songId === '3').data;
      assert(report.hlsUrl === '/streams/3/playlist.m3u8', `上报的 hlsUrl：${report.hlsUrl}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间听众切到听歌模式：只经 HTTP 切换，不再经 WebSocket 另发 master_request（服务端切换时已请房主上报）',
    async run({ chrome, app, wsMessages }) {
      const since = wsMessages.length;
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false });
      // 旧代码在切换成功 500 ms 后才发，等过这段时间再看
      await sleep(1000);
      const requests = sentOfType(wsMessages.slice(since), 'master_request');
      assert(requests.length === 0, `不应再发 master_request，实际 ${requests.length} 条`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间听众：房主同步与切歌消息里的歌按来源与 ID 判断，本地歌 1 与网易云歌曲 1 之间照样切换',
    async run({ chrome, app, wsMessages, wsSend, backendLog }) {
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false });
      const song = (source) => source === 'local'
        ? { songId: '1', songName: 'room-local', artist: 'e2e', cover: '', duration: 3000, hlsUrl: '/streams/1/playlist.m3u8' }
        : { songId: '1', songName: 'netease-one', artist: 'e2e', cover: '', duration: 5000, hlsUrl: '/streams/netease/1/playlist.m3u8' };
      const sync = (source) => wsSend({
        type: 'master_sync',
        data: { ...song(source), position: 0, isPlaying: false, serverTime: Date.now(), masterId: 2, masterName: 'owner' },
      });
      const playing = (title) => page.waitFor(`${storedPlayer}?.currentTrack?.title === '${title}'`, `听众放 ${title}`).catch(async (error) => {
        throw new Error(`${error.message}\n实际：${(await page.evaluate(storedPlayer))?.currentTrack?.title}`);
      });

      sync('local');
      await playing('room-local');
      const since = backendLog.length;
      sync('netease');
      await playing('netease-one');
      assert(backendLog.slice(since).some((r) => r.method === 'HEAD' && r.path === '/streams/netease/1/playlist.m3u8'), '应加载网易云歌曲 1 的流');

      wsSend({ type: 'song_change', data: { ...song('local'), position: 0, isPlaying: false, changedBy: 2, changedByName: 'owner', timestamp: Date.now() } });
      await playing('room-local');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间听众：旧版房主上报的本地歌（songId 为 "undefined"）按 hlsUrl 播放，之后的同步不再重复切歌',
    async run({ chrome, app, wsMessages, wsSend, backendLog }) {
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false });
      const since = backendLog.length;
      // 旧版房主播放只有 trackId 的本地歌时，上报的 songId 是 "undefined"，hlsUrl 是对的
      const sync = (position) => wsSend({
        type: 'master_sync',
        data: { songId: 'undefined', songName: 'personal-long', artist: 'e2e', cover: '', duration: 20000, position, isPlaying: true, hlsUrl: '/streams/3/playlist.m3u8', serverTime: Date.now(), masterId: 2, masterName: 'owner' },
      });
      sync(1);
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s?.isPlaying && s.currentTrack?.title === 'personal-long' && Math.round(s.duration) === 20; })()`,
        '按 hlsUrl 播放本地歌 3（20 秒）',
      );
      // 房主每 5 秒同步一次：同一首歌只同步进度，不再重新加载
      sync(3);
      await sleep(1500);
      const probes = backendLog.slice(since).filter((r) => r.method === 'HEAD' && r.path.startsWith('/streams/'));
      assert(probes.length === 1 && probes[0].path === '/streams/3/playlist.m3u8', `应只加载一次本地歌 3，实际：${probes.map((r) => r.path).join(', ')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '一起听跨页面：听众在别的页面仍跟随房主与切歌，房主退出听歌模式时跟着退出',
    async run({ chrome, app, wsMessages, wsSend }) {
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false });
      await openLibraryInApp(page);

      wsSend({
        type: 'master_sync',
        data: { songId: '3', songName: 'personal-long', artist: 'e2e', cover: '', duration: 20000, position: 2, isPlaying: true, hlsUrl: '/streams/3/playlist.m3u8', serverTime: Date.now(), masterId: 2, masterName: 'owner' },
      });
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s?.isPlaying && s.currentTrack?.title === 'personal-long'; })()`,
        '在曲库页跟随房主播放本地歌 3',
      );

      wsSend({
        type: 'song_change',
        data: { songId: '1', songName: 'room-local', artist: 'e2e', cover: '', duration: 3000, hlsUrl: '/streams/1/playlist.m3u8', position: 0, isPlaying: true, changedBy: 2, changedByName: 'owner', timestamp: Date.now() },
      });
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s?.currentTrack?.title === 'room-local'; })()`,
        '在曲库页跟着切到本地歌 1',
      );

      wsSend({ type: 'master_mode', data: { mode: 'chat' } });
      await until(() => postedModes(page).at(-1) === 'chat', '房主退出听歌模式后跟着切回聊天模式');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '一起听跨页面：房主在别的页面仍上报播放状态，并应答听众的状态请求',
    async run({ chrome, app, wsMessages, wsSend }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      // 有切歌权限的成员切到本地歌 3，房主跟着播放；收到切歌后房主暂停上报 3 秒，恢复时立即上报一次新歌
      const sinceChange = wsMessages.length;
      wsSend({
        type: 'song_change',
        data: { songId: '3', songName: 'personal-long', artist: 'e2e', cover: '', duration: 20000, hlsUrl: '/streams/3/playlist.m3u8', position: 0, isPlaying: true, changedBy: 2, changedByName: 'member', timestamp: Date.now() },
      });
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s?.isPlaying && s.currentTrack?.title === 'personal-long'; })()`,
        '房主播放本地歌 3',
      );
      await until(() => sentOfType(wsMessages.slice(sinceChange), 'master_report').some((r) => r.data.songId === '3'), '切歌后恢复上报', 6000);
      await openLibraryInApp(page);

      // 在曲库页暂停：暂停事件照样上报
      let since = wsMessages.length;
      await page.evaluate(`document.querySelector('button[aria-label="暂停"]').click()`);
      await until(() => sentOfType(wsMessages.slice(since), 'master_report').some((r) => r.data.songId === '3' && !r.data.isPlaying), '在曲库页暂停后上报');

      // 暂停时定时上报不发：这时收到的上报只可能是对状态请求的应答
      since = wsMessages.length;
      wsSend({ type: 'master_request' });
      await until(() => sentOfType(wsMessages.slice(since), 'master_report').some((r) => r.data.songId === '3'), '在曲库页应答状态请求', 3000);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '一起听：房主切回聊天模式后不跟随成员切歌，也不应答状态请求',
    async run({ chrome, app, wsMessages, wsSend }) {
      const personal = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: personal, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [personal] };
      const page = await openListeningRoom(chrome, app, wsMessages, { saved });
      const since = wsMessages.length;
      await page.evaluate(`document.querySelector('button[title="切换到聊天模式"]').click()`);
      await until(() => postedModes(page).at(-1) === 'chat', '房主切回聊天模式');
      await page.waitFor(`${storedPlayer}?.currentTrack?.title === 'personal-long'`, '恢复房主的个人歌');

      // 聊天模式下放的是房主的个人歌：成员切歌不能把它顶掉，房主也不能拿它去应答听众
      wsSend({
        type: 'song_change',
        data: { songId: '1', songName: 'room-local', artist: 'e2e', cover: '', duration: 3000, hlsUrl: '/streams/1/playlist.m3u8', position: 0, isPlaying: true, changedBy: 2, changedByName: 'member', timestamp: Date.now() },
      });
      wsSend({ type: 'master_request' });
      await sleep(1500);
      const current = await page.evaluate(`${storedPlayer}?.currentTrack?.title`);
      assert(current === 'personal-long', `聊天模式下成员切歌替换了房主的个人歌：${current}`);
      const reports = sentOfType(wsMessages.slice(since), 'master_report');
      assert(reports.length === 0, `聊天模式下房主仍在上报：${JSON.stringify(reports.map((r) => r.data))}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库页按来源与 ID 判断当前的歌：当前是网易云歌曲 100 时本地歌 100 不点亮，当前是本地歌 100 时点亮',
    async run({ chrome, app }) {
      const library = [{ id: 100, title: 'local-100', artist: 'e2e', album: '', coverArtPath: '', duration: 20, source: 'library' }];
      const card = `[...document.querySelectorAll('div.border-2')].find((el) => el.innerText.includes('local-100'))`;
      for (const [currentTrack, selected] of [
        [{ id: 100, neteaseId: 100, source: 'netease', title: 'netease-100', artist: 'e2e', position: 0 }, false],
        [{ ...library[0], position: 0 }, true],
      ]) {
        const saved = { currentTrack, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [currentTrack] };
        const page = await chrome.newPage({
          blockedUrls,
          responses: [{ urlPattern: '*/api/tracks?*', body: library }],
          initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
        });
        await page.goto(`${app}${BASE}/music-library`);
        await page.waitFor(`!!${card}`, '曲库渲染');
        const lit = await page.evaluate(`${card}.classList.contains('border-cyber-primary')`);
        assert(lit === selected, `当前是 ${currentTrack.title} 时本地歌 100 ${selected ? '应' : '不应'}点亮`);
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      }
    },
  },
  {
    name: '曲库页把本地曲目加进房间：songId 带 local_ 前缀，时长取整为秒（服务端是整数，带小数的整个请求会被拒绝）',
    async run({ chrome, app }) {
      // 本地曲目的时长来自 ffprobe，带小数
      const library = [{ id: 7, title: 'local-frac', artist: 'e2e', album: '', coverArtPath: '', duration: 213.6, source: 'library' }];
      const myRoom = { id: ROOM_ID, name: 'e2e-room', ownerId: 2, ownerName: 'owner', memberCount: 2, isOwner: false, joinedAt: '2026-12-24T00:00:00Z', status: 'active' };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/tracks?*', body: library },
          { urlPattern: '*/api/rooms/my', body: [myRoom] },
          { urlPattern: `*/api/rooms/${ROOM_ID}/playlist`, body: { message: 'ok' } },
        ],
        initScript: loggedIn(),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`document.body.innerText.includes('local-frac')`, '曲库渲染');
      await page.evaluate(`document.querySelector('button[title="添加到..."]').click()`);
      const clickText = (text) => page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes(${JSON.stringify(text)})).click()`);
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.includes('多人聊天室'))`, '打开添加菜单');
      await clickText('多人聊天室');
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.includes('e2e-room'))`, '列出我的房间');
      // memberCount 是成员数：原来读不存在的 members 字段，一律显示“0 人在线”
      assert(await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.includes('e2e-room')).innerText.includes('2 人')`), '房间应显示 2 人');
      await clickText('e2e-room');
      const isAdd = (r) => r.method === 'POST' && new URL(r.url).pathname === `/api/rooms/${ROOM_ID}/playlist`;
      await until(() => page.requests.some(isAdd), '向房间加歌');
      const body = JSON.parse(page.requests.find(isAdd).postData);
      assert(body.songId === 'local_7' && body.source === 'local', `应是本地曲目 local_7，实际 ${JSON.stringify(body)}`);
      assert(body.duration === 214, `时长应取整为 214 秒，实际 ${body.duration}`);
      assert(!('hlsUrl' in body), `服务端不读 hlsUrl，不应再发：${JSON.stringify(body)}`);
      await page.waitFor(`document.body.innerText.includes('已添加 1 首歌曲到房间')`, '提示加歌成功');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '曲库多选加到房间：逐首加入期间批量按钮禁用并显示进度，再点不会把这批再加一份',
    async run({ chrome, app }) {
      const library = [1, 2, 3].map((id) => ({ id, title: `to-room-${id}`, artist: 'e2e', source: 'local', duration: 60 }));
      const myRoom = { id: ROOM_ID, name: 'e2e-room', ownerId: 2, ownerName: 'owner', memberCount: 2, isOwner: false, joinedAt: '2026-12-24T00:00:00Z', status: 'active' };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/tracks?*', body: library },
          { urlPattern: '*/api/rooms/my', body: [myRoom] },
          { urlPattern: `*/api/rooms/${ROOM_ID}/playlist`, delay: 500, body: { message: 'ok' } },
        ],
        initScript: loggedIn(),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`document.body.innerText.includes('to-room-3')`, '曲库渲染');
      const button = (text) => `[...document.querySelectorAll('button')].find((b) => b.innerText.includes(${JSON.stringify(text)}))`;
      const click = (text) => page.evaluate(`${button(text)}.click()`);
      await click('批量操作');
      await page.waitFor(`!!${button('全选')}`, '进入批量操作');
      await click('全选');
      await page.waitFor(`!!${button('添加 3 首')}`, '选中 3 首');
      await click('添加 3 首');
      await page.waitFor(`!!${button('多人聊天室')}`, '打开添加菜单');
      await click('多人聊天室');
      await page.waitFor(`!!${button('e2e-room')}`, '列出我的房间');
      await click('e2e-room');
      await page.waitFor(`${button('加入房间中')}?.disabled === true`, '加入期间批量按钮禁用并显示进度');
      await page.evaluate(`${button('加入房间中')}.click()`);
      await sleep(200);
      assert(!(await page.evaluate(`!!${button('多人聊天室')}`)), '加入期间再点批量按钮不应再打开添加菜单');
      await page.waitFor(`document.body.innerText.includes('已添加 3 首歌曲到房间')`, '按结果提示一次', 8000);
      const adds = page.requests.filter((r) => r.method === 'POST' && new URL(r.url).pathname === `/api/rooms/${ROOM_ID}/playlist`).length;
      assert(adds === 3, `应只加一份，3 个请求，实际 ${adds} 个`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间歌单的时长是秒：聊天里的搜歌卡片（毫秒）经 HTTP 加进房间时换算成秒，按结果提示，歌单与卡片都显示 4:00',
    async run({ chrome, app, wsMessages, wsSend }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      const since = wsMessages.length;
      const fourMinutes = { id: '186016', name: 'four-minutes', artists: ['e2e'], album: '', duration: 240000, coverUrl: '', hlsUrl: '', source: 'netease' };
      wsSend({ type: 'song_search', roomId: ROOM_ID, userId: 2, username: 'owner', timestamp: Date.now(), data: { query: 'four', songs: [fourMinutes] } });
      await page.waitFor(`document.body.innerText.includes('four-minutes') && document.body.innerText.includes('4:00')`, '搜歌卡片按毫秒显示成 4:00');
      await page.evaluate(`document.querySelector('button[title="添加到房间歌单"]').click()`);
      const isAdd = (r) => r.method === 'POST' && new URL(r.url).pathname === `/api/rooms/${ROOM_ID}/playlist`;
      await until(() => page.requests.some(isAdd), '加进房间歌单');
      const added = JSON.parse(page.requests.find(isAdd).postData);
      assert(added.duration === 240, `加进房间歌单的时长应为 240 秒，实际 ${added.duration}`);
      assert(added.songId === 'netease_186016', `加进房间歌单的 songId 应带来源前缀，实际 ${added.songId}`);
      await page.waitFor(`document.body.innerText.includes('已添加《four-minutes》到房间歌单')`, '服务端加入成功后提示');
      assert(sentOfType(wsMessages.slice(since), 'song_add').length === 0, '加歌只走 HTTP，不应再经 WebSocket 发 song_add');

      wsSend({ type: 'playlist', roomId: ROOM_ID, data: [...ROOM_PLAYLIST, { ...added, position: ROOM_PLAYLIST.length, addedBy: 2, addedAt: Date.now() }] });
      // 窄屏下聊天与歌单是两个标签页：切到歌单
      await page.evaluate(`[...document.querySelectorAll('button')].filter((b) => b.innerText.trim().startsWith('歌单')).forEach((b) => b.click())`);
      await page.waitFor(`document.body.innerText.includes('four-minutes') && document.body.innerText.includes('4:00')`, '房间歌单里这首歌显示 4:00');
      assert(!(await page.evaluate(`document.body.innerText.includes('4000:00')`)), '不应把毫秒当秒显示');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间聊天里的搜歌卡片加进房间歌单失败：提示失败，不提示已添加',
    async run({ chrome, app, wsMessages, wsSend }) {
      const page = await openListeningRoom(chrome, app, wsMessages, {
        responses: [{
          urlPattern: `*/api/rooms/${ROOM_ID}/playlist`,
          status: (_, method) => (method === 'POST' ? 500 : 200),
          body: (_, method) => (method === 'POST' ? { error: '添加歌曲失败' } : ROOM_PLAYLIST),
        }],
      });
      const card = { id: '186017', name: 'cannot-add', artists: ['e2e'], album: '', duration: 30000, coverUrl: '', hlsUrl: '', source: 'netease' };
      wsSend({ type: 'song_search', roomId: ROOM_ID, userId: 2, username: 'owner', timestamp: Date.now(), data: { query: 'x', songs: [card] } });
      await page.waitFor(`document.body.innerText.includes('cannot-add')`, '聊天里显示搜歌卡片');
      await page.evaluate(`document.querySelector('button[title="添加到房间歌单"]').click()`);
      await page.waitFor(`document.body.innerText.includes('添加《cannot-add》失败，请重试')`, '服务端拒绝后提示失败');
      assert(!(await page.evaluate(`document.body.innerText.includes('已添加')`)), '加入失败时不应提示已添加');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间里单首加歌：请求期间按钮禁用，同一帧里点两次只加一份（聊天里的搜歌卡片与歌单的搜索结果）',
    async run({ chrome, app, wsMessages, wsSend }) {
      const page = await openListeningRoom(chrome, app, wsMessages, {
        responses: [
          {
            urlPattern: `*/api/rooms/${ROOM_ID}/playlist`,
            delay: (_, method) => (method === 'POST' ? 500 : 0),
            body: (_, method) => (method === 'POST' ? { message: 'ok' } : ROOM_PLAYLIST),
          },
          { urlPattern: '*/api/netease/search?*', body: { success: true, data: [{ id: 777, name: 'dbl-search', artists: ['e2e'], duration: 60000 }] } },
          { urlPattern: '*/api/netease/song/details?*', body: { success: true, data: [] } },
        ],
      });
      const adds = (songId) => page.requests.filter((r) => r.method === 'POST' && new URL(r.url).pathname === `/api/rooms/${ROOM_ID}/playlist`
        && JSON.parse(r.postData).songId === songId).length;

      const card = { id: '186018', name: 'dbl-chat', artists: ['e2e'], album: '', duration: 30000, coverUrl: '', hlsUrl: '', source: 'netease' };
      wsSend({ type: 'song_search', roomId: ROOM_ID, userId: 2, username: 'owner', timestamp: Date.now(), data: { query: 'x', songs: [card] } });
      await page.waitFor(`document.body.innerText.includes('dbl-chat')`, '聊天里显示搜歌卡片');
      const plus = `document.querySelector('button[title="添加到房间歌单"]')`;
      await page.evaluate(`(() => { const b = ${plus}; b.click(); b.click(); })()`);
      await page.waitFor(`${plus}.disabled === true`, '加歌期间“+”禁用');
      await page.waitFor(`document.body.innerText.includes('已添加《dbl-chat》到房间歌单')`, '加入成功后提示');
      await page.waitFor(`${plus}.disabled === false`, '加完后“+”恢复');
      assert(adds('netease_186018') === 1, `聊天卡片点两次应只加一份，实际 ${adds('netease_186018')} 个请求`);

      // 窄屏下聊天与歌单是两个标签页：切到歌单，打开添加歌曲弹窗搜歌
      await page.evaluate(`[...document.querySelectorAll('button')].filter((b) => b.innerText.trim().startsWith('歌单')).forEach((b) => b.click())`);
      const addButton = `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '添加歌曲')`;
      await page.waitFor(`!!${addButton}`, '歌单的添加歌曲按钮');
      await page.evaluate(`${addButton}.click()`);
      const search = `document.querySelector('input[placeholder="搜索歌曲..."]')`;
      await page.waitFor(`!!${search}`, '打开添加歌曲弹窗');
      await page.evaluate(`${search}.focus()`);
      await page.send('Input.insertText', { text: 'dbl' });
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '搜索').click()`);
      const result = `[...document.querySelectorAll('button')].find((b) => b.innerText.includes('dbl-search'))`;
      await page.waitFor(`!!${result}`, '显示搜索结果');
      await page.evaluate(`(() => { const b = ${result}; b.click(); b.click(); })()`);
      await page.waitFor(`${result}?.disabled === true`, '加歌期间搜索结果禁用');
      await page.waitFor(`document.body.innerText.includes('已添加 "dbl-search"')`, '加入成功后提示');
      assert(adds('netease_777') === 1, `搜索结果点两次应只加一份，实际 ${adds('netease_777')} 个请求`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间聊天里点搜歌卡片播放：等播放结果再提示，放不了的歌只提示无法播放',
    async run({ chrome, app, wsMessages, wsSend }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      const card = (id, name) => ({ id, name, artists: ['e2e'], album: '', duration: 30000, coverUrl: '', hlsUrl: `/streams/netease/${id}/playlist.m3u8`, source: 'netease' });
      wsSend({ type: 'song_search', roomId: ROOM_ID, userId: 2, username: 'owner', timestamp: Date.now(), data: { query: 'cards', songs: [card('404', 'card-missing'), card('2', 'card-ok')] } });
      await page.waitFor(`document.body.innerText.includes('card-missing') && document.body.innerText.includes('card-ok')`, '聊天里显示两张搜歌卡片');
      const clickPlay = (i) => page.evaluate(`document.querySelectorAll('button[title="播放"]')[${i}].click()`);

      await clickPlay(0);
      await page.waitFor(`document.body.innerText.includes('无法播放《card-missing》')`, '放不了的歌提示无法播放');
      assert(!(await page.evaluate(`document.body.innerText.includes('开始播放: card-missing')`)), '放不了的歌不应提示开始播放');

      await clickPlay(1);
      await page.waitFor(`document.body.innerText.includes('开始播放: card-ok')`, '放得了的歌加载好后提示开始播放');
      // 播放器状态改动后防抖 50 ms 才写进 localStorage
      await page.waitFor(`${storedPlayer}?.currentTrack?.title === 'card-ok'`, '播放器的当前歌是 card-ok');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '进房后等服务端把连接注册进房间，再自动切到听歌模式（之前切换，服务端找不到这条连接，模式会丢）',
    async run({ chrome, app, wsSend, openSockets, holdRegistration }) {
      holdRegistration();
      const page = await enterRoom(chrome, app);
      await until(() => openSockets().some((path) => path.startsWith(`/ws/room/${ROOM_ID}`)), '连上房间的 WebSocket');
      await sleep(800);
      assert(postedModes(page).length === 0, `服务端注册连接之前不应切换模式，实际 ${JSON.stringify(postedModes(page))}`);
      assert(await page.evaluate(`!!document.querySelector('button[title="切换到一起听模式"]')`), '注册之前仍是聊天模式');

      wsSend(connectedMessage());
      await page.waitFor(`!!document.querySelector('button[title="切换到聊天模式"]')`, '注册之后自动切到听歌模式');
      assert(JSON.stringify(postedModes(page)) === '["listen"]', `应只经 HTTP 切换一次，实际 ${JSON.stringify(postedModes(page))}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间连接注册好后重新取在线成员与歌单；有人上线、离开时按服务端的成员信息更新列表',
    async run({ chrome, app, wsSend, holdRegistration }) {
      holdRegistration();
      // 服务端以连着的 WebSocket 算在线：加入后、连接注册前取到的房间信息里还没有自己
      const me = { userId: user.id, username: user.username, role: 'owner', mode: 'listen', canControl: true, joinedAt: 0 };
      let roomCalls = 0;
      const room = () => ({ id: ROOM_ID, name: 'e2e-room', ownerId: user.id, maxMembers: 10, status: 'active', members: roomCalls++ === 0 ? [] : [me] });
      const page = await enterRoom(chrome, app, { responses: [{ urlPattern: `*/api/rooms/${ROOM_ID}`, body: room }] });
      await page.waitFor(`document.body.innerText.includes('0 人在线')`, '加入时的在线成员里还没有自己');
      const playlistLoads = () => page.requests.filter((r) => r.url.endsWith(`/api/rooms/${ROOM_ID}/playlist`)).length;
      const loadsBefore = playlistLoads();

      wsSend(connectedMessage());
      await page.waitFor(`document.body.innerText.includes('1 人在线')`, '连接注册好后重新取到的在线成员里有自己');
      await until(() => playlistLoads() > loadsBefore, '连接注册好后重新取歌单', 5000);

      wsSend({ type: 'join', roomId: ROOM_ID, userId: 5, username: 'dj', timestamp: Date.now(), data: { userId: 5, username: 'dj', role: 'member', mode: 'listen', canControl: true, joinedAt: 1 } });
      await page.waitFor(`document.body.innerText.includes('2 人在线')`, 'dj 上线');
      await page.evaluate(`[...document.querySelectorAll('button')].filter((b) => b.innerText.trim().startsWith('成员')).forEach((b) => b.click())`);
      await page.waitFor(`!!document.querySelector('[title="有控制权限"]')`, '成员列表按服务端带来的成员信息显示 dj 有控制权限');
      // 列表里已有的人再次上线：以服务端这次带来的成员信息为准，不重复列出
      wsSend({ type: 'join', roomId: ROOM_ID, userId: 5, username: 'dj', timestamp: Date.now(), data: { userId: 5, username: 'dj', role: 'member', mode: 'chat', canControl: false, joinedAt: 1 } });
      await page.waitFor(
        `!document.querySelector('[title="有控制权限"]') && document.body.innerText.includes('2 人在线')`,
        'dj 再次上线后按新的成员信息显示、仍是 2 人在线',
      );
      wsSend({ type: 'leave', roomId: ROOM_ID, userId: 5, timestamp: Date.now() });
      await page.waitFor(`document.body.innerText.includes('1 人在线')`, 'dj 离开');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间连接注册好后取成员快照的期间有人上线、离开：快照到了以后这些变化不被盖掉',
    async run({ chrome, app, wsSend, holdRegistration }) {
      holdRegistration();
      const me = { userId: user.id, username: user.username, role: 'owner', mode: 'listen', canControl: true, joinedAt: 0 };
      const ghost = { userId: 7, username: 'ghost7', role: 'member', mode: 'chat', canControl: false, joinedAt: 1 };
      // 第二次取房间信息（连接注册好后的快照）晚 1.5 秒到；快照是服务端在请求到达时生成的：那时 ghost7 还在、dj 还没上线
      let roomCalls = 0;
      const room = () => ({ id: ROOM_ID, name: 'e2e-room', ownerId: user.id, maxMembers: 10, status: 'active', members: roomCalls++ === 0 ? [] : [me, ghost] });
      const page = await enterRoom(chrome, app, {
        responses: [{ urlPattern: `*/api/rooms/${ROOM_ID}`, body: room, delay: () => (roomCalls === 0 ? 0 : 1500) }],
      });
      await page.waitFor(`document.body.innerText.includes('0 人在线')`, '加入时的在线成员里还没有自己');
      await page.evaluate(`[...document.querySelectorAll('button')].filter((b) => b.innerText.trim().startsWith('成员')).forEach((b) => b.click())`);
      const roomLoads = () => page.requests.filter((r) => r.url.endsWith(`/api/rooms/${ROOM_ID}`)).length;
      const loadsBefore = roomLoads();

      wsSend(connectedMessage());
      await until(() => roomLoads() > loadsBefore, '连接注册好后去取成员快照', 5000);
      wsSend({ type: 'join', roomId: ROOM_ID, userId: 5, username: 'dj', timestamp: Date.now(), data: { userId: 5, username: 'dj', role: 'member', mode: 'chat', canControl: false, joinedAt: 2 } });
      wsSend({ type: 'leave', roomId: ROOM_ID, userId: 7, timestamp: Date.now() });
      await page.waitFor(
        `document.body.innerText.includes('2 人在线') && document.body.innerText.includes('dj') && !document.body.innerText.includes('ghost7')`,
        '快照到了以后：自己与 dj 在线，已经离开的 ghost7 不在列表里',
      );
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '旧版本保存的歌：刷新后按它的 hlsPlaylistUrl 恢复（旧版房间听众把本地歌标成了网易云）',
    async run({ chrome, app, backendLog }) {
      const legacy = { id: '3', neteaseId: 3, title: 'legacy-room-local', artist: 'e2e', album: '', coverArtPath: '', hlsPlaylistUrl: '/streams/3/playlist.m3u8', position: 0, source: 'netease' };
      const saved = { currentTrack: legacy, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [] };
      const since = backendLog.length;
      const page = await chrome.newPage({
        blockedUrls,
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`${storedPlayer}?.duration > 19`, '恢复本地歌 3（20 秒）');
      const streams = backendLog.slice(since).filter((r) => r.path.endsWith('/playlist.m3u8')).map((r) => r.path);
      assert(streams.every((path) => path === '/streams/3/playlist.m3u8'), `只应请求本地歌 3 的流，实际：${streams.join(', ')}`);
      const stored = await page.evaluate(`${storedPlayer}.currentTrack`);
      assert(stored.source === 'local' && !stored.neteaseId && !('hlsPlaylistUrl' in stored), `保存的歌应改写为本地歌 3、去掉地址字段：${JSON.stringify(stored)}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间被房主解散：不在房间页时也退出听歌模式、断开房间连接并提示',
    async run({ chrome, app, wsMessages, wsSend, openSockets }) {
      const personal = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: personal, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [personal] };
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false, saved });
      const inRoom = () => openSockets().some((path) => path.startsWith(`/ws/room/${ROOM_ID}`));
      assert(inRoom(), '进房后应连着房间的 WebSocket');
      // 离开房间页（单页内跳转，房间状态仍在）
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Library').click()`);
      await page.waitFor(`location.pathname === '${BASE}/music-library'`, '跳到曲库页');

      wsSend({ type: 'room_disband', data: { roomId: ROOM_ID } });
      await page.waitFor(`document.body.innerText.includes('房间已被房主解散')`, '提示房间已解散');
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s.currentTrack?.title === 'personal-long' && s.playlist.length === 1; })()`,
        '退出听歌模式，恢复个人播放列表',
      );
      await until(() => !inRoom(), '断开房间的 WebSocket', 5000);
      await sleep(3000); // 断线重连的首次延迟内不应重新连上
      assert(!inRoom(), `解散后又连回了房间：${openSockets().join(', ')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间连接意外断开：按退避自动重连，重连后只有一条连接',
    async run({ chrome, app, wsMessages, wsOpened, closeSockets, openSockets }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      const isRoom = (path) => path.startsWith(`/ws/room/${ROOM_ID}`);
      const open = () => openSockets().filter(isRoom).length;
      const opened = () => wsOpened.filter(isRoom).length;
      await until(() => open() === 1, '进房后连着一条房间连接');
      const before = opened();

      closeSockets(isRoom, { abrupt: true });
      // 首次重连在 1 秒（±10%）后
      await until(() => opened() === before + 1 && open() === 1, '断开后自动重连', 5000);
      await sleep(2500); // 重连上的连接不应再被断开重连
      assert(opened() === before + 1 && open() === 1, `重连后应稳定在一条连接：新开 ${opened() - before} 条，现有 ${open()} 条`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '房间连接心跳超时而链路已断（关闭握手完成不了）：不等关闭握手，立即按断开处理并重连',
    async run({ chrome, app, wsMessages, wsOpened, openSockets, stallSockets }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      const isRoom = (path) => path.startsWith(`/ws/room/${ROOM_ID}`);
      const opened = () => wsOpened.filter(isRoom).length;
      await until(() => openSockets().filter(isRoom).length === 1, '进房后连着一条房间连接');
      const before = opened();

      // 服务端不再应答心跳，也不回关闭帧：前端的 close() 等不到关闭握手完成
      stallSockets(isRoom);
      // 心跳每 20 秒一次，要 50 秒才判定超时：让页面的计时器快进 60 秒虚拟时间后停住，
      // 够超时（约 50 秒）加一次重连退避（1 秒），不够新连接再超时一次（约 101 秒）。
      // 浏览器的关闭握手超时不在页面里计时，仍按真实时间：旧实现要等它到点才触发 onclose 去重连
      await page.send('Emulation.setVirtualTimePolicy', { policy: 'advance', budget: 60000 });
      await until(() => opened() === before + 1, '心跳超时后立即重连', 5000);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '断线期间房间被解散：重连时服务端以 4404 关闭，退出房间并提示，不再重连',
    async run({ chrome, app, wsMessages, wsOpened, closeSockets, openSockets, holdRegistration }) {
      const personal = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: personal, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [personal] };
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false, saved });
      const isRoom = (path) => path.startsWith(`/ws/room/${ROOM_ID}`);
      const opened = () => wsOpened.filter(isRoom).length;
      await until(() => openSockets().filter(isRoom).length === 1, '进房后连着一条房间连接');
      const before = opened();

      // 与后端 WebSocketHandler 相同：成员记录还在，升级成功，Connect 发现房间已解散，不注册、以 4404 关闭
      holdRegistration();
      closeSockets(isRoom, { abrupt: true });
      await until(() => opened() === before + 1, '断开后自动重连', 5000);
      closeSockets(isRoom, { code: 4404 });

      await page.waitFor(`document.body.innerText.includes('房间已被房主解散')`, '提示房间已解散');
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s.currentTrack?.title === 'personal-long' && s.playlist.length === 1; })()`,
        '退出听歌模式，恢复个人播放列表',
      );
      await sleep(3000); // 首次重连在 1 秒后：收到 4404 后不应再连
      assert(opened() === before + 1, `收到 4404 后又重连了：新开 ${opened() - before} 条`);
      assert(!openSockets().some(isRoom), `收到 4404 后仍连着房间：${openSockets().join(', ')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '本页的房间连接被同一账号的新连接替换：不当作断线自动重连，提示在其他地方登录',
    async run({ chrome, app, wsMessages, wsSend, wsOpened, closeSockets, openSockets }) {
      const page = await openListeningRoom(chrome, app, wsMessages);
      const isRoom = (path) => path.startsWith(`/ws/room/${ROOM_ID}`);
      const opened = () => wsOpened.filter(isRoom).length;
      await until(() => openSockets().filter(isRoom).length === 1, '进房后连着一条房间连接');
      const before = opened();

      // 与后端 RoomHub.registerClient 相同：先通知被替换，再关闭连接
      wsSend({ type: 'connection_state', data: { state: 'disconnected', reason: 'replaced_by_new_connection' } });
      closeSockets(isRoom);
      await page.waitFor(`document.body.innerText.includes('您在其他地方登录')`, '提示在其他地方登录');
      await sleep(3000); // 首次重连在 1 秒后；两个标签页互相顶掉会在这里出现
      assert(opened() === before, `被替换后又连回了房间：新开 ${opened() - before} 条`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '聊天助手：回复与随后的歌曲卡片合成一条消息，各出现一次',
    async run({ chrome, app, wsSend, openSockets }) {
      const page = await openChat(chrome, app, openSockets);

      // 与后端 ChatHandler 的顺序相同：start、content…、songs、end
      const card = { id: '186016', name: '晴天-e2e', artists: ['周杰伦'], album: '叶惠美', duration: 269000, coverUrl: '', hlsUrl: '', source: 'netease' };
      wsSend({ type: 'start' });
      wsSend({ type: 'content', content: '给你找了一首' });
      wsSend({ type: 'songs', songs: [card] });
      wsSend({ type: 'end' });
      await page.waitFor(`document.body.innerText.includes('晴天-e2e')`, '歌曲卡片渲染');
      const count = (text) => page.evaluate(`document.body.innerText.split(${JSON.stringify(text)}).length - 1`);
      assert(await count('给你找了一首') === 1 && await count('晴天-e2e') === 1,
        `回复与卡片应各出现一次，实际 ${await count('给你找了一首')}、${await count('晴天-e2e')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '聊天助手的重试：收到 start 后仍显示等待提示，超时后点重试只发 {retry:true}，用户消息不多出一条',
    async run({ chrome, app, wsSend, wsMessages, openSockets }) {
      const since = wsMessages.length;
      const sent = () => wsMessages.slice(since).filter((m) => isChat(m.path)).map(({ path, ...m }) => JSON.stringify(m));
      const page = await openChat(chrome, app, openSockets);
      const input = `document.querySelector('textarea[placeholder="和小Q聊聊音乐吧..."]')`;
      await page.waitFor(`!!${input}`, '输入框渲染');
      await page.evaluate(`${input}.focus()`);
      await page.send('Input.insertText', { text: '来首稻香-e2e' });
      await page.evaluate(`${input}.parentElement.querySelector('button').click()`);
      await until(() => sent().length === 1, '发出这条消息');

      // 与后端 ChatHandler 相同：开始回复时先发 start，首段迟迟不到时依次发 slow、timeout
      wsSend({ type: 'start' });
      wsSend({ type: 'slow', content: 'AI正在思考中-e2e' });
      wsSend({ type: 'timeout', content: '响应时间较长-e2e' });
      const retry = `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '重试')`;
      await page.waitFor(`!!${retry} && document.body.innerText.includes('响应时间较长-e2e')`, '收到 start 之后仍显示等待提示与重试按钮');
      await page.evaluate(`${retry}.click()`);
      await until(() => sent().length === 2, '点重试发出一条请求');
      assert(sent()[1] === '{"retry":true}', `重试应只发 {"retry":true}，实际 ${sent()[1]}`);

      wsSend({ type: 'start' });
      wsSend({ type: 'content', content: '重试后的回复-e2e' });
      wsSend({ type: 'end' });
      await page.waitFor(`document.body.innerText.includes('重试后的回复-e2e') && !${input}.disabled`, '显示重试后的回复，输入框恢复可用');
      const count = (text) => page.evaluate(`document.body.innerText.split(${JSON.stringify(text)}).length - 1`);
      assert(await count('来首稻香-e2e') === 1 && await count('重试后的回复-e2e') === 1,
        `用户消息与回复应各出现一次，实际 ${await count('来首稻香-e2e')}、${await count('重试后的回复-e2e')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '聊天助手的歌曲卡片：是暂停中的当前歌时点播放继续，在放时按钮显示暂停、点它暂停',
    async run({ chrome, app, wsSend, openSockets }) {
      const current = { neteaseId: 2, title: 'room-netease', artist: 'e2e', position: 0 };
      const saved = { currentTrack: current, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [current] };
      const page = await openChat(chrome, app, openSockets, { saved });
      const card = { id: '2', name: 'room-netease', artists: ['e2e'], album: 'e2e', duration: 30000, coverUrl: '', hlsUrl: '', source: 'netease' };
      wsSend({ type: 'start' });
      wsSend({ type: 'content', content: '就是这首-e2e' });
      wsSend({ type: 'songs', songs: [card] });
      wsSend({ type: 'end' });
      const button = (title) => `document.querySelector('button[title="${title}"]')`;
      await page.waitFor(`!!${button('播放')}`, '暂停中的当前歌，卡片按钮是播放');
      await page.evaluate(`${button('播放')}.click()`);
      await page.waitFor(`${storedPlayer}.isPlaying && !!${button('暂停')}`, '继续播放，卡片按钮变成暂停');
      await page.evaluate(`${button('暂停')}.click()`);
      await page.waitFor(`!${storedPlayer}.isPlaying && !!${button('播放')}`, '点暂停后停下，按钮变回播放');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '离开聊天助手后不再连回聊天 WebSocket',
    async run({ chrome, app, wsOpened, openSockets }) {
      const before = wsOpened.filter(isChat).length;
      const page = await openChat(chrome, app, openSockets);

      await openLibraryInApp(page); // 聊天助手随 Bot 页卸载
      await until(() => !openSockets().some(isChat), '断开聊天 WebSocket', 5000);
      await sleep(4000); // 关闭触发的 onclose 曾在卸载之后执行，3 秒后按旧令牌重连
      const opened = wsOpened.filter(isChat).length - before;
      assert(opened === 1 && !openSockets().some(isChat), `离开后又连回了聊天：共连过 ${opened} 次，现有 ${openSockets().filter(isChat).length} 条`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '在房间里登出：断开房间连接，播放器恢复个人播放列表',
    async run({ chrome, app, wsMessages, openSockets }) {
      const personal = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: personal, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [personal] };
      const page = await openListeningRoom(chrome, app, wsMessages, { saved });
      const inRoom = () => openSockets().some((path) => path.startsWith(`/ws/room/${ROOM_ID}`));
      assert(inRoom(), '进房后应连着房间的 WebSocket');

      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Logout').click()`);
      await page.waitFor(`location.pathname === '${BASE}/login'`, '登出并跳到登录页');
      await until(() => !inRoom(), '断开房间的 WebSocket', 5000);
      // 下一个在这个标签页登录的账号拿到的是本账号进房前的个人状态，而不是房间的歌单或残留的听歌模式
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return !s.isPlaying && s.currentTrack?.title === 'personal-long' && s.playlist.length === 1; })()`,
        '恢复进房前的个人播放状态',
      );
      await sleep(3000);
      assert(!inRoom(), `登出后又连回了房间：${openSockets().join(', ')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '离开房间后点播放：从进房前的进度播放恢复出来的个人歌曲，而不是元素上残留的房间歌曲',
    async run({ chrome, app, wsMessages }) {
      const personal = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: personal, isPlaying: false, volume: 0.7, muted: false, currentTime: 7, duration: 0, playMode: 'sequential', playlist: [personal] };
      const page = await openListeningRoom(chrome, app, wsMessages, { saved });
      await page.evaluate(`[...document.querySelectorAll('[draggable]')].find((el) => el.innerText.includes('room-netease')).click()`);
      await page.waitFor(`(() => { const s = ${storedPlayer}; return s.isPlaying && s.currentTrack?.title === 'room-netease' && Math.round(s.duration) === 30; })()`, '播放房间歌曲（30 秒）');

      await page.evaluate(`document.querySelector('button[title="离开房间"]').click()`);
      await page.waitFor(`[...document.querySelectorAll('button')].some((b) => b.innerText.trim() === '暂时离开')`, '离开确认弹窗');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '暂时离开').click()`);
      await page.waitFor(`(() => { const s = ${storedPlayer}; return !s.isPlaying && s.currentTrack?.title === 'personal-long'; })()`, '恢复个人歌曲并暂停');
      await sleep(500); // 卸下房间歌曲后元素的重置事件（位置归 0、时长变 NaN）都已触发
      const restored = await page.evaluate(storedPlayer);
      assert(Math.abs(restored.currentTime - 7) < 0.01, `离开后应显示进房前的进度：第 ${restored.currentTime} 秒`);

      await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
      await page.waitFor(`${storedPlayer}.isPlaying`, '开始播放');
      await sleep(1500);
      const s = await page.evaluate(storedPlayer);
      assert(s.currentTrack?.title === 'personal-long' && Math.round(s.duration) === 20,
        `应播放个人歌曲（本地歌 3，20 秒），实际：${s.currentTrack?.title}，时长 ${s.duration}`);
      assert(s.currentTime > 7.5 && s.currentTime < 11, `应从进房前的第 7 秒继续，播放约 1.5 秒后的进度：${s.currentTime}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '听歌模式下刷新页面：恢复进房前的个人歌曲与进度，而不是房间放过的歌',
    async run({ chrome, app, wsMessages }) {
      const personal = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: personal, isPlaying: false, volume: 0.7, muted: false, currentTime: 7, duration: 0, playMode: 'sequential', playlist: [personal] };
      const page = await openListeningRoom(chrome, app, wsMessages, { saved });
      await page.evaluate(`[...document.querySelectorAll('[draggable]')].find((el) => el.innerText.includes('room-netease')).click()`);
      await page.waitFor(`(() => { const s = ${storedPlayer}; return s.isPlaying && s.currentTrack?.title === 'room-netease' && s.currentTime > 1; })()`, '播放房间歌曲');

      // 刷新后不在房间里：播放器恢复进房前的个人歌曲与进度（音源挂上后保存，时长是本地歌 3 的 20 秒）
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`(() => { const s = ${storedPlayer}; return s.currentTrack?.title === 'personal-long' && Math.round(s.duration) === 20; })()`, '恢复个人歌曲');
      const s = await page.evaluate(storedPlayer);
      assert(Math.abs(s.currentTime - 7) < 0.01 && !s.isPlaying, `应停在进房前的第 7 秒：第 ${s.currentTime} 秒，isPlaying=${s.isPlaying}`);
      assert(s.playlist.length === 1, `个人播放列表不变：${s.playlist.length} 首`);
      // 已不在房间里，快照用过即删：否则之后换了歌再刷新，又会恢复成这份旧快照
      assert(await page.evaluate(`localStorage.getItem('personalSnapshot') === null`), '恢复后应删除进房前的个人快照');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '听歌模式：切歌时切歌者处于暂停，只加载到切歌时的进度，不出声',
    async run({ chrome, app, wsMessages, wsSend, fixtureDelays }) {
      const path = '/streams/netease/2/playlist.m3u8';
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false });
      fixtureDelays.set(path, 800); // 加载比旧实现等待的 500 毫秒慢
      try {
        wsSend({
          type: 'song_change',
          data: { songId: '2', songName: 'room-netease', artist: 'e2e', cover: '', duration: 30000, hlsUrl: path, position: 4, isPlaying: false, changedBy: 2, changedByName: 'member', timestamp: Date.now() },
        });
        await page.waitFor(`(() => { const s = ${storedPlayer}; return s?.currentTrack?.title === 'room-netease' && Math.round(s.duration) === 30; })()`, '加载房间歌曲（30 秒）');
        await sleep(1500);
        const s = await page.evaluate(storedPlayer);
        assert(!s.isPlaying, '切歌者暂停时不应出声');
        assert(Math.abs(s.currentTime - 4) < 0.5, `应停在切歌时的第 4 秒，实际：${s.currentTime}`);
        // 加载已完成、元素停在第 4 秒：点播放立即从第 4 秒走起
        await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
        await page.waitFor(`${storedPlayer}.isPlaying`, '点播放后开始播放');
        await sleep(1500);
        const at = await page.evaluate(`${storedPlayer}.currentTime`); // 播放时每秒保存一次，可能滞后近 1 秒
        assert(at > 4.3 && at < 6.5, `应从第 4 秒继续，播放约 1.5 秒后的进度：${at}`);
        assert(!(await page.evaluate(`document.body.innerText.includes('无法播放')`)), '不应提示无法播放');
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      } finally {
        fixtureDelays.delete(path);
      }
    },
  },
  {
    name: '听歌模式：房主切歌后、歌还在加载时改变了播放状态，加载完以最新的状态为准',
    async run({ chrome, app, wsMessages, wsSend, fixtureDelays }) {
      const paths = ['/streams/netease/2/playlist.m3u8', '/streams/netease/4/playlist.m3u8'];
      const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false });
      paths.forEach((path) => fixtureDelays.set(path, 1500));
      const sync = (id, isPlaying) => wsSend({
        type: 'master_sync',
        data: { songId: id, songName: `netease-${id}`, artist: 'e2e', cover: '', duration: 0, position: 0, isPlaying, hlsUrl: `/streams/netease/${id}/playlist.m3u8`, serverTime: Date.now(), masterId: 2, masterName: 'owner' },
      });
      const loaded = (seconds) => `(() => { const s = ${storedPlayer}; return Math.round(s?.duration) === ${seconds}; })()`;
      try {
        // 房主点了一首歌：加载期间房主自己也是暂停的，先上报暂停，加载完开始播放后再上报播放
        sync('2', false);
        await sleep(500);
        sync('2', true);
        await page.waitFor(loaded(30), '加载完歌曲 2（30 秒）');
        await page.waitFor(`${storedPlayer}.isPlaying`, '按最新的播放状态出声', 1500);

        // 反过来：切到歌曲 4 时房主在播放，加载期间房主暂停了
        sync('4', true);
        await sleep(500);
        sync('4', false);
        await page.waitFor(loaded(5), '加载完歌曲 4（5 秒）');
        await sleep(1500);
        const s = await page.evaluate(storedPlayer);
        assert(!s.isPlaying, '房主在加载期间暂停了，加载完不应出声');
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      } finally {
        paths.forEach((path) => fixtureDelays.delete(path));
      }
    },
  },
  {
    name: '听歌模式：切歌加载期间切回聊天模式，迟到的加载不出声，个人歌曲的进度不被改写',
    async run({ chrome, app, wsMessages, wsSend, fixtureDelays, fixtureStatuses }) {
      const path = '/streams/netease/2/playlist.m3u8';
      const personalPath = '/streams/3/playlist.m3u8';
      const personal = { ...LOCAL_LONG, position: 0 };
      const saved = { currentTrack: personal, isPlaying: false, volume: 0.7, muted: false, currentTime: 7, duration: 0, playMode: 'sequential', playlist: [personal] };
      // 个人歌曲刷新后没恢复成功：元素上的 currentTime 是 0，第 7 秒只在播放器显示的进度里
      fixtureStatuses.set(personalPath, 404);
      fixtureDelays.set(path, 1500);
      try {
        const page = await openListeningRoom(chrome, app, wsMessages, { asOwner: false, saved });
        wsSend({
          type: 'song_change',
          data: { songId: '2', songName: 'room-netease', artist: 'e2e', cover: '', duration: 30000, hlsUrl: path, position: 0, isPlaying: true, changedBy: 2, changedByName: 'member', timestamp: Date.now() },
        });
        await page.waitFor(`${storedPlayer}?.currentTrack?.title === 'room-netease'`, '开始加载房间歌曲');
        await page.evaluate(`document.querySelector('button[title="切换到聊天模式"]').click()`);
        await page.waitFor(`${storedPlayer}.currentTrack?.title === 'personal-long'`, '切回聊天模式，恢复个人歌曲');
        await sleep(4500); // 越过房间歌曲的加载：探测与 playlist 请求各慢 1.5 秒
        const s = await page.evaluate(storedPlayer);
        assert(!s.isPlaying, '切回聊天模式后不应出声');
        assert(s.currentTrack?.title === 'personal-long' && Math.abs(s.currentTime - 7) < 0.01,
          `应停在个人歌曲的第 7 秒，实际：${s.currentTrack?.title}，第 ${s.currentTime} 秒`);
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      } finally {
        fixtureDelays.delete(path);
        fixtureStatuses.delete(personalPath);
      }
    },
  },
  {
    name: '播放列表：本地曲目与网易云歌曲 ID 相同时，高亮与删除只针对那一首；删的是当前歌时切到下一首',
    async run({ chrome, app }) {
      // 当前歌排在前面：顺序播放时删掉最后一首会停下，这里要看的是切到下一首
      const netease2 = { neteaseId: 2, title: 'netease-2', artist: 'e2e', position: 0 };
      const local2 = { trackId: 2, title: 'local-2', artist: 'e2e', position: 1 };
      const saved = { currentTrack: netease2, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [netease2, local2] };
      // 与服务端一样：删掉之后取回的列表里没有这首
      let removed = false;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{
          urlPattern: '*/api/playlist*',
          body: (url, method) => {
            if (method === 'DELETE') removed = true;
            return { playlist: removed ? [{ ...local2, position: 0 }] : [netease2, local2] };
          },
        }],
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`!!document.querySelector('button[aria-label="播放列表"]')`, '播放列表按钮出现');
      await page.evaluate(`document.querySelector('button[aria-label="播放列表"]').click()`);
      await page.waitFor(`document.querySelectorAll('[data-playlist-item]').length === 2`, '播放列表展开');
      const rows = `[...document.querySelectorAll('[data-playlist-item]')]`;
      const highlighted = await page.evaluate(`${rows}.filter((row) => row.classList.contains('border-cyber-primary')).map((row) => row.innerText.includes('netease-2') ? 'netease-2' : 'local-2')`);
      assert(JSON.stringify(highlighted) === '["netease-2"]', `只应高亮正在播放的网易云歌曲 2，实际：${JSON.stringify(highlighted)}`);

      await page.evaluate(`${rows}.find((row) => row.innerText.includes('netease-2')).querySelector('button[aria-label="从播放列表移除"]').click()`);
      await page.waitFor(`document.body.innerText.includes('已从播放列表移除')`, '提示已移除');
      const deletes = page.requests.filter((r) => r.method === 'DELETE').map((r) => r.url);
      assert(deletes.length === 1 && deletes[0].endsWith('/api/playlist?neteaseId=2'), `应只删除网易云歌曲 2，实际请求：${deletes.join(', ')}`);
      await page.waitFor(`${storedPlayer}.currentTrack?.title === 'local-2'`, '删的是当前歌，切到下一首');
      await page.close();
    },
  },
  {
    name: '曲库连着删两首：先发的播放列表重取晚到，也不会把删掉的歌放回播放列表（只采用最后一次取回的列表）',
    async run({ chrome, app }) {
      const lib3 = { trackId: 3, title: 'lib-3', artist: 'e2e' };
      const lib5 = { trackId: 5, title: 'lib-5', artist: 'e2e' };
      const netease4 = { neteaseId: 4, title: 'short-netease', artist: 'e2e' };
      const deleted = [];
      const alive = () => [lib3, lib5, netease4].filter((t) => !deleted.includes(t.trackId));
      const numbered = (tracks) => tracks.map((track, position) => ({ ...track, position }));
      // 与真实服务端一样按请求到达时的列表应答：delay 在请求到达时求值，在这里记下快照；
      // 删第一首后的那次重取晚 1.5 秒应答，body 按应答的先后取出对应的快照
      const pending = [];
      let gets = 0;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          {
            urlPattern: '*/api/tracks*',
            body: (url, method) => {
              if (method !== 'DELETE') return alive().filter((t) => t.trackId).map(({ trackId, title }) => ({ id: trackId, title, artist: 'e2e', source: 'local' }));
              deleted.push(Number(url.pathname.split('/').pop())); // 服务端同时把它从播放列表删掉（cache.PurgeFromPlaylist）
              return {};
            },
          },
          {
            urlPattern: '*/api/playlist',
            delay: () => {
              gets++;
              const wait = gets === 2 ? 1500 : 0; // 第 1 次是进页面时，第 2 次是删第一首之后
              pending.push({ snapshot: numbered(alive()), answerAt: Date.now() + wait });
              return wait;
            },
            body: () => {
              pending.sort((a, b) => a.answerAt - b.answerAt);
              return { playlist: pending.shift().snapshot };
            },
          },
        ],
        initScript: loggedIn('') + 'window.confirm = () => true;',
      });
      const storedTitles = `(JSON.parse(localStorage.getItem('playerState') || '{}').playlist || []).map((t) => t.title).join()`;
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`document.querySelectorAll('button[title="删除"]').length === 2 && ${storedTitles} === 'lib-3,lib-5,short-netease'`, '曲库两首、播放列表三首');
      await page.evaluate(`document.querySelector('button[title="删除"]').click()`);
      await until(() => gets === 2, '删第一首后重取播放列表');
      await page.waitFor(`document.querySelectorAll('button[title="删除"]').length === 1`, '曲库只剩一首');
      await page.evaluate(`document.querySelector('button[title="删除"]').click()`);
      await until(() => gets === 3 && pending.length === 0, '两次重取都已应答', 5000);
      await sleep(300);
      const titles = await page.evaluate(storedTitles);
      assert(deleted.join() === '3,5', `应删除曲目 3 与 5，实际 ${deleted.join()}`);
      assert(titles === 'short-netease', `播放列表应只剩 short-netease（最后一次取回的列表），实际 ${titles}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '播放列表：拖动排序后让服务端按来源与 ID 移这首歌；服务端失败时提示，并恢复成服务端的顺序',
    async run({ chrome, app }) {
      const long = { trackId: 3, title: 'personal-long', artist: 'e2e' };
      const netease2 = { neteaseId: 2, title: 'room-netease', artist: 'e2e' };
      const netease4 = { neteaseId: 4, title: 'short-netease', artist: 'e2e' };
      const numbered = (tracks) => tracks.map((track, position) => ({ ...track, position }));
      const openPanel = async (moveStatus) => {
        const moves = [];
        const calls = []; // 播放列表接口依次收到的请求方法（不含预检）
        const playlistStub = {
          urlPattern: '*/api/playlist*',
          status: (url, method) => (method === 'PUT' ? moveStatus : 200),
          body: (url, method) => {
            if (method !== 'OPTIONS') calls.push(method);
            if (method === 'PUT') moves.push(url.search);
            return method === 'GET' ? { playlist: numbered([long, netease2, netease4]) } : {};
          },
        };
        const saved = { currentTrack: long, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: numbered([long, netease2, netease4]) };
        const page = await chrome.newPage({
          blockedUrls,
          responses: [playlistStub],
          initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
        });
        await page.goto(`${app}${BASE}/music-library`);
        await page.waitFor(`!!document.querySelector('button[aria-label="播放列表"]')`, '播放列表按钮出现');
        await page.evaluate(`document.querySelector('button[aria-label="播放列表"]').click()`);
        await page.waitFor(`document.querySelectorAll('[data-playlist-item]').length === 3`, '播放列表展开');
        await until(() => calls.includes('GET'), '登录后取回播放列表');
        await sleep(300);
        // 把第 3 首（网易云歌曲 4）拖到第 1 首的位置
        await dragPlaylistRow(page, 2, 0);
        return { page, moves, calls };
      };
      // 读面板里的顺序：localStorage 里的播放器状态每秒才保存一次，会落后于界面
      const titles = ['personal-long', 'room-netease', 'short-netease'];
      const order = `[...document.querySelectorAll('[data-playlist-item]')].map((row) => ${JSON.stringify(titles)}.find((t) => row.innerText.includes(t))).join(',')`;

      const ok = await openPanel(200);
      await until(() => ok.moves.length > 0, '发出排序请求');
      assert(JSON.stringify(ok.moves) === JSON.stringify(['?neteaseId=4&position=0']), `应请求把网易云歌曲 4 移到位置 0，实际：${JSON.stringify(ok.moves)}`);
      await ok.page.waitFor(`${order} === 'short-netease,personal-long,room-netease'`, '面板里的列表按拖动后的顺序');
      await sleep(500);
      assert(await ok.page.evaluate(order) === 'short-netease,personal-long,room-netease', '成功后不应改回原来的顺序');
      assert(ok.page.exceptions.length === 0, `页面异常：${ok.page.exceptions.join('\n')}`);
      await ok.page.close();

      const failed = await openPanel(500);
      await failed.page.waitFor(`document.body.innerText.includes('调整播放列表顺序失败')`, '提示排序失败');
      await failed.page.waitFor(`${order} === 'personal-long,room-netease,short-netease'`, '恢复成服务端的顺序');
      const afterMove = failed.calls.slice(failed.calls.indexOf('PUT') + 1);
      assert(afterMove.includes('GET'), `排序失败后应重新取一次播放列表，实际请求：${failed.calls.join(', ')}`);
      assert(failed.page.exceptions.length === 0, `页面异常：${failed.page.exceptions.join('\n')}`);
      await failed.page.close();
    },
  },
  {
    name: '播放列表：连续拖动两次，第二次的请求等第一次应答后才发出',
    async run({ chrome, app }) {
      const netease2 = { neteaseId: 2, title: 'room-netease', artist: 'e2e', source: 'netease' };
      const netease4 = { neteaseId: 4, title: 'short-netease', artist: 'e2e', source: 'netease' };
      const tracks = [LOCAL_LONG, netease2, netease4];
      const arrivals = []; // 排序请求到达替身的时刻
      const playlistStub = {
        urlPattern: '*/api/playlist*',
        // 第一次排序请求晚 1.5 秒应答
        delay: (url, method) => {
          if (method !== 'PUT') return 0;
          arrivals.push({ search: url.search, at: Date.now() });
          return arrivals.length === 1 ? 1500 : 0;
        },
        body: (url, method) => (method === 'GET' ? { playlist: tracks.map((track, position) => ({ ...track, position })) } : {}),
      };
      const page = await openPlaylistAndClickFirst(chrome, app, tracks, { responses: [playlistStub] });
      // 两次移动交换先后结果不同：[网易云 4, 本地 3, 网易云 2] 再把网易云 2 移到最前，得到 [网易云 2, 网易云 4, 本地 3]
      await dragPlaylistRow(page, 2, 0);
      await dragPlaylistRow(page, 2, 0);
      await until(() => arrivals.length === 2, '两次排序请求都已到达', 5000);
      assert(
        JSON.stringify(arrivals.map((a) => a.search)) === JSON.stringify(['?neteaseId=4&position=0', '?neteaseId=2&position=0']),
        `应依次请求移动网易云 4、网易云 2，实际：${JSON.stringify(arrivals.map((a) => a.search))}`,
      );
      const gap = arrivals[1].at - arrivals[0].at;
      assert(gap >= 1400, `第二次排序请求应等第一次应答后再发（间隔至少 1.5 秒），实际间隔 ${gap}ms`);
      const titles = ['personal-long', 'room-netease', 'short-netease'];
      const order = await page.evaluate(`[...document.querySelectorAll('[data-playlist-item]')].map((row) => ${JSON.stringify(titles)}.find((t) => row.innerText.includes(t))).join(',')`);
      assert(order === 'room-netease,short-netease,personal-long', `面板里的顺序：${order}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '播放列表：拖动后当前歌放完，按拖动后的顺序接下一首，不重放当前歌',
    async run({ chrome, app, backendLog }) {
      const since = backendLog.length;
      const netease4 = { neteaseId: 4, title: 'short-netease', artist: 'e2e', source: 'netease' };
      const tracks = [LOCAL_SHORT, LOCAL_LONG, netease4];
      let fetched = false;
      const playlistStub = {
        urlPattern: '*/api/playlist*',
        body: (url, method) => {
          if (method !== 'GET') return {};
          fetched = true;
          return { playlist: tracks.map((track, position) => ({ ...track, position })) };
        },
      };
      const page = await openPlayingLocalTrack(chrome, app, tracks, { responses: [playlistStub] });
      await until(() => fetched, '登录后取回播放列表');
      // 正在放第 1 首（本地歌 1，3 秒）；把第 3 首拖到最前：[short-netease, room-local, personal-long]
      await dragPlaylistRow(page, 2, 0);
      // 当前歌开始播放时记下的位置是 0；按它找下一首会找到重新编号后位置 1 的自己，重放一遍
      await page.waitFor(`${storedPlayer}.currentTrack?.title === 'personal-long'`, '本地歌 1 放完后接拖动后排在它后面的本地歌 3', 10000)
        .catch(async (error) => {
          const s = await page.evaluate(storedPlayer);
          throw new Error(`${error.message}\n实际：${JSON.stringify({ title: s.currentTrack?.title, isPlaying: s.isPlaying, order: s.playlist.map((t) => t.title) })}`);
        });
      const loads = backendLog.slice(since).filter((r) => r.method === 'HEAD' && r.path === '/streams/1/playlist.m3u8');
      assert(loads.length === 1, `本地歌 1 只应加载一次（放完后不重放），实际 ${loads.length} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: 'Bot 页：加入播放列表经过服务端；已在列表里的歌按钮变为移除，点它从服务端移除；当前歌暂停时点播放继续播放，在放时按钮显示暂停、点它暂停',
    async run({ chrome, app }) {
      const search = { urlPattern: '*/api/netease/search*', body: { success: true, data: [{ id: 2, name: 'bot-song', artists: ['e2e'], album: 'e2e', duration: 30000 }] } };
      const openBotSearch = async (playlist, saved) => {
        const seed = saved ? `localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});` : '';
        const page = await chrome.newPage({
          blockedUrls,
          responses: [search, { urlPattern: '*/api/playlist/batch', body: { results: [{ added: true }] } }, { urlPattern: '*/api/playlist*', body: { playlist } }],
          initScript: loggedIn(seed),
        });
        await page.goto(`${app}${BASE}/bot`);
        const input = `document.querySelector('input[placeholder="输入 /netease [歌曲名称]..."]')`;
        await page.waitFor(`!!${input}`, '输入框渲染');
        await page.waitFor(`${storedPlayer}?.playlist?.length === ${playlist.length}`, '从服务端取回播放列表');
        await page.evaluate(`${input}.focus()`);
        await page.send('Input.insertText', { text: '/netease bot-song' });
        await page.evaluate(`${input}.form.requestSubmit()`);
        await page.waitFor(`!!document.querySelector('button[title="播放"]')`, '搜索结果出现');
        return page;
      };
      const playlistRequests = (page, method) => page.requests.filter((r) => r.method === method && r.url.includes('/api/playlist')).map((r) => r.url);

      const adding = await openBotSearch([]);
      await adding.evaluate(`document.querySelector('button[title="添加到播放列表"]').click()`);
      await adding.waitFor(`document.body.innerText.includes('《bot-song》已添加到播放列表')`, '提示已加入');
      const posts = playlistRequests(adding, 'POST');
      assert(posts.length === 1, `应只请求一次加入，实际：${posts.join(', ')}`);
      assert(adding.exceptions.length === 0, `页面异常：${adding.exceptions.join('\n')}`);
      await adding.close();

      const listed = { neteaseId: 2, title: 'bot-song', artist: 'e2e', position: 0 };
      const removing = await openBotSearch([listed]);
      const removeButton = `document.querySelector('button[title="从播放列表移除"]')`;
      await removing.waitFor(`${removeButton}?.getAttribute('aria-pressed') === 'true'`, '已在列表里的歌显示为移除');
      await removing.evaluate(`${removeButton}.click()`);
      await removing.waitFor(`document.body.innerText.includes('已从播放列表移除')`, '提示已移除');
      const deletes = playlistRequests(removing, 'DELETE');
      assert(deletes.length === 1 && deletes[0].endsWith('/api/playlist?neteaseId=2'), `应从服务端删除网易云歌曲 2，实际请求：${deletes.join(', ')}`);
      assert(removing.exceptions.length === 0, `页面异常：${removing.exceptions.join('\n')}`);
      await removing.close();

      // 这首歌是播放器里暂停着的当前歌（刷新后恢复）：点播放继续播放，而不是只提示"播放中"
      const saved = { currentTrack: listed, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [listed] };
      const resuming = await openBotSearch([listed], saved);
      await resuming.evaluate(`document.querySelector('button[title="播放"]').click()`);
      await resuming.waitFor(`${storedPlayer}.isPlaying && ${storedPlayer}.currentTrack?.title === 'bot-song'`, '继续播放当前歌');
      // 在放时点它会暂停：按钮如实显示成暂停（原来始终写着“播放”）
      await resuming.waitFor(`!!document.querySelector('button[title="暂停"]')`, '在放时按钮显示暂停');
      await resuming.evaluate(`document.querySelector('button[title="暂停"]').click()`);
      await resuming.waitFor(`!${storedPlayer}.isPlaying && !!document.querySelector('button[title="播放"]')`, '点暂停后停下，按钮变回播放');
      assert(resuming.exceptions.length === 0, `页面异常：${resuming.exceptions.join('\n')}`);
      await resuming.close();
    },
  },
  {
    name: '收藏页打开歌单详情失败（服务端回 500 纯文本）：提示获取详情失败而不是网络问题，“重试”重发详情请求、不重取歌单列表',
    async run({ chrome, app }) {
      const song = { id: 2, name: 'retry-detail-song', ar: [{ id: 1, name: 'e2e' }], al: { id: 1, name: 'e2e', picUrl: '' }, dt: 30000, alia: [] };
      const summary = { id: 78, name: '详情会失败的歌单', coverImgUrl: '', playCount: 0, description: '', trackCount: 1, updateTime: 0 };
      let detailCalls = 0;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/user/profile*', body: { success: true, data: { ...user, neteaseUID: '123' } } },
          { urlPattern: '*/api/netease/user/playlist*', body: { success: true, data: { playlist: [summary] } } },
          {
            urlPattern: '*/api/netease/playlist/detail*',
            // 第一次上游失败：与服务端一样回 500 纯文本（字符串 body 以 text/plain 应答）。夹具先取 body 再取 status，计数在 body 里加
            body: () => (++detailCalls === 1 ? 'Failed to fetch playlist detail' : { success: true, data: { playlist: { ...summary, createTime: 0, creator: { nickname: 'e2e' }, tracks: [song] } } }),
            status: () => (detailCalls === 1 ? 500 : 200),
          },
          { urlPattern: '*/api/netease/song/details*', body: { data: [] } },
          { urlPattern: '*/api/playlist*', body: { playlist: [] } },
        ],
        initScript: loggedIn(),
      });
      const fetched = (path) => page.requests.filter((r) => new URL(r.url).pathname === path).length;
      await page.goto(`${app}${BASE}/collections`);
      const card = `[...document.querySelectorAll('div.cursor-pointer')].find((el) => el.innerText.includes('详情会失败的歌单'))`;
      await page.waitFor(`!!${card}`, '显示收藏的歌单');
      await page.evaluate(`${card}.click()`);
      await page.waitFor(`document.body.innerText.includes('获取歌单详情失败')`, '详情失败时提示获取详情失败');
      assert(!(await page.evaluate(`document.body.innerText.includes('请检查网络连接')`)), '服务端回了 500，不应提示成网络问题');
      const lists = fetched('/api/netease/user/playlist');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '重试').click()`);
      await page.waitFor(`document.body.innerText.includes('retry-detail-song')`, '重试后打开歌单详情');
      assert(fetched('/api/netease/playlist/detail') === 2, `重试应重发详情请求，共 2 次，实际 ${fetched('/api/netease/playlist/detail')} 次`);
      assert(fetched('/api/netease/user/playlist') === lists, '重试详情不应重取歌单列表');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '收藏页打开歌单详情一直失败时，错误页可以“返回歌单列表”，不重取列表',
    async run({ chrome, app }) {
      const summary = { id: 79, name: '一直打不开的歌单', coverImgUrl: '', playCount: 0, description: '', trackCount: 1, updateTime: 0 };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/user/profile*', body: { success: true, data: { ...user, neteaseUID: '123' } } },
          { urlPattern: '*/api/netease/user/playlist*', body: { success: true, data: { playlist: [summary] } } },
          { urlPattern: '*/api/netease/playlist/detail*', status: 500, body: 'Failed to fetch playlist detail' },
          { urlPattern: '*/api/playlist*', body: { playlist: [] } },
        ],
        initScript: loggedIn(),
      });
      const fetched = (path) => page.requests.filter((r) => new URL(r.url).pathname === path).length;
      await page.goto(`${app}${BASE}/collections`);
      const card = `[...document.querySelectorAll('div.cursor-pointer')].find((el) => el.innerText.includes('一直打不开的歌单'))`;
      await page.waitFor(`!!${card}`, '显示收藏的歌单');
      const lists = fetched('/api/netease/user/playlist');
      await page.evaluate(`${card}.click()`);
      await page.waitFor(`document.body.innerText.includes('获取歌单详情失败')`, '详情失败');
      const back = `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '返回歌单列表')`;
      assert(await page.evaluate(`!!${back}`), '详情失败的错误页应有“返回歌单列表”');
      await page.evaluate(`${back}.click()`);
      await page.waitFor(`!!${card} && !document.body.innerText.includes('获取歌单详情失败')`, '回到歌单列表');
      assert(fetched('/api/netease/user/playlist') === lists, '返回列表不应重取歌单列表');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '收藏页“添加全部”：加入期间按钮禁用，再点不会再发一批；服务端说已在列表里的（added:false）算作已在列表中',
    async run({ chrome, app }) {
      const song = (id, name) => ({ id, name, ar: [{ id: 1, name: 'e2e' }], al: { id: 1, name: 'e2e', picUrl: '' }, dt: 30000, alia: [] });
      const summary = { id: 77, name: '收藏歌单-e2e', coverImgUrl: '', playCount: 0, description: '', trackCount: 2, updateTime: 0 };
      const detail = { ...summary, createTime: 0, creator: { nickname: 'e2e' }, tracks: [song(2, 'room-netease'), song(4, 'short-netease')] };
      // 替身后端：批量加入慢 300ms，好在期间再点一次；第二首（歌曲 4）别的标签页刚加过，服务端回 added: false
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/user/profile*', body: { success: true, data: { ...user, neteaseUID: '123' } } },
          { urlPattern: '*/api/netease/user/playlist*', body: { success: true, data: { playlist: [summary] } } },
          { urlPattern: '*/api/netease/playlist/detail*', body: { success: true, data: { playlist: detail } } },
          { urlPattern: '*/api/netease/song/details*', body: { data: [] } },
          { urlPattern: '*/api/playlist/batch', delay: 300, body: { results: [{ added: true }, { added: false }] } },
          { urlPattern: '*/api/playlist*', body: { playlist: [] } },
        ],
        initScript: loggedIn(),
      });
      await page.goto(`${app}${BASE}/collections`);
      const card = `[...document.querySelectorAll('div.cursor-pointer')].find((el) => el.innerText.includes('收藏歌单-e2e'))`;
      await page.waitFor(`!!${card}`, '显示收藏的歌单');
      await page.evaluate(`${card}.click()`);
      const addAll = `[...document.querySelectorAll('button')].find((b) => b.innerText.includes('添加全部到播放列表') || b.innerText.includes('正在添加'))`;
      await page.waitFor(`!!${addAll} && document.body.innerText.includes('short-netease')`, '打开歌单详情');

      await page.evaluate(`${addAll}.click()`);
      await page.waitFor(`${addAll}.disabled && ${addAll}.innerText.includes('正在添加')`, '加入期间按钮禁用');
      await page.evaluate(`${addAll}.click()`); // 原来没禁用：再点一次，每首各加两份
      await page.waitFor(`document.body.innerText.includes('已添加 1 首到播放列表，1 首已在列表中')`, '按服务端的结果提示：1 首新加，1 首已在列表中');
      await page.waitFor(`!${addAll}.disabled`, '加完后按钮恢复');
      const posts = page.requests.filter((r) => r.method === 'POST' && r.url.includes('/api/playlist')).map((r) => `${new URL(r.url).pathname} ${JSON.parse(r.postData).items?.map((item) => item.neteaseId).join()}`);
      assert(posts.join('|') === '/api/playlist/batch 2,4', `两首歌应在一个批量请求里加入、只请求一次，实际 ${posts.join(' | ')}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '收藏页打开 300 首的歌单：封面按需加载，不一次请求 300 张',
    async run({ chrome, app }) {
      const songs = Array.from({ length: 300 }, (_, i) => ({ id: 1000 + i, name: `lazy-${i}`, ar: [{ id: 1, name: 'e2e' }], al: { id: 1, name: 'e2e', picUrl: `http://cover.invalid/${1000 + i}.jpg` }, dt: 30000, alia: [] }));
      const summary = { id: 78, name: '大歌单-e2e', coverImgUrl: '', playCount: 0, description: '', trackCount: songs.length, updateTime: 0 };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/user/profile*', body: { success: true, data: { ...user, neteaseUID: '123' } } },
          { urlPattern: '*/api/netease/user/playlist*', body: { success: true, data: { playlist: [summary] } } },
          { urlPattern: '*/api/netease/playlist/detail*', body: { success: true, data: { playlist: { ...summary, createTime: 0, creator: { nickname: 'e2e' }, tracks: songs } } } },
          { urlPattern: '*/api/netease/song/details*', body: { data: [] } },
          { urlPattern: '*/api/playlist*', body: { playlist: [] } },
        ],
        initScript: loggedIn(),
      });
      await page.goto(`${app}${BASE}/collections`);
      const card = `[...document.querySelectorAll('div.cursor-pointer')].find((el) => el.innerText.includes('大歌单-e2e'))`;
      await page.waitFor(`!!${card}`, '显示收藏的歌单');
      await page.evaluate(`${card}.click()`);
      await page.waitFor(`document.body.innerText.includes('lazy-299')`, '打开歌单详情，300 首都列出');
      await sleep(1000);
      const covers = new Set(page.requests.filter((r) => r.url.startsWith('http://cover.invalid/')).map((r) => r.url)).size;
      // 视口只有几行：按需加载时只请求视口附近的（浏览器提前加载视口下方一两千像素内的）
      assert(covers > 0 && covers < 100, `只应请求视口附近的封面，实际 ${covers} 张`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '打开设置、资料、收藏页刷新资料：资料没变时不重取个人播放列表',
    async run({ chrome, app }) {
      const page = await chrome.newPage({
        blockedUrls,
        responses: [
          { urlPattern: '*/api/user/profile*', body: { success: true, data: user } },
          { urlPattern: '*/api/netease/user/playlist*', body: { success: true, data: { playlist: [] } } },
          { urlPattern: '*/api/playlist*', body: { playlist: [] } },
        ],
        initScript: loggedIn(),
      });
      const gets = (path) => page.requests.filter((r) => r.method === 'GET' && new URL(r.url).pathname === path).length;
      await page.goto(`${app}${BASE}/music-library`);
      await until(() => gets('/api/playlist') === 1, '登录后取一次个人播放列表');
      for (const path of ['settings', 'profile', 'collections']) {
        const before = gets('/api/user/profile');
        // 应用内跳转（与点导航栏一样），不整页重新加载
        await page.evaluate(`history.pushState({}, '', '${BASE}/${path}'); dispatchEvent(new PopStateEvent('popstate'))`);
        await until(() => gets('/api/user/profile') > before, `${path} 刷新资料`);
      }
      await sleep(500);
      assert(gets('/api/playlist') === 1, `资料没变不应重取个人播放列表，实际取了 ${gets('/api/playlist')} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '拖音量条：每改一次只渲染一遍（原来 setVolume 与 volumechange 各写一次，整棵树渲染两遍）',
    async run({ chrome, app }) {
      const track = { trackId: 3, title: 'personal-long', artist: 'e2e' };
      const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [track] };
      // 经 React DevTools 的入口数每次提交里真正渲染了的组件（生产构建同样在每次提交时调用 onCommitFiberRoot）。
      // 与 DevTools 一样：只往子节点链换过的地方走（没换的是整棵跳过的子树），组件带 PerformedWork（1）标志才是渲染过；
      // state 没变时 React 仍会调用一次 Provider 再放弃，这样的提交里没有组件渲染
      const countRenders = `
        window.__renderingCommits = 0;
        const rendered = (next, prev) => {
          let n = typeof next.type === 'function' && (next.flags & 1) ? 1 : 0;
          if (!prev || next.child !== prev.child) {
            for (let child = next.child; child; child = child.sibling) n += rendered(child, child.alternate);
          }
          return n;
        };
        window.__REACT_DEVTOOLS_GLOBAL_HOOK__ = {
          isDisabled: false, supportsFiber: true, renderers: new Map(),
          inject() { return 1; },
          onCommitFiberRoot(_, root) { if (rendered(root.current, root.current.alternate) > 0) window.__renderingCommits++; },
          onCommitFiberUnmount() {}, onPostCommitFiberRoot() {}, checkDCE() {},
        };`;
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/playlist*', body: { playlist: [{ ...track, position: 0 }] } }],
        initScript: countRenders + loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      const slider = `document.querySelector('input[type="range"][max="1"]')`;
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`!!${slider} && window.__renderingCommits > 0`, '音量条出现');
      await sleep(1000);
      const before = await page.evaluate('window.__renderingCommits');
      for (let i = 1; i <= 10; i++) {
        await page.evaluate(`(() => {
          const input = ${slider};
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(input, '${(0.7 - i * 0.05).toFixed(2)}');
          input.dispatchEvent(new Event('input', { bubbles: true }));
        })()`);
        await sleep(50);
      }
      await sleep(300);
      const renders = (await page.evaluate('window.__renderingCommits')) - before;
      const volume = await page.evaluate(`document.querySelector('audio')?.volume ?? ${storedPlayer}?.volume`);
      assert(Math.abs(volume - 0.2) < 1e-9, `音量应停在 0.2，实际 ${volume}`);
      assert(renders === 10, `改 10 次音量应渲染 10 遍，实际 ${renders} 遍`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '播放列表：点打乱后按服务端打乱后的顺序播放当前歌的下一首',
    async run({ chrome, app }) {
      const long = { trackId: 3, title: 'personal-long', artist: 'e2e' }; // 本地歌 3，20 秒
      const netease2 = { neteaseId: 2, title: 'room-netease', artist: 'e2e' }; // 30 秒
      const netease4 = { neteaseId: 4, title: 'short-netease', artist: 'e2e' }; // 5 秒
      const numbered = (tracks) => tracks.map((track, position) => ({ ...track, position }));
      const before = numbered([long, netease2, netease4]);
      const after = numbered([long, netease4, netease2]);
      // 替身后端：收到打乱请求之后，播放列表接口返回打乱后的顺序
      let shuffled = false;
      const playlistBody = (url) => {
        if (url.searchParams.get('shuffle') === 'true') {
          shuffled = true;
          return { message: 'Playlist shuffled successfully' };
        }
        return { playlist: shuffled ? after : before };
      };
      const saved = { currentTrack: before[0], isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: before };
      const page = await chrome.newPage({
        blockedUrls,
        responses: [{ urlPattern: '*/api/playlist*', body: playlistBody }],
        initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
      });
      await page.goto(`${app}${BASE}/music-library`);
      await page.waitFor(`!!document.querySelector('button[aria-label="播放列表"]')`, '播放列表按钮出现');
      await page.evaluate(`document.querySelector('button[aria-label="播放列表"]').click()`);
      await page.waitFor(`document.querySelectorAll('[data-playlist-item]').length === 3`, '播放列表展开');
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '打乱').click()`);
      await page.waitFor(
        `(() => { const s = ${storedPlayer}; return s.isPlaying && s.currentTrack?.title === 'short-netease' && Math.round(s.duration) === 5; })()`,
        '播放打乱后排在当前歌后面的网易云歌曲 4（5 秒）',
      );
      assert(shuffled, '应向服务端发出打乱请求');
      const order = await page.evaluate(`${storedPlayer}.playlist.map((t) => t.title).join(',')`);
      assert(order === 'personal-long,short-netease,room-netease', `播放器里的列表应换成打乱后的顺序，实际：${order}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '听歌模式下点添加全部：加进个人播放列表，不显示在播放器面板里，打乱不可用；离开房间后显示取回的最新列表',
    async run({ chrome, app, wsMessages }) {
      const long = { ...LOCAL_LONG, position: 0 };
      const short = { neteaseId: 4, title: 'short-netease', artist: 'e2e', position: 1 };
      // 替身后端：收到"添加全部"之后，播放列表多出一首
      let addedAll = false;
      const playlistBody = (url) => {
        if (url.pathname.endsWith('/api/playlist/all')) {
          addedAll = true;
          return { message: 'ok' };
        }
        return { playlist: addedAll ? [long, short] : [long] };
      };
      const saved = { currentTrack: long, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: [long] };
      const page = await openListeningRoom(chrome, app, wsMessages, { saved, responses: [{ urlPattern: '*/api/playlist*', body: playlistBody }] });
      await page.waitFor(`${storedPlayer}.currentTrack === null`, '个人歌曲让位给房间');

      const button = (text) => `[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === '${text}')`;
      await page.evaluate(`document.querySelector('button[aria-label="播放列表"]').click()`);
      await page.waitFor(`!!${button('添加全部')}`, '播放列表面板展开');
      await page.evaluate(`${button('添加全部')}.click()`);
      await until(() => addedAll, '发出添加全部');
      await sleep(800); // 取回播放列表
      const during = await page.evaluate(`({ rows: document.querySelectorAll('[data-playlist-item]').length, shuffleDisabled: ${button('打乱')}.disabled, notice: document.body.innerText.includes('听歌模式下播放跟随房间歌单') })`);
      assert(during.rows === 0 && during.shuffleDisabled && during.notice, `听歌模式下面板应只显示提示、不显示个人播放列表，打乱应不可用：${JSON.stringify(during)}`);

      await page.evaluate(`document.querySelector('button[title="离开房间"]').click()`);
      await page.waitFor(`!!${button('暂时离开')}`, '离开确认弹窗');
      await page.evaluate(`${button('暂时离开')}.click()`);
      // 面板里显示取回的最新列表（听歌模式期间不显示），当前歌恢复成进房前的
      const rows = `[...document.querySelectorAll('[data-playlist-item]')].map((row) => ['personal-long', 'short-netease'].find((t) => row.innerText.includes(t))).join(',')`;
      await page.waitFor(`${rows} === 'personal-long,short-netease'`, '离开房间后面板显示取回的最新列表');
      await page.waitFor(`${storedPlayer}.currentTrack?.title === 'personal-long'`, '离开房间后当前歌恢复成进房前的');
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '听歌模式下 Bot 页按个人播放列表判断歌在不在列表里；删掉与房间正在放的同一首歌，不切房间的歌',
    async run({ chrome, app, wsMessages, wsSend }) {
      const listed = { neteaseId: 2, title: 'bot-song', artist: 'e2e', position: 0 };
      let served = [listed, { ...LOCAL_LONG, position: 1 }];
      const responses = [
        { urlPattern: '*/api/netease/search*', body: { success: true, data: [{ id: 2, name: 'bot-song', artists: ['e2e'], album: 'e2e', duration: 30000 }] } },
        {
          urlPattern: '*/api/playlist*',
          body: (url, method) => {
            if (method === 'DELETE') served = served.filter((t) => t.neteaseId !== 2);
            return method === 'GET' ? { playlist: served } : {};
          },
        },
      ];
      const saved = { currentTrack: null, isPlaying: false, volume: 0.7, muted: false, currentTime: 0, duration: 0, playMode: 'sequential', playlist: served };
      const page = await openListeningRoom(chrome, app, wsMessages, { saved, responses });
      // 房间正在放网易云歌曲 2，它也在我的个人播放列表里
      wsSend({
        type: 'song_change',
        data: { songId: '2', songName: 'bot-song', artist: 'e2e', cover: '', duration: 30000, hlsUrl: '/streams/netease/2/playlist.m3u8', position: 0, isPlaying: true, changedBy: 2, changedByName: 'member', timestamp: Date.now() },
      });
      await page.waitFor(`${storedPlayer}?.currentTrack?.title === 'bot-song'`, '房间切到网易云歌曲 2');

      // 应用内切到 Bot 页，房间连接与听歌模式不断
      await page.evaluate(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim() === 'Bot').click()`);
      const input = `document.querySelector('input[placeholder="输入 /netease [歌曲名称]..."]')`;
      await page.waitFor(`!!${input}`, 'Bot 页渲染');
      await page.evaluate(`${input}.focus()`);
      await page.send('Input.insertText', { text: '/netease bot-song' });
      await page.evaluate(`${input}.form.requestSubmit()`);
      const removeButton = `document.querySelector('button[title="从播放列表移除"]')`;
      await page.waitFor(`${removeButton}?.getAttribute('aria-pressed') === 'true'`, '听歌模式下，个人播放列表里的歌显示为移除');

      const since = wsMessages.length;
      await page.evaluate(`${removeButton}.click()`);
      await page.waitFor(`document.body.innerText.includes('已从播放列表移除')`, '提示已移除');
      const deletes = page.requests.filter((r) => r.method === 'DELETE' && r.url.includes('/api/playlist')).map((r) => r.url);
      assert(deletes.length === 1 && deletes[0].endsWith('/api/playlist?neteaseId=2'), `应从个人播放列表删除网易云歌曲 2，实际请求：${deletes.join(', ')}`);
      await sleep(1500);
      const changes = sentOfType(wsMessages.slice(since), 'song_change');
      assert(changes.length === 0, `删个人播放列表里的歌不应切房间的歌，实际发出：${JSON.stringify(changes.map((m) => m.data.songId))}`);
      const title = await page.evaluate(`${storedPlayer}.currentTrack?.title`);
      assert(title === 'bot-song', `房间的歌应仍是网易云歌曲 2，实际：${title}`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: '流地址探测一直没有响应：超时后提示无法播放，之后点播放能重新加载',
    async run({ chrome, app, backendLog, fixtureDelays }) {
      const path = '/streams/3/playlist.m3u8';
      const track = { ...LOCAL_LONG };
      fixtureDelays.set(path, 60000); // 比探测超时（15 秒）长得多
      try {
        const page = await openPlaylistAndClickFirst(chrome, app, [track]);
        await page.waitFor(`document.body.innerText.includes('无法播放《${track.title}》')`, '探测超时后提示无法播放', 20000);
        fixtureDelays.delete(path);
        const since = backendLog.length;
        await page.evaluate(`document.querySelector('button[aria-label="播放"]').click()`);
        await page.waitFor(`(() => { const s = ${storedPlayer}; return s.isPlaying && Math.round(s.duration) === 20; })()`, '点播放后重新加载并播放');
        assert(backendLog.slice(since).some((r) => r.method === 'HEAD' && r.path === path), '点播放后应重新探测流地址');
        assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
        await page.close();
      } finally {
        fixtureDelays.delete(path);
      }
    },
  },
  {
    name: '流不存在的歌：提示无法播放，不留下未处理的异常',
    async run({ chrome, app, backendLog }) {
      const since = backendLog.length;
      const missing = { id: '404', title: 'missing-track', artist: 'e2e', source: 'local' };
      const page = await openPlaylistAndClickFirst(chrome, app, [missing]);
      await page.waitFor(`document.body.innerText.includes('无法播放《missing-track》')`, '弹出无法播放的提示');
      await sleep(500);
      const s = await page.evaluate(storedPlayer);
      assert(!s.isPlaying, '无法播放时 isPlaying 应为 false');
      const probes = backendLog.slice(since).filter((r) => r.path === '/streams/404/playlist.m3u8');
      assert(probes.length === 1, `应只探测一次流地址，实际 ${probes.length} 次`);
      assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
      await page.close();
    },
  },
  {
    name: 'HlsAttachment：从指定秒数起播',
    async run({ chrome, harness, fixtures }) {
      const result = await attachScenario({ chrome, harness, fixtures }, `
        const ok = await h.attach(audio, '${fixtures}/a/playlist.m3u8', 5);
        await new Promise((r) => audio.addEventListener('canplay', r, { once: true }));
        const startedAt = audio.currentTime;
        await audio.play();
        await new Promise((r) => setTimeout(r, 1000));
        return { ok, startedAt, now: audio.currentTime, duration: audio.duration };`);
      assert(result.ok === true, `attach 应返回 true：${JSON.stringify(result)}`);
      assert(Math.abs(result.startedAt - 5) < 0.5, `应从第 5 秒起播：${JSON.stringify(result)}`);
      assert(result.now > result.startedAt, `播放后进度应前进：${JSON.stringify(result)}`);
      assert(Math.round(result.duration) === 20, `应是 20 秒的夹具 A：${JSON.stringify(result)}`);
    },
  },
  {
    name: 'HlsAttachment：下载 hls.js 期间再次挂载，先发起的作废',
    async run({ chrome, harness, fixtures }) {
      const result = await attachScenario({ chrome, harness, fixtures }, `
        const [first, second] = await Promise.all([
          h.attach(audio, '${fixtures}/a/playlist.m3u8'),
          h.attach(audio, '${fixtures}/b/playlist.m3u8'),
        ]);
        await new Promise((r) => audio.addEventListener('loadedmetadata', r, { once: true }));
        return { first, second, duration: audio.duration };`);
      assert(result.first === false && result.second === true, `先发起的应作废：${JSON.stringify(result)}`);
      assert(Math.round(result.duration) === 30, `应播放 30 秒的夹具 B：${JSON.stringify(result)}`);
      assert(!result.requested.some((u) => u.includes('/a/')), `作废的 A 不应产生请求：${result.requested.join(', ')}`);
    },
  },
  {
    name: 'HlsAttachment：挂载完成前 detach，挂载作废',
    async run({ chrome, harness, fixtures }) {
      const result = await attachScenario({ chrome, harness, fixtures }, `
        const pending = h.attach(audio, '${fixtures}/a/playlist.m3u8');
        h.detach();
        const attached = await pending;
        await new Promise((r) => setTimeout(r, 1000));
        return { attached, readyState: audio.readyState };`);
      assert(result.attached === false, `detach 之后挂载应作废：${JSON.stringify(result)}`);
      assert(result.readyState === 0 && result.requested.length === 0, `元素不应加载任何音源：${JSON.stringify(result)}`);
    },
  },
];
const selected = tests.filter((test) => test.name.includes(process.env.E2E_ONLY ?? ''));
if (selected.length === 0) throw new Error(`E2E_ONLY=${process.env.E2E_ONLY} 没有匹配任何用例`);

// 已登录，停在曲库页。本站的 /streams 经 preview 代理到夹具服务，记在 backendLog 里。
async function openLoggedIn(chrome, app) {
  const page = await chrome.newPage({ blockedUrls, initScript: loggedIn() });
  await page.goto(`${app}${BASE}/music-library`);
  await page.waitFor(`!!document.querySelector('button[aria-label="播放"]')`, '曲库页渲染');
  return page;
}

// 模拟刷新：已登录，上次播放本地歌 3（20 秒）到第 7 秒；返回时恢复的音源已加载出元数据。
async function openResumedPlayer(chrome, app) {
  const track = { ...LOCAL_LONG, position: 0 };
  // duration 存为 0：恢复的音源加载出元数据后才写回真实时长，下面的等待才有意义
  const saved = { currentTrack: track, isPlaying: false, volume: 0.7, muted: false, currentTime: 7, duration: 0, playMode: 'sequential', playlist: [track] };
  const page = await chrome.newPage({
    blockedUrls,
    initScript: loggedIn(`localStorage.setItem('playerState', ${JSON.stringify(JSON.stringify(saved))});`),
  });
  await page.goto(`${app}${BASE}/music-library`);
  await page.waitFor(`!!document.querySelector('button[aria-label="播放"]')`, '播放按钮出现');
  // 等恢复路径把音源挂好（时长被写回即表示元数据已就绪），再像用户一样点播放
  await page.waitFor(`${storedPlayer}?.duration > 19`, '恢复的音源加载出元数据');
  return page;
}

// 在全新页面（hls.js 尚未下载）里驱动生产构建的 HlsAttachment；body 内可用 audio 与 h。
async function attachScenario({ chrome, harness, fixtures }, body) {
  const page = await chrome.newPage({ blockedUrls });
  await page.goto(`${harness}${BASE}/e2e/hls-harness.html`);
  await page.waitFor(`typeof window.HlsAttachment === 'function'`, 'harness 就绪');
  assert(!page.scripts().some(isHlsChunk), '场景开始前 hls.js 不应已下载');
  const value = await page.evaluate(`(async () => {
    const { HlsAttachment } = window;
    const audio = new Audio();
    const h = new HlsAttachment();
    ${body}
  })()`);
  assert(page.scripts().some(isHlsChunk), `场景应按需下载 hls.js，实际脚本：${page.scripts().join(', ')}`);
  value.requested = page.requests.filter((r) => r.url.startsWith(fixtures)).map((r) => r.url);
  assert(page.exceptions.length === 0, `页面异常：${page.exceptions.join('\n')}`);
  await page.close();
  return value;
}

async function main() {
  const tmp = makeTempDir();
  const cleanup = [() => removeDir(tmp)];
  let failed = 0;
  try {
    makeHlsFixtures(join(tmp, 'fixtures'), [
      { name: 'a', seconds: 20, frequency: 440 },
      { name: 'b', seconds: 30, frequency: 880 },
      // 与后端 model.StreamKey 相同的路径：应用里的相对流地址经 preview 代理到这里（生产环境是 nginx → 后端）
      { name: 'streams/1', seconds: 3, frequency: 660 },
      { name: 'streams/3', seconds: 20, frequency: 550 },
      { name: 'streams/netease/1', seconds: 5, frequency: 880 }, // 与本地歌 1 同号
      { name: 'streams/netease/3', seconds: 20, frequency: 330 }, // 与本地歌 3 同号
      { name: 'streams/netease/2', seconds: 30, frequency: 990 },
      { name: 'streams/netease/4', seconds: 5, frequency: 770 },
    ]);
    const fixtureServer = await serveStatic(join(tmp, 'fixtures'));
    cleanup.unshift(fixtureServer.close);
    const thirdPartyServer = await serveStatic(join(tmp, 'fixtures')); // 另一个源，充当第三方
    cleanup.unshift(thirdPartyServer.close);

    // 两份生产构建：应用本身（验证分块与首屏行为），以及只暴露 HlsAttachment 的 harness 入口
    const serveBuild = async (name, input, proxy) => {
      const outDir = join(tmp, name);
      // harness 入口不含 React，vite.config 里的 react-vendor 手动分块会是空块
      const onwarn = (warning, warn) => warning.message.includes('empty chunk') || warn(warning);
      await build({ root: webDir, logLevel: 'error', build: { outDir, emptyOutDir: true, rollupOptions: { onwarn, ...(input && { input }) } } });
      const server = await preview({ root: webDir, logLevel: 'silent', build: { outDir }, preview: { host: '127.0.0.1', port: 0, proxy } });
      // 代理的 WebSocket 由后端（夹具）先关闭时，代理不会结束浏览器一侧的连接（那一侧暂停读取，读不到 EOF），
      // httpServer.close 会一直等它；关闭前先断开所有升级过的连接
      const upgraded = new Set();
      server.httpServer.on('upgrade', (req, socket) => {
        upgraded.add(socket);
        socket.on('close', () => upgraded.delete(socket));
      });
      cleanup.unshift(() => new Promise((r) => {
        upgraded.forEach((socket) => socket.destroy());
        server.httpServer.close(r);
      }));
      return `http://127.0.0.1:${server.httpServer.address().port}`;
    };
    // 夹具服务器充当后端：/streams 的 HLS 文件、/ws 的房间 WebSocket，以及没被替身应答、也没被拦下的 /api 请求
    // （上传：XHR 的 upload.load 只在请求真的发出去时触发，CDP 拦截下不触发）
    const app = await serveBuild('app', undefined, {
      '/streams': { target: fixtureServer.origin },
      '/ws': { target: fixtureServer.origin, ws: true },
      '/api': { target: fixtureServer.origin },
    });
    const harness = await serveBuild('harness', join(webDir, 'e2e', 'hls-harness.html'));

    const chrome = await launchChrome(join(tmp, 'chrome'));
    cleanup.unshift(chrome.close);
    console.log(`Chrome ${chrome.product}`);

    const ctx = {
      chrome, app, harness,
      fixtures: fixtureServer.origin, backendLog: fixtureServer.requests, fixtureDelays: fixtureServer.delays, fixtureStatuses: fixtureServer.statuses,
      wsMessages: fixtureServer.wsMessages, wsSend: fixtureServer.send, openSockets: fixtureServer.openSockets,
      wsOpened: fixtureServer.wsOpened, closeSockets: fixtureServer.closeSockets, holdRegistration: fixtureServer.holdRegistration,
      stallSockets: fixtureServer.stallSockets,
      thirdParty: thirdPartyServer.origin, thirdPartyLog: thirdPartyServer.requests,
    };
    // 用例互不影响：关掉它打开的页面，断开它留下的夹具连接（如被 stallSockets 停住、关闭握手完成不了的）。
    // 原来靠各用例自己收尾，失败的用例走不到收尾，留下的连接让后面断言“只有一条房间连接”的用例跟着失败
    const resetAfterTest = async () => {
      try {
        await chrome.closePages();
      } finally {
        fixtureServer.closeSockets(() => true, { abrupt: true });
        await until(() => fixtureServer.openSockets().length === 0, '上一个用例的夹具连接全部断开');
      }
    };
    for (const test of selected) {
      const started = Date.now();
      const errors = [];
      await test.run(ctx).catch((error) => errors.push(error));
      // 收尾出错记在这个用例名下，照常跑后面的用例：原来异常逃出循环，后面的用例全不跑，也不打印汇总
      await resetAfterTest().catch((error) => errors.push(new Error(`用例之后的收尾失败：${error.message}`)));
      if (errors.length === 0) {
        console.log(`PASS  ${test.name}  (${Date.now() - started}ms)`);
        continue;
      }
      failed++;
      const message = errors.map(({ message }) => message).join('\n');
      console.log(`FAIL  ${test.name}\n      ${message.replaceAll('\n', '\n      ')}`);
    }
  } finally {
    // 收尾失败只报告：用例都已跑完，结果照常汇总。原来这里抛错时汇总打印不出来，进程以异常退出
    for (const step of cleanup) {
      try {
        await step();
      } catch (error) {
        console.error(`收尾失败（不影响测试结果）：${error.message}`);
      }
    }
  }
  console.log(failed ? `\n${failed}/${selected.length} 个测试失败` : `\n全部 ${selected.length} 个测试通过`);
  process.exit(failed ? 1 : 0);
}

await main();
