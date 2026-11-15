import type { APIRoute } from 'astro';
import {
  SITE,
  SITE_FACTS,
  SITE_PAGES,
  SITE_URL,
  absoluteUrl,
} from '../lib/seo.ts';

/**
 * /llms.txt —— 遵循 llmstxt.org 规范，沿用参考项目 src/llms.txt.njk 的
 * 「H1 + blockquote + 粗体站点元信息 + H2 链接分组 + Optional」结构。
 *
 * 范围调整：参考项目按主题分组列出自己的原创文章；本站不转载正文、站内没有
 * 文章页，因此不列文章清单，改为把「是什么 / 不是什么 / 版权边界 / 引用规范」
 * 写成显式的关键事实。这是 GEO 里最重要的一层：避免 AI 把本站误当作文章来源。
 */
export const prerender = true;

function bullets(items: readonly string[]): string {
  return items.map((item) => `- ${item}`).join('\n');
}

function pageLinks(group: 'core' | 'policy'): string {
  return SITE_PAGES.filter((page) => page.llmGroup === group)
    .map((page) => `- [${page.name}](${absoluteUrl(page.path)}): ${page.summary}`)
    .join('\n');
}

export const GET: APIRoute = () => {
  const siteLine = SITE_URL || '正式地址待部署注入（本地预览使用相对路径）';

  const lines = [
    `# ${SITE.name}（${SITE.alternateName}）`,
    '',
    `> ${SITE.description}`,
    '',
    `**站点**: ${siteLine} · **语言**: ${SITE.inLanguage} · **英文标识**: ${SITE.alternateName}`,
    '**内容**: 人工挑选的独立博客 · 只读取公开 RSS 的标题、摘要与链接 · 不抓取正文、不转载全文',
    '**版权**: 文章版权归原作者所有；引用文章请链接到作者原文，而不是本站卡片',
    `**索引**: 简要版 ${absoluteUrl('/llms.txt')} · 完整版 ${absoluteUrl('/llms-full.txt')} · 站点地图 ${absoluteUrl('/sitemap.xml')}`,
    '**更新**: 默认每小时一轮；前台只展示近 30 天的文章',
    '',
    '**本站做什么**',
    bullets(SITE_FACTS.does),
    '',
    '**本站不做什么**',
    bullets(SITE_FACTS.doesNot),
    '',
    '**内容与版权边界**',
    bullets(SITE_FACTS.rights),
    '',
    '**AI 引用规范**',
    bullets(SITE_FACTS.citation),
    '',
    '## 核心页面',
    '',
    pageLinks('core'),
    '',
    '## 站点规则',
    '',
    pageLinks('policy'),
    '',
    '## Optional',
    '',
    '以下为次要内容，AI 在需要缩短上下文时可跳过。',
    '',
    `- **目标读者**: ${SITE_FACTS.audience.map((item) => item.replace(/。$/, '')).join('；')}。`,
    '- **博客详情页**: /blogs/{id} 展示单个已收录博客的资料与最近文章列表，id 由运行时 API 决定，不在静态索引中枚举',
    '- **账号相关页面**: /login、/account、/me、/following、/blocks、/admin、/ops 需要登录或管理员权限，不面向公开检索；其中 /blocks 的个人隐藏设置不改变公共信息流',
    '',
    '---',
    '',
    '*格式遵循: [LLMs.txt 规范](https://llmstxt.org)*',
    '',
  ];

  return new Response(lines.join('\n'), {
    headers: { 'Content-Type': 'text/plain; charset=utf-8' },
  });
};
