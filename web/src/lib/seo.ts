/**
 * 站点级 SEO / GEO 元信息的唯一定义处。
 * ---------------------------------------------------------------------------
 * 对应参考项目 deepwhite-11ty 的 `src/_data/metadata.json`（站点身份）与
 * `src/_data/site.js`（站点 URL 从环境变量注入）两项职责；当前项目用 Astro，
 * 因此合并为一个纯 TS 模块，供 Layout、robots/sitemap/llms 端点共同引用，
 * 避免同一句站点描述在多个产物里写出不同版本。
 *
 * 关于 GEO 范围的取舍（结合两个项目确认）：
 * 参考项目是原创博客，GEO 面向「让 AI 抓取并引用文章」；本站是人工策展的
 * RSS **元数据**信息流，不抓正文、不转载全文、文章版权归原作者，站内没有
 * 文章正文页。因此这里只描述站点与目录本身，不声明任何文章级实体；引用
 * 规范明确要求指向作者原文。详见 SITE_FACTS 与本目录下的端点。
 *
 * 所有文案均取自现有页面（about.astro / 页脚 / 条款），不改变内容含义。
 */

const env = import.meta.env as Record<string, string | undefined>;

/** 去掉尾斜杠：参考项目 `normalizeTrailingSlash` 的同名做法。 */
function normalizeTrailingSlash(value: string): string {
  return value.replace(/\/+$/, '');
}

/**
 * 站点的正式地址（含协议、无尾斜杠）。
 * 优先 PUBLIC_SITE_URL（对应参考项目 `SITE_URL`，加 Astro 要求的 PUBLIC_ 前缀），
 * 回落当前项目 X-05 §1.2 已有的 PUBLIC_BASE_URL（生产必填的对外地址）。
 * 两者均未注入时为空：元信息降级为相对路径，本地构建仍可通过；
 * 正式发布必须注入，否则 canonical / sitemap / OG 不是绝对 URL。
 */
export const SITE_URL = normalizeTrailingSlash(
  String(env.PUBLIC_SITE_URL ?? env.PUBLIC_BASE_URL ?? '').trim(),
);

export const SITE = {
  name: '博客漫游',
  alternateName: 'BlogRoam',
  /** 站点默认描述：由 Layout 原先的短 slogan 扩写为同义的完整表述。 */
  description:
    '人工策展的独立博客文章信息流：人工挑选值得读的独立博客，按发布时间把新文章排成一条流，点开卡片直达作者原文。本站只读取公开 RSS 的标题、摘要与链接，不抓取正文、不转载全文。',
  tagline: '在字里行间漫游',
  /** OG 沿用参考项目的下划线写法；schema.org / html lang 用连字符写法。 */
  ogLocale: 'zh_CN',
  inLanguage: 'zh-CN',
  /** 站内目前只有 SVG 图标，没有专用分享位图；不新增视觉资源。 */
  ogImage: '/favicon.svg',
  /** 没有 1200×630 位图，用 summary 而非 summary_large_image，避免分享时挂空图。 */
  twitterCard: 'summary',
} as const;

/** 规范化站内路径：与站内链接一致，一律不带尾斜杠（首页保留 `/`）。 */
export function normalizePath(path: string): string {
  const withSlash = path.startsWith('/') ? path : `/${path}`;
  return normalizeTrailingSlash(withSlash) || '/';
}

/** 有站点地址时输出绝对 URL，否则降级为相对路径（仅供本地预览）。 */
export function absoluteUrl(path: string): string {
  const normalized = normalizePath(path);
  return SITE_URL ? `${SITE_URL}${normalized}` : normalized;
}

export function canonicalUrl(pathname: string): string {
  return absoluteUrl(normalizePath(pathname));
}

/** 参考项目 seo-head.njk 的 truncate(180)：防止过长的描述被搜索结果截断。 */
export function metaDescription(text: string, max = 180): string {
  const flat = text.replace(/\s+/g, ' ').trim();
  return flat.length > max ? `${flat.slice(0, max - 1)}…` : flat;
}

