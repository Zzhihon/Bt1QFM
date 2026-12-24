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
} as const;
