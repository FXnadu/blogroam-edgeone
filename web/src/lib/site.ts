/** 从站点 URL 里取出可读的域名，用于卡片副标题。 */
export function hostOf(url: string | null | undefined): string {
  if (!url) return '';
  try {
    return new URL(url).hostname.replace(/^www\./, '');
  } catch {
    return url.replace(/^https?:\/\//, '').split('/')[0];
  }
}

/** 博客主页路径：优先用公开编号（类 QQ 号），未分配时回落到内部 id。 */
export function blogPath(id: string, no: number | null | undefined): string {
  return `/blogs/${encodeURIComponent(String(no ?? id))}`;
}

/** 取名字首个字符作为卡片字标（中文取首字，英文取首字母）。 */
export function monogramOf(name: string): string {
  const trimmed = (name || '').trim();
  if (!trimmed) return '·';
  return Array.from(trimmed)[0]!.toUpperCase();
}

/**
 * 文本位与属性位共用的 HTML 转义（X-04 S-05）。
 *
 * 除 & < > 外必须转义双引号和单引号：早期各岛屿用
 * `div.textContent → div.innerHTML` 的实现只转 & < >，放进
 * href="${...}" 时攻击者可用一个引号越界注入事件属性。
 * 文本位多转义引号无害（浏览器解析后仍显示原字符）。
 */
export function escapeHtml(value: unknown): string {
  return String(value ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

/**
 * 外链白名单：只放行绝对 http(s) URL，并拒绝引号 / 尖括号 / 空白等
 * 会破坏 HTML 属性或构成 javascript: 伪协议的形态。不合格返回空串，
 * 调用方应降级为 '#'，绝不把不可信字符串直接写进 href。
 */
export function safeHttpUrl(value: unknown): string {
  const raw = String(value ?? '').trim();
  if (!raw || /["'<>`\s]/.test(raw)) return '';
  try {
    const u = new URL(raw);
    return u.protocol === 'http:' || u.protocol === 'https:' ? u.href : '';
  } catch {
    return '';
  }
}

/**
 * 账号头像内容（F-04 v0.9）：有外链头像时叠加真实图片，加载失败自动移除，
 * 露出底下的首字兜底。返回的 HTML 可直接放进 .account-avatar / .mine-avatar
 * 等容器（容器负责裁剪与定位），外链只放行绝对 http(s)。
 */
export function avatarContentHtml(name: string, avatarUrl: string | null | undefined): string {
  const letter = escapeHtml(monogramOf(name));
  const src = safeHttpUrl(avatarUrl);
  if (!src) return letter;
  return `<img src="${escapeHtml(src)}" alt="" loading="lazy" referrerpolicy="no-referrer" onerror="this.remove()">${letter}`;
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
  const letter = escapeHtml(monogramOf(name));
  // 图标 URL 来自外部 feed：只放行绝对 http(s)，挡掉 javascript: / data:
  // 伪协议与带引号的属性注入（内网地址由后端 SSRF Guard 拦截）。
  const icon = safeHttpUrl(iconUrl);
  if (!icon) {
    return `<span class="${className}" aria-hidden="true">${letter}</span>`;
  }
  return `<span class="${className}" aria-hidden="true">${letter}<img src="${escapeHtml(icon)}" alt="" loading="lazy" referrerpolicy="no-referrer" onerror="this.remove()"></span>`;
}
