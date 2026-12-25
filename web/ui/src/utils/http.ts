// 失败响应里能给人看的那句话。服务端用 http.Error 回错误，是 text/plain 的一句固定文案；
// 别的不是：后端重启时 nginx 回的 502/504 是一整页 HTML，原来原样显示在提示和表单里
export async function responseErrorMessage(response: Response, fallback: string): Promise<string> {
  if (!response.headers.get('Content-Type')?.startsWith('text/plain')) return fallback;
  const text = await response.text().catch(() => '');
  return text.trim() || fallback;
}
