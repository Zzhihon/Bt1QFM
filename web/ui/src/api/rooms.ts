import type { UserRoomInfo } from '../types';

/** 我加入的房间（房间页的列表与“添加到聊天室”菜单共用）；请求失败时抛出 */
export async function fetchMyRooms(): Promise<UserRoomInfo[]> {
  const response = await fetch('/api/rooms/my');
  if (!response.ok) throw new Error(`获取我的房间失败：HTTP ${response.status}`);
  const rooms = await response.json();
  return Array.isArray(rooms) ? rooms : [];
}
