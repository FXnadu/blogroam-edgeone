import type { APIRoute } from 'astro';
import { absoluteUrl, publicPages } from '../lib/seo.ts';

/**
 * /sitemap.xml —— 对应参考项目 src/sitemap.xml.njk（collections.sitemapEntries）。
 *
 * 当前项目没有构建期文章集合，页面清单改由 lib/seo.ts 的 SITE_PAGES 提供；
 * 只有 indexable 的页面进站点地图，登录 / 账号 / 关注 / 后台等私有页自动排除。
 * 不写 lastmod：静态外壳没有可信的逐页修改时间，编造日期反而误导抓取。
 * 博客详情页 /blogs/{id} 由运行时 API 决定 id，静态构建无法枚举，故不列出。
 */
export const prerender = true;

function escapeXml(value: string): string {
  return value
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&apos;');
}

export const GET: APIRoute = () => {
  const entries = publicPages()
    .map((page) => `  <url>\n    <loc>${escapeXml(absoluteUrl(page.path))}</loc>\n  </url>`)
    .join('\n');

  const xml = [
    '<?xml version="1.0" encoding="UTF-8"?>',
    '<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">',
    entries,
    '</urlset>',
    '',
  ].join('\n');

  return new Response(xml, {
    headers: { 'Content-Type': 'application/xml; charset=utf-8' },
  });
};
