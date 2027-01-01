/**
 * 管理端 API 封装（F-08 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - v0.3 去账号：全部 /api/v1/admin/* 端点随请求携带 X-Email-Token，
 *   服务端 requireAdmin 校验 purpose=admin 令牌 + ADMIN_EMAILS 白名单；
 *   令牌用后即焚并在响应头链式续期，统一由 identity.ts 的 apiRequest 处理。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }，
 *   统一解析并抛出携带 HTTP 状态与 message 的 AdminError。
 * - 路径 / 方法 / 字段对齐 X-01 v2.0 §2 的冻结端点表。
 */
import { apiRequest, AuthError } from './identity.ts';

const BASE = '/api/v1/admin';

/* ------------------------------- 响应类型 -------------------------------- */

export interface AdminStats {
  sources: number;
  articles: number;
  abnormal: number;
  claims: number;
}

/** 入驻审核队列条目（type=submission）。 */
export interface SubmissionItem {
  id: string;
  blog_name: string;
  site_url: string;
  feed_url: string;
  /** 博客自填标签；列表响应已暴露，供审核时查看与修正。 */
  blog_tags: string[];
  status: string;
  created_at: string;
  /**
   * 归属验证留痕（F-06 §7）：方式与验证时间是审核判据，只有已验归属的申请
   * 才会出现在队列里。验证码本身**不在管理端响应中**（C-10 / X-04 S-02）。
   */
  ownership_method?: string;
  ownership_verified_at?: string;
}

/** 认领人工兜底队列条目（type=claim）。 */
export interface ClaimItem {
  id: string;
  blog_id: string;
  user_id: string;
  method: string;
  status: string;
  challenge: string;
  created_at: string;
}

/** 异常源列表条目（GET /admin/sources?status=abnormal）。 */
export interface SourceItem {
  id: string;
  name: string;
  site_url: string;
  feed_url: string;
  blog_tags: string[];
  status: string;
  consecutive_failures: number;
  last_failure_reason: string;
  last_checked_at: string;
}

/** 文章审核开关（GET /admin/settings/article-review）。 */
export interface ArticleReviewSetting {
  enabled: boolean;
}

/** 待审文章条目（GET /admin/articles/pending）。 */
export interface PendingArticleItem {
  id: string;
  title: string;
  url: string;
  blog_id: string;
  blog_name: string;
  published_at: string;
}

/** X-01 §1.1 通用列表包络。 */
export interface Paginated<T> {
  items: T[];
  next_cursor: string | null;
}

/* ------------------------------- 请求类型 -------------------------------- */

/**
 * 手动加源：字段白名单，**没有文章 tags**（后端 E-08-04 会直接拒绝），
 * 但有博客自填标签 blog_tags。
 * 只保留前台会展示的资料：名称、站点、Feed（抓取入口）、标签、简介。
 */
export interface AddSourceBody {
  blog_name: string;
  site_url: string;
  feed_url: string;
  description?: string;
  blog_tags?: string;
}

export interface AddSourceResult {
  blog_id: string;
}

/** 审核决定：approve 必填，reason 在拒绝时必填；博客标签可随决定覆盖。 */
export interface DecideBody {
  approve: boolean;
  reason?: string;
  blog_tags?: string;
}

/**
 * PATCH /admin/sources/{id} 请求体，与 X-01 §2 / F-08 §6 一致。
 * 绝不能出现文章 tags（后端 E-08-04 会直接拒绝）；
 * blog_tags 是博客自填标签，可在此修正。
 */
export interface UpdateSourceBody {
  name?: string;
  site_url?: string;
  description?: string;
  feed_url?: string;
  status?: string;
  blog_tags?: string;
}

/* ------------------------------- 错误类型 -------------------------------- */

/** 携带 HTTP 状态与错误码，供 UI 区分 401/403 并展示 message。 */
export class AdminError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = 'AdminError';
    this.status = status;
    this.code = code;
  }
}

/* ------------------------------- 内部工具 -------------------------------- */

function query(params: Record<string, string | null | undefined>): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value) search.set(key, value);
  }
  const encoded = search.toString();
  return encoded ? `?${encoded}` : '';
}

/** 所有管理端请求的唯一出口：自动携带 X-Email-Token 并保存链式续期令牌。 */
export async function adminFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  try {
    return await apiRequest<T>(path, init);
  } catch (err) {
    if (err instanceof AuthError) {
      throw new AdminError(err.status, err.message, err.code);
    }
    throw err;
  }
}

/* -------------------------------- 端点函数 ------------------------------- */

/** GET /api/v1/admin/stats → 4 项基础统计。 */
export function getStats(): Promise<AdminStats> {
  return adminFetch<AdminStats>(`${BASE}/stats`);
}

