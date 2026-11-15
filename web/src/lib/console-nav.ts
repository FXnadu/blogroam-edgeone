/**
 * 管理后台导航的唯一数据源
 * ---------------------------------------------------------------------------
 * 后台页头（components/ConsoleHeader.astro）只渲染这里定义的标签，不在组件里
 * 硬编码链接。后续扩展按两种方式，各自只改一处：
 *
 *   1. 新增后台页面 → 往 CONSOLE_PAGES 加一项 { href, label, sections }；
 *      页面自己用 layouts/ConsoleLayout.astro，路径命中后自动高亮。
 *   2. 在现有页面新增功能区块 → 往该页的 sections 加一项 { id, label }，
 *      并给页面里对应区块的元素加上同名的 id（console.css 已统一处理
 *      scroll-margin-top，抵消 sticky 页头的高度）。
 *
 * 约定：
 * - href 一律指向后台内部路径；**这里不允许出现前台路径**（尤其 "/"），
 *   后台页头不提供点击进入前台首页的入口。
 * - sections 的 id 是页内锚点，不是路由；标签顺序即页面从上到下的顺序。
 * - 前台导航（components/Nav.astro / MobileTabBar.astro）与此表完全无关，
 *   改任何一方都不会影响另一方。
 */

export interface ConsoleSection {
  /** 页面内目标元素的 id，同时也是锚点 href 的 # 值。 */
  id: string;
  label: string;
}

export interface ConsolePage {
  href: string;
  label: string;
  /** 该页的功能标签；空数组时页头只显示一级页面标签。 */
  sections: readonly ConsoleSection[];
}

export const CONSOLE_PAGES: readonly ConsolePage[] = [
  {
    href: '/admin',
    label: '审核与收录',
    sections: [
      { id: 'overview', label: '概览' },
      { id: 'add-source', label: '手动加源' },
      { id: 'submissions', label: '入驻审核' },
      { id: 'claims', label: '认领兜底' },
      { id: 'sources', label: '异常源' },
    ],
  },
  {
    href: '/ops',
    label: '运营跟踪',
    sections: [
      { id: 'ops-stats', label: '实时统计' },
      { id: 'ops-goals', label: '运营目标' },
    ],
  },
] as const;

/** 去掉尾斜杠，与站内链接口径一致。 */
export function normalizeConsolePath(pathname: string): string {
  const trimmed = pathname.replace(/\/+$/, '');
  return trimmed || '/';
}

/** 按当前路径取页面配置；未登记的后台路径返回 undefined，页头只显示一级标签。 */
export function findConsolePage(pathname: string): ConsolePage | undefined {
  const path = normalizeConsolePath(pathname);
  return CONSOLE_PAGES.find((page) => page.href === path);
}