export interface SitePage {
  path: string;
  /** 页面中文名，用于 llms.txt 条目与 JSON-LD 的 name。 */
  name: string;
  /** 给 AI 的一句话摘要；与各页面 `<Layout description>` 保持同义。 */
  summary: string;
  /** 是否可索引：false 的页面输出 noindex 且不进 sitemap。 */
  indexable: boolean;
  /** llms.txt 分组：core = 核心页面，policy = 站点规则，null = 不列出（私有页）。 */
  llmGroup: 'core' | 'policy' | null;
  /** JSON-LD 的 @type。 */
  schema: 'WebSite' | 'CollectionPage' | 'WebPage';
}

/**
 * 页面清单：所有机器可读产物（sitemap / llms.txt / JSON-LD）与 Layout 的
 * noindex 判断都以这里为准，新增或下线页面时只改这一处。
 */
export const SITE_PAGES: readonly SitePage[] = [
  {
    path: '/',
    name: '文章信息流',
    summary: '人工挑选的独立博客新文章，按天分组、按发布时间倒序展示；点开卡片直达作者原文。',
    indexable: true,
    llmGroup: 'core',
    schema: 'WebSite',
  },
  {
    path: '/blogs',
    name: '成员',
    summary: '已收录的独立博客清单，展示名称、站点链接、feed 状态、最近更新、简介与聚合 tag。',
    indexable: true,
    llmGroup: 'core',
    schema: 'CollectionPage',
  },
  {
    path: '/search',
    name: '按标签浏览与搜索',
    summary: '按标签浏览文章，也可按标题或摘要检索；标签只来自作者文章本身。',
    indexable: true,
    llmGroup: 'core',
    schema: 'WebPage',
  },
  {
    path: '/about',
    name: '关于我们',
    summary: '本站做什么、两种收录来源、抓取哪些数据、明确不做什么、收录标准、内容与版权的边界、账号口径，以及删除订阅的联系方式。',
    indexable: true,
    llmGroup: 'core',
    schema: 'WebPage',
  },
  {
    path: '/changelog',
    name: '更新日志',
    summary: '按日期倒序的功能更新记录，写清每次上线新增了什么、改了什么、修了什么；内部重构与部署细节不列。',
    indexable: true,
    llmGroup: 'core',
    schema: 'WebPage',
  },
  {
    path: '/submit',
    name: '入驻',
    summary: '提交独立博客，自动检查通过后验证博客归属，再经人工审核进入收录池；审核通过即视为已认领。',
    indexable: true,
    llmGroup: 'core',
    schema: 'WebPage',
  },
  {
    path: '/feedback',
    name: '问题反馈',
    summary: '提交功能异常、文章收录、账号与登录或其他问题的反馈；匿名可提，提交后通过邮件送达站方。',
    indexable: true,
    llmGroup: 'core',
    schema: 'WebPage',
  },
  {
    path: '/terms',
    name: '服务条款',
    summary: '服务范围、账号、收录条件、系统订阅与已认证的来源口径、认领与归属验证、文章版权归属、源异常下线与免责边界。',
    indexable: true,
    llmGroup: 'policy',
    schema: 'WebPage',
  },
  {
    path: '/privacy',
    name: '隐私政策',
    summary: '登录方式、收集哪些数据、数据用途与保留时长、公开信息范围、Cookie 与日志。',
    indexable: true,
    llmGroup: 'policy',
    schema: 'WebPage',
  },
  {
    path: '/login',
    name: '登录',
    summary: '博主登录 / 认领入口；首次登录自动创建账号，只浏览不需要登录。',
    indexable: false,
    llmGroup: null,
    schema: 'WebPage',
  },
  {
    path: '/account',
    name: '个人中心',
    summary: '个人中心：我的博客与收录状态、我的关注，以及账号登录方式与密码设置。',
    indexable: false,
    llmGroup: null,
    schema: 'WebPage',
  },
  {
    path: '/following',
    name: '我的关注',
    summary: '登录后查看已关注博客及其新文章。',
    indexable: false,
    llmGroup: null,
    schema: 'WebPage',
  },
  {
    path: '/blocks',
    name: '已隐藏的博客',
    summary: '登录后管理自己隐藏的发布源；清单仅本人可见。',
    indexable: false,
    llmGroup: null,
    schema: 'WebPage',
  },
  {
    path: '/me',
    name: '我的',
    summary: '移动端「我的」页：登录与账号、我的关注与隐藏清单、关于本站的说明与条款。',
    indexable: false,
    llmGroup: null,
    schema: 'WebPage',
  },
  {
    path: '/blocks',
    name: '已隐藏的博客',
    summary: '管理自己隐藏的发布源；隐藏只影响个人呈现，公共信息流不变。',
    indexable: false,
    llmGroup: null,
    schema: 'WebPage',
  },
  // 后台页面（/admin）不登记在这里：它走
  // layouts/ConsoleLayout.astro，head 里自带 noindex，也不进 sitemap /
  // llms 端点（本清单只列 indexable 或前台私有页）。/ops 已并入 /admin，
  // 只剩一个不索引的跳转入口。2026-11-15 前后台布局拆分时移除了登记过的
  // /admin、/ops 死条目。
];

