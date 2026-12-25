import React, { useCallback, useState } from 'react';
import type { Track } from '../types';
import { usePlayer } from '../contexts/PlayerContext';
import { useRoom } from '../contexts/RoomContext';
import { useToast } from '../contexts/ToastContext';
import { useStableCallback } from './useStableCallback';

type ItemId = string | number;

interface Options<T> {
  /** 当前列表里可以选的歌 */
  items: T[];
  idOf: (item: T) => ItemId;
  toTrack: (item: T) => Track;
}

/**
 * 列表页的多选与“加到…”菜单（曲库页与收藏页共用）：选择模式、勾选、全选，
 * 单首或选中的几首加入个人播放列表或某个房间的歌单。
 * 原来两页各写一份这七个处理函数：收藏页单首添加在 addToPlaylist 自己的提示之后又提示一次“已添加”，
 * 两页的批量添加都按选中数提示、不看实际结果，每首歌各发三个请求、各弹一个提示
 */
export function useSelectAndAdd<T>({ items, idOf, toTrack }: Options<T>) {
  const { addTracksToPlaylist } = usePlayer();
  const { addSongToRoom } = useRoom();
  const { addToast } = useToast();

  const [isSelectMode, setIsSelectMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<Set<ItemId>>(new Set());
  // 菜单打开时要加的歌：单首（点某一行的加号）或 null（批量，加选中的）
  const [menu, setMenu] = useState<{ anchor: HTMLElement; single: T | null } | null>(null);
  // 正在逐首加入房间歌单时的进度。期间批量“添加”按钮禁用、显示进度：原来菜单一关就没有任何反馈，
  // 再点一次就把这批再加一份（房间歌单不查重）
  const [roomProgress, setRoomProgress] = useState<{ done: number; total: number } | null>(null);

  const selectedItems = items.filter(item => selectedIds.has(idOf(item)));
  const allSelected = items.length > 0 && selectedItems.length === items.length;

  const exitSelectMode = useCallback(() => {
    setIsSelectMode(false);
    setSelectedIds(new Set());
  }, []);

  const toggleSelectMode = () => (isSelectMode ? exitSelectMode() : setIsSelectMode(true));

  // toggleSelected、openAddMenu 身份不变：列表行是 memo 组件，可以直接交给它们
  const toggleSelected = useStableCallback((item: T) => {
    const id = idOf(item);
    setSelectedIds(prev => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  });

  const toggleSelectAll = () => setSelectedIds(allSelected ? new Set() : new Set(items.map(idOf)));

  const openAddMenu = useCallback((e: React.MouseEvent<HTMLElement>, item: T) => {
    e.stopPropagation();
    setMenu({ anchor: e.currentTarget, single: item });
  }, []);

  const openBatchAddMenu = (e: React.MouseEvent<HTMLElement>) => {
    e.stopPropagation();
    if (roomProgress) return;
    setMenu({ anchor: e.currentTarget, single: null });
  };

  const targets = menu?.single ? [menu.single] : selectedItems;

  // 批量添加完退出选择模式；单首添加不影响选择
  const finish = () => {
    if (!menu?.single) exitSelectMode();
  };

  const addToPersonal = async () => {
    await addTracksToPlaylist(targets.map(toTrack));
    finish();
  };

  // 逐首加入房间歌单（服务端没有批量接口），按实际结果提示一次
  const addToRoom = async (roomId: string) => {
    let added = 0;
    setRoomProgress({ done: 0, total: targets.length });
    try {
      for (const [index, item] of targets.entries()) {
        if (await addSongToRoom(roomId, toTrack(item))) added++;
        setRoomProgress({ done: index + 1, total: targets.length });
      }
    } finally {
      setRoomProgress(null);
    }
    const failed = targets.length - added;
    addToast(added
      ? { message: failed ? `已添加 ${added} 首到房间，${failed} 首失败` : `已添加 ${added} 首歌曲到房间`, type: failed ? 'warning' : 'success', duration: 3000 }
      : { message: '添加歌曲失败', type: 'error', duration: 3000 });
    finish();
  };

  /** 交给 AddToTargetMenu 的属性 */
  const menuProps = {
    isOpen: menu !== null,
    onClose: () => setMenu(null),
    onAddToPersonal: addToPersonal,
    onAddToRoom: addToRoom,
    anchorEl: menu?.anchor ?? null,
    track: menu?.single ? toTrack(menu.single) : undefined,
    tracks: menu && !menu.single ? selectedItems.map(toTrack) : undefined,
  };

  return {
    isSelectMode,
    toggleSelectMode,
    exitSelectMode,
    isSelected: (item: T) => selectedIds.has(idOf(item)),
    toggleSelected,
    selectedItems,
    allSelected,
    toggleSelectAll,
    openAddMenu,
    openBatchAddMenu,
    roomProgress,
    menuProps,
  };
}
