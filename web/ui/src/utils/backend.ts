// 后端地址：部署时由 /config/env-config.js 注入 window.__ENV__（运行时可改，不必重新构建），
// 否则取构建时的 VITE_BACKEND_URL，开发默认本机。
export const getBackendUrl = (): string =>
  window.__ENV__?.BACKEND_URL || import.meta.env.VITE_BACKEND_URL || 'http://localhost:8080';