export function findPage(pathname: string): SitePage | undefined {
  const path = normalizePath(pathname);
  return SITE_PAGES.find((page) => page.path === path);
}

export function isNoindexPath(pathname: string): boolean {
  return findPage(pathname)?.indexable === false;
}

export function publicPages(): readonly SitePage[] {
  return SITE_PAGES.filter((page) => page.indexable);
}

/**
 * AI 爬虫白名单：完整复用参考项目 src/robots.txt.njk 的 15 个具名爬虫与分组，
 * 新增爬虫时同步这里（robots.txt.ts 与 llms 端点都从本清单读取）。
 */
export const AI_CRAWLERS: readonly string[] = [
  // OpenAI
  'GPTBot', 'ChatGPT-User', 'OAI-SearchBot',
  // Anthropic
  'ClaudeBot', 'Anthropic-AI',
  // 其他国际
  'PerplexityBot', 'Google-Extended', 'Bytespider', 'Applebot-Extended', 'Amazonbot', 'Cohere-ai',
  // 国产
  'DeepSeekBot', 'KimiBot', 'QwenBot', 'DoubaoBot',
];

/**
 * GEO 的关键信息表达：llms.txt 与 llms-full.txt 共用，避免两份说明互相矛盾。
 * 这些事实是 AI 正确引用本站的前提——尤其「文章不在本站」这一条。
 */
