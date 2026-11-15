/**
 * 博主入驻 API 封装（F-06 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - 全部 /api/v1/submissions/* 端点走同源 cookie 会话（POST / 列表 / 编辑 /
 *   重提均需登录），fetch 统一带 credentials: 'same-origin'。
 * - 表单**没有 tags（文章 tag）**：文章 tag 由 feed 抓取派生，写请求带 tags
 *   会被后端以 E-06-01 直接拒绝（F-2.5 / F-10）。
 * - 表单有 blog_type / blog_tags 两个**博客自填分类**字段（迁移 0010）：
 *   由博主填写、管理员审核时可改，与文章派生 tag 是两套数据，互不覆盖。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }，统一解析并抛出
 *   携带 HTTP 状态与 code 的 SubmissionError（对齐 lib/auth.ts、lib/admin.ts）。
 * - 离线 mock 模式不伪造申请数据：该模式下 auth.me() 恒为未登录（见 auth.ts），
 *   页面停在「需要登录」提示，不会发起写请求。
 */

const BASE = '/api/v1/submissions';

/* ------------------------------- 响应类型 -------------------------------- */

/** F-06 §5 落库枚举。 */
export type SubmissionStatus = 'draft' | 'pending_review' | 'approved' | 'rejected';

/** 自动检查三项结果（core/usecase/submission.CheckResult 的 snake_case JSON）。 */
export interface CheckResult {
  site_reachable: boolean;
  feed_parseable: boolean;
  article_count: number;
  reason?: string;
}

/** 入驻表单字段；文章 tag 由 feed 生成，故不存在 tags；博客分类由博主自填。 */
export interface SubmissionForm {
  blog_name: string;
  site_url: string;
  feed_url: string;
  author_name: string;
  description: string;
  contact: string;
  /** 博客类型：单行自由文本，服务端上限 40 字。 */
  blog_type: string;
  /** 博客标签：逗号 / 顿号 / 分号分隔，服务端最多 5 个、单个 20 字。 */
  blog_tags: string;
}

/** GET /submissions/mine、GET /submissions/{id}、PATCH 返回的条目。 */
export interface SubmissionItem {
  id: string;
  blog_name: string;
  site_url: string;
  feed_url: string;
  blog_type: string;
  blog_tags: string[];
  status: SubmissionStatus;
  /** 列表里是 json.RawMessage（对象）；兼容旧数据中的 JSON 字符串。 */
  auto_check_result?: CheckResult | string;
  reject_reason?: string;
  created_at: string;
}

/** POST /submissions 与 POST /submissions/{id}/resubmit 的响应体。 */
export interface SubmitResult {
  id: string;
  status: SubmissionStatus;
  auto_check_result: CheckResult;
}

/** X-01 §1.1 通用列表包络。 */
export interface Paginated<T> {
  items: T[];
  next_cursor: string | null;
}

/* ------------------------------- 错误类型 -------------------------------- */

/** 携带 HTTP 状态与错误码，供 UI 区分 401 / 403 / 409 并展示 message。 */
export class SubmissionError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = 'SubmissionError';
    this.status = status;
    this.code = code;
  }
}

/* ------------------------------- 内部工具 -------------------------------- */

/** 所有入驻请求的唯一出口。 */
async function submissionFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  headers.set('Accept', 'application/json');
  if (init.body) headers.set('Content-Type', 'application/json');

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
        error?: { code?: string; message?: string };
      };
      if (body?.error?.message) message = body.error.message;
      code = body?.error?.code;
    } catch {
      // 非 JSON 错误体，保留默认文案
    }
    throw new SubmissionError(res.status, message, code);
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

/* -------------------------------- 端点函数 ------------------------------- */

/** POST /api/v1/submissions → 201 { id, status, auto_check_result }。 */
export function createSubmission(form: SubmissionForm): Promise<SubmitResult> {
  return submissionFetch<SubmitResult>(BASE, {
    method: 'POST',
    body: JSON.stringify(form),
  });
}

/** GET /api/v1/submissions/mine → 我的申请（复合 cursor，时间倒序）。 */
export function listMine(
  cursor: string | null = null,
  limit = 30
): Promise<Paginated<SubmissionItem>> {
  const params = new URLSearchParams({ limit: String(limit) });
  if (cursor) params.set('cursor', cursor);
  return submissionFetch<Paginated<SubmissionItem>>(`${BASE}/mine?${params.toString()}`);
}

/** GET /api/v1/submissions/{id} → 本人（或管理员）查看单条申请。 */
export function getSubmission(id: string): Promise<SubmissionItem> {
  return submissionFetch<SubmissionItem>(`${BASE}/${encodeId(id)}`);
}

/** PATCH /api/v1/submissions/{id} → 修改草稿 / 被拒申请；白名单不含文章 tags。 */
export function patchSubmission(
  id: string,
  fields: Partial<SubmissionForm>
): Promise<SubmissionItem> {
  return submissionFetch<SubmissionItem>(`${BASE}/${encodeId(id)}`, {
    method: 'PATCH',
    body: JSON.stringify(fields),
  });
}

/** POST /api/v1/submissions/{id}/resubmit → 重跑自动检查后回到待审。 */
export function resubmitSubmission(id: string): Promise<SubmitResult> {
  return submissionFetch<SubmitResult>(`${BASE}/${encodeId(id)}/resubmit`, {
    method: 'POST',
  });
}

/* ------------------------------- 展示辅助 -------------------------------- */

/** 状态的中文文案（F-06 §5 / B-06-02~04）。 */
export function statusText(status: SubmissionStatus): string {
  switch (status) {
    case 'draft':
      return '草稿 · 检查未通过';
    case 'pending_review':
      return '等待人工审核';
    case 'approved':
      return '已收录';
    case 'rejected':
      return '未通过';
    default:
      return status;
  }
}

/** 把列表里的 json.RawMessage / 旧的字符串值统一成可渲染对象。 */
export function normalizeCheck(
  value: CheckResult | string | undefined
): CheckResult | null {
  if (!value) return null;
  if (typeof value === 'string') {
    try {
      return JSON.parse(value) as CheckResult;
    } catch {
      return null;
    }
  }
  return value;
}

/** 自动检查未通过时，给出「当场提示」的可读原因（B-06-01 / E-06-02）。 */
export function checkFailureText(check: CheckResult | null): string {
  if (!check) return '自动检查未返回详细结果，请稍后重试。';
  const parts: string[] = [];
  if (!check.site_reachable) parts.push('站点无法访问');
  if (!check.feed_parseable) parts.push('Feed 无法解析');
  if (!(check.article_count > 0)) parts.push('Feed 中没有有效文章');
  if (parts.length === 0) parts.push('自动检查未通过');
  return check.reason ? `${parts.join('；')}（${check.reason}）` : parts.join('；');
}
