/**
 * 管理端 API 封装（F-08 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - 全部 /api/v1/admin/* 端点走同源 cookie 会话，服务端 requireAdmin
 *   同时校验 role=admin 与 scope=console（2026-11-16 单一登录入口：管理员
 *   从 /login 登录后由服务端按角色签发 console 会话）；
 *   fetch 统一带 credentials: 'same-origin'。
 * - 写操作的 CSRF 由 X-01 §1「同源 + cookie 属性」在服务端校验，
 *   不依赖自定义 header 透传，因此这里只保证同源 + JSON 头。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }，
 *   统一解析并抛出携带 HTTP 状态与 message 的 AdminError。
 * - 路径 / 方法 / 字段全部对齐 X-01 v1.0 §2 的冻结端点表；后端（T-5.1）
 *   已接线，所有端点都要求管理员 + console 会话（不满足返回 403 E-08-01）。
 */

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

/** 所有管理端请求的唯一出口。 */
export async function adminFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  headers.set('Accept', 'application/json');
  headers.set('Content-Type', 'application/json');

  const res = await fetch(path, {
    ...init,
    credentials: 'same-origin',
    headers,
  });

  if (!res.ok) {
    // X-03 §1：{ error: { code, message, request_id } }，对外展示 message。
    let message = `请求失败（${res.status}）`;
    let code: string | undefined;
    try {
      const body = (await res.json()) as {
        error?: { code?: string; message?: string; request_id?: string };
      };
      if (body?.error?.message) message = body.error.message;
      code = body?.error?.code;
    } catch {
      // 非 JSON 错误体，保留默认文案
    }
    throw new AdminError(res.status, message, code);
  }

  // decide / offline / patch 可能返回 200 且无响应体；retry 返回 { status }。
  const text = await res.text();
  if (!text || !text.trim()) return undefined as T;
  try {
    return JSON.parse(text) as T;
  } catch {
    return undefined as T;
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
