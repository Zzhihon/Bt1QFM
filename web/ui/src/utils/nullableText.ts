import type { NullableText } from '../types';

/** 取出后端可为 NULL 的文字（两种形状见 NullableText）；NULL、空串与缺省都给 fallback */
export const nullableText = (value: NullableText | undefined, fallback = 'N/A'): string => {
  if (value === null || value === undefined) return fallback;
  if (typeof value === 'object') return (value.Valid && value.String) || fallback;
  return value || fallback;
};
