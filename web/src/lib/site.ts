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

function escapeText(text: string): string {
  return text
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;');
}

function escapeAttr(text: string): string {
  return escapeText(text)
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

/**
 * 生成圆形/字标头像：有站点图标时叠加真实图片，加载失败自动移除图片，
 * 露出底下的首字兜底（不产生破图）。
 */
export function avatarHtml(
  name: string,
  iconUrl: string | null | undefined,
  className: string,
): string {
  const letter = escapeText(monogramOf(name));
  const icon = (iconUrl || '').trim();
  if (!icon) {
    return `<span class="${className}" aria-hidden="true">${letter}</span>`;
  }
  return `<span class="${className}" aria-hidden="true">${letter}<img src="${escapeAttr(icon)}" alt="" loading="lazy" referrerpolicy="no-referrer" onerror="this.remove()"></span>`;
}
