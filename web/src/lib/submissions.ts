/**
 * 博主入驻 API 封装（F-06 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - 全部 /api/v1/submissions/* 端点走同源 cookie 会话（POST / 列表 / 编辑 /
 *   重提均需登录），fetch 统一带 credentials: 'same-origin'。
 * - 表单**没有 tags（文章 tag）**：文章 tag 由 feed 抓取派生，写请求带 tags
 *   会被后端以 E-06-01 直接拒绝（F-2.5 / F-10）。
 * - 表单只有 blog_tags 一个**博客自填标签**字段：
 *   由博主填写、管理员审核时可改，与文章派生 tag 是两套数据，互不覆盖。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }，统一解析并抛出
 *   携带 HTTP 状态与 code 的 SubmissionError（对齐 lib/auth.ts、lib/admin.ts）。
 * - 自动检查通过后停在 `pending_ownership`（S-06-5）：必须用 issueOwnership 拿到
 *   验证码、按方式放到自己站点上，再由 verifyOwnership 让服务端现场抓取判定，
 *   命中才进人工队列。校验请求不带任何「已验证」声明（F-06 §7 / X-04）。
 * - `challenge` 只在申请人本人的面板里展示，不写 localStorage；刷新后用
 *   `GET /api/v1/submissions/{id}` 取回。管理员视角的后端响应里没有这个字段。
 * - 离线 mock 模式不伪造申请数据：该模式下 auth.me() 恒为未登录（见 auth.ts），
 *   页面停在「需要登录」提示，不会发起写请求。
 */

import { CLAIM_METHOD_TEXT, type ClaimMethod } from './claims.ts';

const BASE = '/api/v1/submissions';

/* ------------------------------- 响应类型 -------------------------------- */

/** F-06 §5 落库枚举；pending_ownership = 自动检查已过、归属尚未验证（S-06-5）。 */
export type SubmissionStatus =
  | 'draft'
  | 'pending_ownership'
  | 'pending_review'
  | 'approved'
  | 'rejected';

/**
 * 归属验证方式（F-06 §7）：与 F-05 认领同一枚举、同一判定口径，
 * 文案因此单点在 lib/claims.ts，不在此重写一份。
 */
export type OwnershipMethod = ClaimMethod;

export const OWNERSHIP_METHOD_TEXT = CLAIM_METHOD_TEXT;

/** 自动检查三项结果（core/usecase/submission.CheckResult 的 snake_case JSON）。 */
export interface CheckResult {
  site_reachable: boolean;
  feed_parseable: boolean;
  article_count: number;
  reason?: string;
}

/** 入驻表单字段；文章 tag 由 feed 生成，故不存在 tags；博客标签由博主自填。 */
export interface SubmissionForm {
  blog_name: string;
  site_url: string;
  feed_url: string;
  /** 网站头像（favicon）绝对地址；留空由抓取流程自动发现。 */
  icon_url: string;
  description: string;
  contact: string;
  /** 博客标签：逗号 / 顿号 / 分号分隔，最多 6 个、单个 40 字。 */
  blog_tags: string;
}

/** GET /submissions/mine、GET /submissions/{id}、PATCH 返回的条目。 */
export interface SubmissionItem {
  id: string;
  blog_name: string;
  site_url: string;
  feed_url: string;
  icon_url: string;
  blog_tags: string[];
  status: SubmissionStatus;
  /** 列表里是 json.RawMessage（对象）；兼容旧数据中的 JSON 字符串。 */
  auto_check_result?: CheckResult | string;
  reject_reason?: string;
  created_at: string;
  /** 归属验证留痕（F-06 §7）：方式与时间是审核判据，对申请人本人可见。 */
  ownership_method?: OwnershipMethod;
  /** 一次性归属凭证，仅本人可见（C-10 / X-04 S-02），不写 localStorage。 */
  challenge?: string;
  ownership_verified_at?: string;
}

/** POST /submissions/{id}/ownership 的响应体。 */
export interface IssuedOwnership {
  id: string;
  status: SubmissionStatus;
  ownership_method: OwnershipMethod;
  challenge: string;
  /** 后端给的两方式总说明；前端按所选 method 只显示一种，故不直接展示。 */
  instructions: string;
}

/** POST /submissions/{id}/ownership/verify 的响应体。 */
export interface VerifiedOwnership {
  id: string;
  status: SubmissionStatus;
  /** 本次服务端抓取是否命中；命中才进入人工队列。 */
  verified: boolean;
  ownership_method: OwnershipMethod;
  ownership_verified_at: string | null;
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

/** POST /api/v1/submissions/{id}/resubmit → 重跑自动检查后回到待验证归属。 */
export function resubmitSubmission(id: string): Promise<SubmitResult> {
  return submissionFetch<SubmitResult>(`${BASE}/${encodeId(id)}/resubmit`, {
    method: 'POST',
  });
}

/**
 * POST /api/v1/submissions/{id}/ownership → 签发 / 轮换一次性归属凭证。
 * 同方式重复调用幂等（返回既有凭证），换方式则轮换。
 */
export function issueOwnership(
  id: string,
  method: OwnershipMethod = 'rss_challenge'
): Promise<IssuedOwnership> {
  return submissionFetch<IssuedOwnership>(`${BASE}/${encodeId(id)}/ownership`, {
    method: 'POST',
    body: JSON.stringify({ method }),
  });
}

/**
 * POST /api/v1/submissions/{id}/ownership/verify → 服务端现场抓取判定。
 * 请求体一律为空：不得上报「已验证」，命中与否只由后端决定（F-06 §7 / X-04）。
 */
export function verifyOwnership(id: string): Promise<VerifiedOwnership> {
  return submissionFetch<VerifiedOwnership>(
    `${BASE}/${encodeId(id)}/ownership/verify`,
    { method: 'POST' }
  );
}

/* ------------------------------- 展示辅助 -------------------------------- */

/** 状态的中文文案（F-06 §5 / B-06-02~04）。 */
export function statusText(status: SubmissionStatus): string {
  switch (status) {
    case 'draft':
      return '草稿 · 检查未通过';
    case 'pending_ownership':
      return '待验证博客归属';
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
