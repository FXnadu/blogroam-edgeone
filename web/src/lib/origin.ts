/**
 * 博客收录来源的展示口径（迁移 0012 / X-01 / F-03）。
 *
 * 事实来源是 blogs.origin，前端只读呈现，文案单点定义在这里，
 * 目录卡片与详情页共用，避免两处各写一遍日后漂移：
 *   - curated   → 系统订阅：管理员人工挑选添加（后台 / CLI / 开发种子）
 *   - submitted → 已认证：博主本人申请，自动检查 + 人工审核通过后收录
 *
 * 口径边界（用户 2026-11-15 拍板）：「已认证」只表示**审核通过**，
 * 入驻流程按 F-06 §9「通过即已认领」直接给管理权，并未走 F-05 的归属
 * 验证；因此说明里必须写明「不代表完成归属验证，也不代表本站背书」。
 * 「已认领」是归属状态、与本字段是两个维度，两者可以同时出现。
 *
 * 反向口径（11-16 补齐认领入口后）：系统订阅博客被博主走完 F-05 归属验证后，
 * 会同时出现「系统订阅」+「已认领」；**来源标识是只读事实，不会因认领改成
 * 「已认证」**。反过来「已认证」也不代表做过归属验证。两个方向都要讲清，
 * 否则读者会以为「已认证」比「系统订阅 + 已认领」更可信。
 *
 * 未知 / 空值一律按 curated 呈现（后端 blogToJSON 同样做零值兜底）。
 */
import { escapeHtml } from './site.ts';

export type BlogOrigin = 'curated' | 'submitted';

export const ORIGIN_LABEL: Record<BlogOrigin, string> = {
  curated: '系统订阅',
  submitted: '已认证',
};

export const ORIGIN_NOTE: Record<BlogOrigin, string> = {
  curated:
    '这条博客由本站管理员人工挑选添加（系统订阅），不是博主本人申请加入。如果博主后来完成了归属验证，会额外显示「已认领」；来源标识是收录当时的记录，不会因此改成「已认证」。',
  submitted:
    '这条博客由博主本人申请加入，经自动检查与人工审核后收录；审核通过不代表完成归属验证，也不代表本站为其内容背书。',
};

function normalizeOrigin(origin: string | null | undefined): BlogOrigin {
  return origin === 'submitted' ? 'submitted' : 'curated';
}

/** 目录卡片 / 详情页徽章。整卡是 <a>，只能用 span；完整说明走 title / aria-label。 */
export function originBadgeHtml(origin: string | null | undefined): string {
  const kind = normalizeOrigin(origin);
  const label = ORIGIN_LABEL[kind];
  const note = ORIGIN_NOTE[kind];
  return `<span class="badge-origin" title="${escapeHtml(note)}" aria-label="${escapeHtml(`${label}：${note}`)}">${label}</span>`;
}

/** 详情页的说明块：徽章只做视觉锚点，来源含义在这里讲清楚。 */
export function originNoteHtml(origin: string | null | undefined): string {
  const kind = normalizeOrigin(origin);
  return `<div class="blog-profile-origin" aria-label="收录来源说明">
            <span class="blog-profile-label">收录来源 · ${ORIGIN_LABEL[kind]}</span>
            <p class="blog-profile-origin-note">${escapeHtml(ORIGIN_NOTE[kind])}</p>
          </div>`;
}