export const SITE_FACTS = {
  positioning:
    '博客漫游（BlogRoam）是面向读者的人工策展中文独立博客文章信息流。人工挑选值得读的独立博客，定时读取它们公开 RSS 里的文章元数据，按发布时间倒序排成按天分组的一条流；点开卡片在新标签页直达作者原文。',
  does: [
    '只取元数据：标题、作者、发布时间、原文链接，以及 feed 自带的摘要（纯文本截断 200 字）和文章自带的 tag。',
    '默认每小时一轮抓取，用 ETag / If-Modified-Since 避免重复解析；前台只展示近 30 天的文章。',
    '信息流只按时间聚合，不做个性化排序；所有读者拿到的是同一份接口数据。',
    '标签只来自作者文章本身，不自动打标、不做同义归一；博客维度的 tag 是已入库文章的聚合结果。',
    'feed 连续 5 次返回错误或解析失败即标记为异常并暂停抓取，恢复后才重新出现。',
    '收录需人工审核：独立博客、以原创为主、非采集站或营销号、公开可访问、RSS 稳定。',
    '收录有两种来源：管理员人工挑选添加（博客页标「系统订阅」）、博主本人申请并通过归属验证与自动检查、人工审核（标「已认证」）；两条路进同一条信息流、同一套标准。',
    '「已认证」表示收录当时由服务端验证过博客归属，不代表本站为该博客内容背书；「已认领」是当前的归属状态，与收录来源是两个维度——系统订阅的博客被认领后同样是「已认领」。',
  ],
  doesNot: [
    '不抓取正文、不缓存正文、不转载全文，不建站内文章阅读页。',
    '不承载全文阅读，也不提供站内 RSS 订阅管理、未读数、OPML 导入导出。',
    '不做社交互动：没有评论、点赞、私信，也不建立用户之间的互动关系。',
    '不做算法推荐，不猜读者可能喜欢什么。',
    '不要求读者登录：浏览、搜索、看博客目录都匿名可用。',
    '没有付费、会员与广告。',
  ],
  rights: [
    '文章版权始终归原作者所有；本站只展示标题、元数据和源自带摘要，不改写、不转载。',
    '卡片明确标注来源博客，点开即到原文，不经本站中转页，也不给原文链接追加追踪参数。',
  ],
  citation: [
    '引用文章时请链接到作者原文，而不是本站的信息流卡片或博客详情页。',
    '本站可作为「哪些独立博客值得读」「某博客最近更新了什么」的线索来源，但不是文章内容来源。',
    '描述本站时请保留三条边界：人工策展、不转载全文、文章版权归原作者。',
  ],
  audience: [
    '想读独立博客、但不想被算法推荐牵着走的中文读者。',
    '希望自己的独立博客被更多人发现的博主。',
    '检索中文独立博客生态与 RSS 元数据聚合方式的研究者。',
  ],
} as const;

/** 结构化数据对象：按页面语义分型；本站没有文章正文页，因此不输出 BlogPosting。 */
export function jsonLdFor(pathname: string, title: string, description: string): object[] {
  const path = normalizePath(pathname);
  const url = canonicalUrl(path);
  const siteId = absoluteUrl('/');
  const page = findPage(path);
  const desc = metaDescription(description);
  const base = {
    '@context': 'https://schema.org',
    name: page?.name ?? (path.startsWith('/blogs/') ? '博客详情' : title),
    description: desc,
    url,
    inLanguage: SITE.inLanguage,
    isPartOf: { '@type': 'WebSite', '@id': siteId },
  };

  if (path === '/') {
    return [
      {
        '@context': 'https://schema.org',
        '@type': 'WebSite',
        name: SITE.name,
        alternateName: SITE.alternateName,
        url: siteId,
        description: desc,
        inLanguage: SITE.inLanguage,
      },
    ];
  }

  if (page?.schema === 'CollectionPage') {
    return [{ ...base, '@type': 'CollectionPage' }];
  }

  // 博客详情页是动态路由：补一条三层面包屑，让 AI 理解它在目录之下。
  if (path.startsWith('/blogs/')) {
    return [
      { ...base, '@type': 'ItemPage' },
      {
        '@context': 'https://schema.org',
        '@type': 'BreadcrumbList',
        itemListElement: [
          { '@type': 'ListItem', position: 1, name: '文章信息流', item: siteId },
          { '@type': 'ListItem', position: 2, name: '博客目录', item: absoluteUrl('/blogs') },
          { '@type': 'ListItem', position: 3, name: page?.name ?? '博客详情', item: url },
        ],
      },
    ];
  }

  return [{ ...base, '@type': 'WebPage' }];
}

/**
 * JSON-LD 安全序列化：参考项目 jsonEscape 过滤器的等价处理，
 * 防止 `</script>`、U+2028/2029 提前结束脚本块或破坏解析。
 */
export function safeJsonLd(value: unknown): string {
  return JSON.stringify(value)
    .replace(/</g, '\\u003c')
    .replace(/>/g, '\\u003e')
    .replace(/&/g, '\\u0026')
    .replace(/\u2028/g, '\\u2028')
    .replace(/\u2029/g, '\\u2029');
}
