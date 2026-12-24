// 后端返回的时间（RFC 3339 字符串，如用户的 createdAt）按浏览器的语言显示成日期；没有值时显示 N/A
export const formatDay = (value: string | null | undefined): string =>
  value ? new Date(value).toLocaleDateString() : 'N/A';
