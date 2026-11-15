import type { APIRoute } from 'astro';
import { AI_CRAWLERS, absoluteUrl } from '../lib/seo.ts';

/**
 * /robots.txt —— 复用参考项目 src/robots.txt.njk 的 AI 爬虫白名单与注释结构。
 *
 * 两处按当前项目调整：
 * 1. 参考项目为每个爬虫写一组两行式规则；本站所有爬虫适用同一套规则，
 *    因此合并成一个多 User-agent 组（robots.txt 标准允许），避免把
 *    Disallow 重复 16 遍，也避免具名爬虫绕过规则。
 * 2. 只声明实际存在的产物（llms.txt / llms-full.txt），不指向本站没有的
 *    llms-ctx*.txt 或 Markdown 文章页——本站不转载正文，不生成这些文件。
 * 私有页不写 Disallow：被 Disallow 的页面爬虫读不到 noindex meta，反而可能
 *    以 URL 形式被索引；站内统一用 Layout 输出的 noindex 处理。
 */
export const prerender = true;

export const GET: APIRoute = () => {
  const lines: string[] = [
    '# 博客漫游 · AI 友好的 robots.txt',
    '# 参考: https://llmstxt.org',
    '',
    '# LLMs.txt - AI 内容索引（仅列出本站实际生成的两个版本）',
    `# 简要版: ${absoluteUrl('/llms.txt')}`,
    `# 完整版: ${absoluteUrl('/llms-full.txt')}`,
    '',
    '# 通用爬虫与下列 AI 爬虫共用同一套规则',
    'User-agent: *',
    ...AI_CRAWLERS.map((ua) => `User-agent: ${ua}`),
    'Allow: /',
    // /api/ 是同源 JSON 接口、/mock/ 是本地假数据：都不该被当作站点内容抓取。
    'Disallow: /api/',
    'Disallow: /mock/',
    '',
    `Sitemap: ${absoluteUrl('/sitemap.xml')}`,
    '',
  ];

  return new Response(lines.join('\n'), {
    headers: { 'Content-Type': 'text/plain; charset=utf-8' },
  });
};
