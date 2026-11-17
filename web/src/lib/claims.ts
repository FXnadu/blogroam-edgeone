/**
 * 认领 + 认领后维护博客资料的 API 封装（F-05 / F-03 / F-07 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - 发起认领只走 X-01 §2 已登记的 `POST /api/v1/blogs/{id}/claims`；
 *   `POST /api/v1/claims`（blog_id 在请求体）是后端别名，契约未登记，不用。
 * - 校验命中走 `POST /api/v1/claims/{id}/verify`：请求不带任何「已验证」声明，
 *   由服务端现场抓取判定（F-05 §6 / X-04）。不要改成客户端上报结果。
 * - 未登录统一 401 E-04-10；错误体遵循 X-03：
 *   `{ error: { code, message, request_id } }`，统一抛 ClaimError。
 * - `challenge` 只在本人可见的面板里展示，不写 localStorage；本地只存
 *   claim_id，刷新时用 `GET /api/v1/claims/{id}` 取回原 challenge 与状态。
 * - 认领成功后本人可维护资料（PATCH /api/v1/blogs/{id}）与 feed
 *   （PATCH /api/v1/blogs/{id}/feed），两个端点都已存在，封装放在本文件
 *   是为了让「认领 → 维护」闭环的调用方只有一处依赖。
 */

/* ------------------------------- 响应类型 -------------------------------- */

/** F-05 §5 落库枚举；pending / manual_review 表示验证尚未完成。 */
export type ClaimStatus =
  | 'pending'
  | 'claimed'
  | 'manual_review'
  | 'revoked'
  | 'rejected';

/** F-05 §4：v1 二选一，不做自动探测混合；决定服务端抓 feed 还是抓首页。 */
export type ClaimMethod = 'rss_challenge' | 'meta_tag';

/** GET /api/v1/claims/{id} 与 POST .../verify 的投影（claimToJSON）。 */
export interface ClaimRecord {
  id: string;
  blog_id: string;
  user_id: string;
  method: ClaimMethod;
  status: ClaimStatus;
  challenge: string;
  created_at: string;
}

/** POST /api/v1/blogs/{id}/claims → 201（不含 user_id，故不复用 ClaimRecord）。 */
export interface CreatedClaim {
  claim_id: string;
  id: string;
  blog_id: string;
  method: ClaimMethod;
  challenge: string;
  status: ClaimStatus;
  created_at: string;
  /** 后端给的两方式总说明；前端按所选 method 只显示一种，故不直接展示。 */
  instructions: string;
}

/** 已认领博客的展示投影；blog_no 用于站内博客页路径。 */
export interface MyClaimBlog {
  claim_id: string;
  blog_id: string;
  blog_no: number | null;
  name: string;
  site_url: string;
  feed_url: string;
  icon_url: string | null;
  status: 'claimed';
  claimed_at: string;
}

export interface MyClaimsPage {
  items: MyClaimBlog[];
  next_cursor: string | null;
}

/** PATCH /api/v1/blogs/{id} 的字段白名单（不含文章 tags，不含 origin / feed）。 */
export interface BlogProfilePatch {
  name?: string;
  site_url?: string;
  description?: string;
  /** 博客自填标签：**逗号串**，最多 6 个、单个 ≤40 字。传数组会被当成空串。 */
  blog_tags?: string;
}

/* ------------------------------- 错误类型 -------------------------------- */

export class ClaimError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = 'ClaimError';
    this.status = status;
    this.code = code;
  }
}

/* ------------------------------- 内部工具 -------------------------------- */

/** 所有认领 / 资料维护请求的唯一出口（同源 cookie 会话）。 */
async function claimFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  headers.set('Accept', 'application/json');
  if (init.body) headers.set('Content-Type', 'application/json');

  const res = await fetch(path, {
    ...init,
    credentials: 'same-origin',
    headers,
  });

  if (!res.ok) {
    // X-03 §1：统一解析错误体，对外展示 message。
    let message = `请求失败（${res.status}）`;
    let code: string | undefined;
    try {
      const body = (await res.json()) as {
        error?: { code?: string; message?: string };
      };
      if (body?.error?.message) message = body.error.message;
      code = body?.error?.code;
    } catch {
      // 非 JSON 错误体，保留默认文案
    }
    throw new ClaimError(res.status, message, code);
  }

  const text = await res.text();
  if (!text || !text.trim()) return undefined as T;
  try {
    return JSON.parse(text) as T;
  } catch {
    return undefined as T;
  }
}

function encodeId(id: string): string {
  return encodeURIComponent(id);
}

/* ----------------------------- 认领流程端点 ------------------------------ */

