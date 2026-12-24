import { ApiResponse } from './types';
import type { Announcement, CreateAnnouncementRequest } from '../types/announcement';

// request 是公告接口的唯一请求方式。服务端成功与失败都回 {success, message?, data?}（server/announcement_handler.go），
// 失败时把服务端的 message（如“需要管理员权限”“标题不能为空”）作为错误抛出。
// 原来六个函数各写一遍 fetch，失败时只抛 “HTTP 403: Forbidden”，更新公告还另有一套把错误包成返回值的写法
async function request<T>(path: string, method: string, body?: unknown): Promise<ApiResponse<T>> {
  const response = await fetch(`/api/announcements${path}`, {
    method,
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const result = (await response.json().catch(() => null)) as ApiResponse<T> | null;
  if (!response.ok || !result) {
    throw new Error(result?.message || `公告接口请求失败：HTTP ${response.status}`);
  }
  return result;
}

export const announcementApi = {
  getAnnouncements: () => request<Announcement[]>('', 'GET'),
  markAsRead: (id: string) => request<void>(`/${id}/read`, 'PUT'),
  // 以下为管理员操作
  createAnnouncement: (data: CreateAnnouncementRequest) => request<Announcement>('', 'POST', data),
  updateAnnouncement: (id: string, data: CreateAnnouncementRequest) => request<Announcement>(`/${id}`, 'PUT', data),
  deleteAnnouncement: (id: string) => request<void>(`/${id}`, 'DELETE'),
  getStats: () => request<any>('/stats', 'GET'),
};
