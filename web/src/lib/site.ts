/** 从站点 URL 里取出可读的域名，用于卡片副标题。 */
export function hostOf(url: string | null | undefined): string {
  if (!url) return '';
  try {
    return new URL(url).hostname.replace(/^www\./, '');
  } catch {
    return url.replace(/^https?:\/\//, '').split('/')[0];
  }
}

/** 取名字首个字符作为卡片字标（中文取首字，英文取首字母）。 */
export function monogramOf(name: string): string {
  const trimmed = (name || '').trim();
  if (!trimmed) return '·';
  return Array.from(trimmed)[0]!.toUpperCase();
}
