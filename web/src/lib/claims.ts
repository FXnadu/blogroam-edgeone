/**
 * 认领博客 API 封装（个人中心「我的博客」）
 * ---------------------------------------------------------------------------
 * - GET /api/v1/claims/mine 返回本人已认领的博客（claims JOIN blogs 的投影），
 *   复合 cursor 按认领时间倒序分页。
 * - 未登录返回 401，调用方据此展示登录提示（与 lib/submissions.ts 一致）。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }。
 */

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

/** GET /api/v1/claims/mine → 本人已认领的博客（时间倒序）。 */
export async function listMyClaims(
  cursor: string | null = null,
  limit = 30
): Promise<MyClaimsPage> {
  const params = new URLSearchParams({ limit: String(limit) });
  if (cursor) params.set('cursor', cursor);

  const res = await fetch(`/api/v1/claims/mine?${params.toString()}`, {
    credentials: 'same-origin',
    headers: { Accept: 'application/json' },
  });

  if (!res.ok) {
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
  if (!text || !text.trim()) return { items: [], next_cursor: null };
  try {
    return JSON.parse(text) as MyClaimsPage;
  } catch {
    return { items: [], next_cursor: null };
  }
}
