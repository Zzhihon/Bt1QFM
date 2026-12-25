import type { NullableText } from '../types';
import { nullableText } from './nullableText';

/**
 * 用户资料各字段的长度上限：users 表的列宽（按字符计），与 server/user_fields.go 一致，超出时服务端回 400。
 * 输入框的 maxLength 按 UTF-16 码元计，emoji 这类字符算两个，只会比服务端更严
 */
export const USER_FIELD_MAX_LENGTH = {
  username: 100,
  email: 255,
  phone: 20,
  neteaseUsername: 255,
  neteaseUID: 64,
  // bcrypt 只收 72 字节（服务端超过回 400）。这里按字符数限制，非 ASCII 的密码仍可能超出
  password: 72,
} as const;

/**
 * 是否绑定了网易云账号：网易云用户名、UID 有一个就算（收藏页按 UID 取歌单，只有用户名时先按昵称查出 UID）。
 * 设置页、个人资料页、收藏页共用这一条：原来设置页只看用户名，只填了 UID 的用户在那里显示“还未绑定”
 */
export const isNeteaseBound = (user: { neteaseUsername?: NullableText; neteaseUID?: NullableText } | null | undefined): boolean =>
  Boolean(user && (nullableText(user.neteaseUsername, '') || nullableText(user.neteaseUID, '')));
