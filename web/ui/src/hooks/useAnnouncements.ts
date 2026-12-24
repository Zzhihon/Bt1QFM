import { useCallback, useEffect, useState } from 'react';
import type { Announcement } from '../types/announcement';
import { announcementApi } from '../api/announcement';

export interface AnnouncementsState {
  announcements: Announcement[];
  loading: boolean;
  unreadCount: number;
  /** 重新取一次列表（打开下拉时调用） */
  reload: () => Promise<void>;
  /** 把这些公告标为已读：服务端确认后改本地，铃铛的未读数随即更新 */
  markRead: (ids: string[]) => Promise<void>;
}

/**
 * 公告列表与已读状态只有这一份，由 Navbar 持有，交给铃铛（桌面与手机菜单各一个）和公告弹窗。
 * 原来每个铃铛各存一份，弹窗自己调接口标已读、再通知 Navbar（只打日志）：在弹窗里点“我知道了”后铃铛的未读数不变，
 * 直到重新打开下拉。enabled 为 false（未登录）时不请求，列表为空
 */
export function useAnnouncements(enabled: boolean): AnnouncementsState {
  const [announcements, setAnnouncements] = useState<Announcement[]>([]);
  const [loading, setLoading] = useState(false);

  const reload = useCallback(async () => {
    setLoading(true);
    try {
      const response = await announcementApi.getAnnouncements();
      if (response.success) setAnnouncements(response.data ?? []);
    } catch (error) {
      console.error('加载公告失败:', error);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    if (enabled) {
      reload();
    } else {
      setAnnouncements([]);
    }
  }, [enabled, reload]);

  const markRead = useCallback(async (ids: string[]) => {
    try {
      await Promise.all(ids.map(id => announcementApi.markAsRead(id)));
      const read = new Set(ids);
      setAnnouncements(prev => prev.map(a => (read.has(a.id) ? { ...a, isRead: true } : a)));
    } catch (error) {
      console.error('标记公告已读失败:', error);
    }
  }, []);

  const unreadCount = announcements.filter(a => !a.isRead).length;
  return { announcements, loading, unreadCount, reload, markRead };
}