/** GET /api/v1/claims/mine → 本人已认领的博客（时间倒序）。 */
export async function listMyClaims(
  cursor: string | null = null,
  limit = 30
): Promise<MyClaimsPage> {
  const params = new URLSearchParams({ limit: String(limit) });
  if (cursor) params.set('cursor', cursor);
  const page = await claimFetch<MyClaimsPage>(
    `/api/v1/claims/mine?${params.toString()}`
  );
  return page ?? { items: [], next_cursor: null };
}

/** POST /api/v1/blogs/{id}/claims → 创建待验证认领并生成验证码。 */
export function createClaim(
  blogId: string,
  method: ClaimMethod = 'rss_challenge'
): Promise<CreatedClaim> {
  return claimFetch<CreatedClaim>(
    `/api/v1/blogs/${encodeId(blogId)}/claims`,
    { method: 'POST', body: JSON.stringify({ method }) }
  );
}

/** GET /api/v1/claims/{id} → 本人认领的最新状态与 challenge（刷新恢复面板）。 */
export function getClaim(claimId: string): Promise<ClaimRecord> {
  return claimFetch<ClaimRecord>(`/api/v1/claims/${encodeId(claimId)}`);
}

/** POST /api/v1/claims/{id}/verify → 服务端现场抓取判定，请求体为空。 */
export function verifyClaim(claimId: string): Promise<ClaimRecord> {
  return claimFetch<ClaimRecord>(`/api/v1/claims/${encodeId(claimId)}/verify`, {
    method: 'POST',
  });
}

/** POST /api/v1/claims/{id}/abandon → 本人放弃（幂等，→ S-05-6）。 */
export function abandonClaim(
  claimId: string
): Promise<{ id: string; status: ClaimStatus }> {
  return claimFetch<{ id: string; status: ClaimStatus }>(
    `/api/v1/claims/${encodeId(claimId)}/abandon`,
    { method: 'POST' }
  );
}

/* -------------------------- 认领后的资料维护端点 -------------------------- */

/** PATCH /api/v1/blogs/{id} → 改资料 / 博客自填标签（仅认领人或管理员）。 */
export function patchBlogProfile(
  blogId: string,
  fields: BlogProfilePatch
): Promise<{ ok: boolean }> {
  return claimFetch<{ ok: boolean }>(`/api/v1/blogs/${encodeId(blogId)}`, {
    method: 'PATCH',
    body: JSON.stringify(fields),
  });
}

/** PATCH /api/v1/blogs/{id}/feed → 改 feed 地址（服务端即时验证，F-07）。 */
export function changeBlogFeed(
  blogId: string,
  feedUrl: string
): Promise<{ status: string; verified: boolean }> {
  return claimFetch<{ status: string; verified: boolean }>(
    `/api/v1/blogs/${encodeId(blogId)}/feed`,
    { method: 'PATCH', body: JSON.stringify({ feed_url: feedUrl }) }
  );
}

/* ------------------------------- 展示辅助 -------------------------------- */

/**
 * 验证方式的纯文本说明，随 method 切换——服务端按 method 抓 feed 或首页，
 * 两者不能混用，所以面板只讲所选的那一种。渲染前必须 escapeHtml。
 */
export const CLAIM_METHOD_TEXT: Record<ClaimMethod, string> = {
  rss_challenge:
    '在博客发布一篇标题包含下面验证码的文章，并确认这篇新文章已经出现在 RSS / Feed 里。',
  meta_tag:
    '在博客首页 HTML 中加入包含验证码的内容，例如在 head 区域放一个 content 值为验证码的 meta 标签（示例见下方）。',
};

/** 验证方式的短标签：入驻面板按钮与管理端审核留痕共用，不在各处各拼一份。 */
export const CLAIM_METHOD_LABEL: Record<ClaimMethod, string> = {
  rss_challenge: 'RSS 文章',
  meta_tag: '首页 meta 标签',
};

/**
 * 放置示例：认领（F-05）与入驻（F-06）共用同一判定口径，示例也必须只有一份。
 * 渲染前整段 escapeHtml——验证码由服务端生成，仍按不可信数据处理。
 */
export function challengeExample(method: ClaimMethod, challenge: string): string {
  return method === 'meta_tag'
    ? `<meta name="blogroam-verify" content="${challenge}">`
    : `文章标题示例：随笔一篇 ${challenge}`;
}

/** 认领状态的中文文案（F-05 §5）。 */
export function claimStatusText(status: ClaimStatus): string {
  switch (status) {
    case 'pending':
      return '待验证';
    case 'manual_review':
      return '已转入人工复核';
    case 'claimed':
      return '已认领';
    case 'revoked':
      return '认领已解除';
    case 'rejected':
      return '已放弃 / 未通过';
    default:
      return status;
  }
}
