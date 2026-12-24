import type { LyricResponse, ParsedLyricLine } from '../types';

// LRC 时间标签 [mm:ss.xx] 或 [mm:ss.xxx]。小数按位数换算：两位是百分之一秒，三位是毫秒。
// 不能一律乘 10：网易云很多歌词是三位小数，[00:12.570] 会成了 17.7 秒，行序也跟着乱
const LRC_TAG = /^\[(\d+):(\d+)(?:\.(\d+))?\]/;

const parseLrcLine = (line: string): { time: number; text: string } | null => {
  const tag = line.match(LRC_TAG);
  if (!tag) return null;
  const millis = Number((tag[3] ?? '').padEnd(3, '0').slice(0, 3));
  return { time: Number(tag[1]) * 60000 + Number(tag[2]) * 1000 + millis, text: line.slice(tag[0].length).trim() };
};

// 逐字歌词（yrc）一行：[开始毫秒,持续毫秒](字开始,字时长,0)字(…)字…。页面按行显示，只去掉逐字标记
const YRC_LINE = /^\[(\d+),(\d+)\](.*)$/;
const YRC_WORD_TAG = /\(\d+,\d+,\d+\)/g;

const parseLyricLine = (line: string): Omit<ParsedLyricLine, 'translation'> | null => {
  const yrc = line.match(YRC_LINE);
  if (yrc) return { time: Number(yrc[1]), duration: Number(yrc[2]), text: yrc[3].replace(YRC_WORD_TAG, '').trim() };
  const lrc = parseLrcLine(line);
  return lrc && { ...lrc, duration: 3000 }; // LRC 没有时长，默认 3 秒
};

/** 网易云歌词接口的响应换成按时间排好的行：优先逐字歌词（行时间更准），翻译按行的开始时间对上 */
export const parseLyrics = (data: LyricResponse): ParsedLyricLine[] => {
  const translations = new Map<number, string>();
  for (const line of (data.ytlrc?.lyric || data.tlyric?.lyric || '').split('\n')) {
    const parsed = parseLrcLine(line.trim());
    if (parsed?.text) translations.set(parsed.time, parsed.text);
  }
  const lines: ParsedLyricLine[] = [];
  for (const line of (data.yrc?.lyric || data.lrc?.lyric || '').split('\n')) {
    const parsed = parseLyricLine(line.trim());
    if (parsed?.text) lines.push({ ...parsed, translation: translations.get(parsed.time) });
  }
  return lines.sort((a, b) => a.time - b.time);
};
