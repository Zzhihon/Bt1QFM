/**
 * 专辑与曲目字段的长度上限：tracks、albums 表的列宽（按字符计），与 server/text_fields.go 一致，超出时服务端回 400。
 * 输入框的 maxLength 按 UTF-16 码元计，emoji 这类字符算两个，只会比服务端更严
 */
export const MEDIA_FIELD_MAX_LENGTH = {
  text: 255, // 标题、歌手、专辑名
  genre: 100,
  // 专辑简介是 TEXT 列，服务端按字节限 65535：一个 UTF-16 码元最多编成 3 个 UTF-8 字节，21845 个码元一定放得下
  description: 21845,
} as const;
