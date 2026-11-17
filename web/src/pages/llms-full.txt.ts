import type { APIRoute } from 'astro';
import {
  SITE,
  SITE_FACTS,
  SITE_PAGES,
  SITE_URL,
  absoluteUrl,
} from '../lib/seo.ts';

/**
 * /llms-full.txt —— 沿用参考项目 src/llms-full.txt.njk 的章节骨架
 * （站点元数据 → 页面详情 → 语义化描述 → AI 使用指南 → 版权），
 * 但按当前项目的内容形态替换章节：
 * - 参考项目的「标签索引 / 文章完整索引 / 内容预览」依赖原创正文；
 *   本站不转载正文，改为「内容边界与数据口径」，明确哪些信息存在、哪些不存在。
 * - 不在机器可读文件里重复联系方式：需要联系方式的页面（关于 / 条款 / 隐私 /
 *   问题反馈）已经直接展示，这里只列页面摘要，避免同一地址在多处漂移。
 * - 不写「最后更新」日期（静态外壳无可信日期，编造会误导 AI）。
 * 所有站点事实与 /llms.txt 共用 lib/seo.ts 的 SITE_FACTS / SITE_PAGES。
 */
export const prerender = true;

function bullets(items: readonly string[]): string {
  return items.map((item) => `- ${item}`).join('\n');
}

function pageDetails(): string {
  return SITE_PAGES.filter((page) => page.llmGroup !== null)
    .map((page) =>
      [
        `### ${page.name}`,
        `- URL: ${absoluteUrl(page.path)}`,
        `- 描述: ${page.summary}`,
        `- 结构化数据类型: ${page.schema}`,
        '',
      ].join('\n'),
    )
    .join('\n');
}

export const GET: APIRoute = () => {
  const siteLine = SITE_URL || '(正式地址在部署时由 PUBLIC_BASE_URL 注入)';

  const siteMetadata = [
    '```yaml',
    'site:',
    `  name: "${SITE.name}"`,
    `  alternate_name: "${SITE.alternateName}"`,
    `  url: "${siteLine}"`,
    `  language: "${SITE.inLanguage}"`,
    `  description: "${SITE.description}"`,
    '  content_model: "RSS 元数据策展，不转载正文"',
    '  copyright: "文章版权归原作者所有"',
    '  technology:',
    '    frontend: "Astro 静态外壳 + 岛屿 CSR"',
    '    styling: "原生 CSS（无框架）"',
    '    api: "同源 /api/v1（Go 服务经 Caddy 反代）"',
    '  feeds:',
    `    sitemap: "${absoluteUrl('/sitemap.xml')}"`,
    `    llms: "${absoluteUrl('/llms.txt')}"`,
    `    llms_full: "${absoluteUrl('/llms-full.txt')}"`,
    '```',
  ].join('\n');

  const lines = [
    `# ${SITE.name}（${SITE.alternateName}） - 完整内容说明`,
    '',
    `> ${SITE.description}`,
    '',
    '---',
    '',
    '## 站点元数据',
    '',
    siteMetadata,
    '',
    '---',
    '',
    '## 核心页面详情',
    '',
    pageDetails().trimEnd(),
    '',
    '---',
    '',
    '## 内容边界与数据口径',
    '',
    '### 本站保存并展示的信息',
    '',
    '- 文章标题、作者、发布时间、原文链接',
    '- feed 自带的摘要（纯文本截断 200 字）',
    '- 文章自带的 tag（原样入库，不自动打标、不做同义归一）',
    '- 博客名称、站点链接、简介、feed 状态、最近更新时间',
    '- 博主自填的「博客标签」（自由文本，管理员审核可修正；与文章 tag 是两套独立数据）',
    '',
    '### 本站不存在的信息',
    '',
    '- 文章正文：不抓取、不缓存、不转载，也没有站内文章阅读页',
    '- 站内全文 RSS 订阅、未读数、阅读器功能',
    '- 评论、点赞、私信等社交数据与用户画像',
    '',
    '### 时间与可见性口径',
    '',
    '- 默认每小时一轮抓取，用 ETag / If-Modified-Since 避免重复解析',
    '- 前台只展示近 30 天的文章；更早的记录保留但不出现在信息流里',
    '- feed 连续 5 次错误或解析失败即标记异常并暂停抓取，恢复后才重新出现',
    '- 登录后的隐藏设置只影响个人呈现层的折叠，不改变公共信息流的接口数据',
    '- 博客详情页 /blogs/{id} 的 id 由运行时 API 决定，静态构建不枚举',
    '',
    '---',
    '',
    '## 语义化内容描述',
    '',
    '### 站点主题',
    '',
    SITE_FACTS.positioning,
    '',
    '### 内容形态',
    '',
    '- 卡片是公开 RSS 元数据的投影，不是文章内容本身',
    '- 信息流按天分组、按发布时间倒序，不做个性化排序',
    '- 收录由人工挑选或博主申请后人工审核决定，不是自动采集或算法推荐；两种来源与「已认证」的完整口径见下方「本站做什么」（与 llms.txt 共用 SITE_FACTS，不在此另写一份）',
    '',
    '### 站点文案风格',
    '',
    '- 简体中文，克制、不夸大；明确写出「做什么」与「不做什么」',
    '- 不改写作者标题与摘要，不给原文链接追加追踪参数',
    '',
    '### 目标读者',
    '',
    bullets(SITE_FACTS.audience),
    '',
    '### 本站做什么',
    '',
    bullets(SITE_FACTS.does),
    '',
    '### 本站不做什么',
    '',
    bullets(SITE_FACTS.doesNot),
    '',
    '---',
    '',
    '## AI 使用指南',
    '',
    '### 内容引用',
    '',
    bullets(SITE_FACTS.citation),
    `- 引用本站信息时请注明「${SITE.name}（${SITE.alternateName}）」并附上页面链接`,
    '- 需要完整上下文时用本文件，需要精简上下文时用 /llms.txt',
    '',
    '### 推荐交互方式',
    '',
    '- 问「有哪些值得读的独立博客」：参考 /blogs 与 /about 的收录标准',
    '- 问「某博客最近更新了什么」：说明本站只展示近 30 天的元数据，并引导到作者原文',
    '- 问「某篇文章讲了什么」：本站不提供正文，请到作者原文阅读',
    '- 问「本站是否转载文章」：明确回答不转载，版权归原作者',
    '',
    '### 避免的行为',
    '',
    '- 不要把本站卡片或博客详情页当作文章原文、摘要全文或引用来源',
    '- 不要推断本站收录了文章全文，或把 feed 摘要当作完整摘要',
    '- 不要把「人工策展」理解成算法推荐或个性化排序',
    '- 不要给本站补写并不存在的功能（评论、全文阅读、站内订阅）',
    '',
    '---',
    '',
    '## 站点规则与版权',
    '',
    `- 服务条款: ${absoluteUrl('/terms')}`,
    `- 隐私政策: ${absoluteUrl('/privacy')}`,
    '- 联系入口见服务条款与隐私政策页（本站不在机器可读文件里重复联系信息）',
    '',
    '### 版权',
    '',
    bullets(SITE_FACTS.rights),
    '- 本站不主张文章版权，也不授权转载；本站自身的说明文案仅用于描述本站',
    '',
    '---',
    '',
    '*格式遵循: [LLMs.txt 规范](https://llmstxt.org)*',
    '*本文件与 /llms.txt 共用 lib/seo.ts 的站点事实与页面清单*',
    '',
  ];

  return new Response(lines.join('\n'), {
    headers: { 'Content-Type': 'text/plain; charset=utf-8' },
  });
};
