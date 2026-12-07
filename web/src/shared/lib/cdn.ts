/**
 * 按环境变量把媒体路径路由到独立的边缘 CDN 域名（vod / img）；未配置时保持同源相对/原址不变。
 * 注意保留原始 query 参数（如防盗链 ?prefix=...&exp=...&sign=...）。
 */
export function rewriteMediaUrl(rawUrl: string, kind: 'vod' | 'img'): string {
  if (!rawUrl) return rawUrl;
  const cdnBase =
    kind === 'vod' ? import.meta.env.VITE_VOD_CDN_BASE : import.meta.env.VITE_IMG_CDN_BASE;
  if (!cdnBase) return rawUrl;

  try {
    const cleanBase = cdnBase.replace(/\/+$/, '');
    const parsed = new URL(rawUrl, window.location.origin);
    if (rawUrl.startsWith(cleanBase)) return rawUrl;
    return `${cleanBase}${parsed.pathname}${parsed.search}`;
  } catch {
    return rawUrl;
  }
}