/** GET /api/v1/admin/queues?type=submission → 入驻审核队列。 */
export function getSubmissionQueue(
  cursor: string | null = null
): Promise<Paginated<SubmissionItem>> {
  return adminFetch<Paginated<SubmissionItem>>(
    `${BASE}/queues${query({ type: 'submission', cursor })}`
  );
}

/** GET /api/v1/admin/queues?type=claim → 认领人工兜底队列。 */
export function getClaimQueue(cursor: string | null = null): Promise<Paginated<ClaimItem>> {
  return adminFetch<Paginated<ClaimItem>>(
    `${BASE}/queues${query({ type: 'claim', cursor })}`
  );
}

/** GET /api/v1/admin/sources?status=abnormal → 异常源列表（注意正确路径，勿写成 /api/v1/api/v1/...）。 */
export function getAbnormalSources(
  cursor: string | null = null
): Promise<Paginated<SourceItem>> {
  return adminFetch<Paginated<SourceItem>>(
    `${BASE}/sources${query({ status: 'abnormal', cursor })}`
  );
}

/** POST /api/v1/admin/sources → 201 { blog_id }；表单无文章 tags，可带博客标签。 */
export function addSource(body: AddSourceBody): Promise<AddSourceResult> {
  return adminFetch<AddSourceResult>(`${BASE}/sources`, {
    method: 'POST',
    body: JSON.stringify(body),
  });
}

/** POST /api/v1/admin/submissions/{id}/decide → 200。 */
export function decideSubmission(id: string, body: DecideBody): Promise<void> {
  return adminFetch<void>(`${BASE}/submissions/${encodeURIComponent(id)}/decide`, {
    method: 'POST',
    body: JSON.stringify(body),
  });
}

/** POST /api/v1/admin/claims/{id}/decide → 200。 */
export function decideClaim(id: string, body: DecideBody): Promise<void> {
  return adminFetch<void>(`${BASE}/claims/${encodeURIComponent(id)}/decide`, {
    method: 'POST',
    body: JSON.stringify(body),
  });
}

/** GET /api/v1/admin/settings/article-review → { enabled }。 */
export function getArticleReviewSetting(): Promise<ArticleReviewSetting> {
  return adminFetch<ArticleReviewSetting>(`${BASE}/settings/article-review`);
}

/** PATCH /api/v1/admin/settings/article-review → 200 { enabled }。 */
export function setArticleReviewSetting(enabled: boolean): Promise<ArticleReviewSetting> {
  return adminFetch<ArticleReviewSetting>(`${BASE}/settings/article-review`, {
    method: 'PATCH',
    body: JSON.stringify({ enabled }),
  });
}

/** GET /api/v1/admin/articles/pending → 待审文章一页。 */
export function getPendingArticles(
  cursor: string | null = null
): Promise<Paginated<PendingArticleItem>> {
  return adminFetch<Paginated<PendingArticleItem>>(
    `${BASE}/articles/pending${query({ cursor })}`
  );
}

/** POST /api/v1/admin/articles/approve → { approved }。 */
export function approveArticles(ids: string[]): Promise<{ approved: number }> {
  return adminFetch<{ approved: number }>(`${BASE}/articles/approve`, {
    method: 'POST',
    body: JSON.stringify({ ids }),
  });
}

/** POST /api/v1/admin/sources/{id}/retry → 200 { status }。 */
export function retrySource(id: string): Promise<{ status: string }> {
  return adminFetch<{ status: string }>(
    `${BASE}/sources/${encodeURIComponent(id)}/retry`,
    { method: 'POST' }
  );
}

/** POST /api/v1/admin/sources/{id}/offline → 200。 */
export function offlineSource(id: string): Promise<void> {
  return adminFetch<void>(`${BASE}/sources/${encodeURIComponent(id)}/offline`, {
    method: 'POST',
  });
}

/**
 * PATCH /api/v1/admin/sources/{id} → 200。
 * 显式重建白名单字段，确保无论调用方传入什么都不会带上文章 tags。
 */
export function updateSource(id: string, body: UpdateSourceBody): Promise<void> {
  const payload: UpdateSourceBody = {};
  if (body.name !== undefined) payload.name = body.name;
  if (body.site_url !== undefined) payload.site_url = body.site_url;
  if (body.description !== undefined) payload.description = body.description;
  if (body.feed_url !== undefined) payload.feed_url = body.feed_url;
  if (body.status !== undefined) payload.status = body.status;
  if (body.blog_tags !== undefined) payload.blog_tags = body.blog_tags;
  return adminFetch<void>(`${BASE}/sources/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: JSON.stringify(payload),
  });
}
