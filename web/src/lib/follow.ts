/**
 * 关注端 API 封装（F-13 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - 全部端点走运行时 /api/v1/following*（同源 HttpOnly cookie 会话）；
 *   与 src/lib/api.ts 一致：PUBLIC_USE_MOCK=1 时走 /mock/following*.json，
 *   仅用于无后端的静态预览。
 * - 关注是用户态接口，响应不进 API 缓存（X-01 §4 / E-12-06），
 *   因此这里不做任何前端缓存，切换账号 / 取消关注后重新拉取即可。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }，统一解析为
 *   FollowError；401 由调用方降级为「登录后关注 / 去登录」。
 */

import type {
  FollowStatus,
  FollowingArticlesResponse,
  FollowingResponse,
} from '../types';

const USE_MOCK = import.meta.env.PUBLIC_USE_MOCK === '1';
const BASE = '/api/v1/following';
const MOCK_DELAY = 200;

/** 携带 HTTP 状态与错误码，供 UI 区分 401/409/429 并展示 message。 */
export class FollowError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = 'FollowError';
    this.status = status;
    this.code = code;
  }
}

/* ------------------------------- 内部工具 -------------------------------- */

function sleep(ms: number) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function mockJson<T>(file: string): Promise<T> {
  const res = await fetch(`/mock/${file}.json`);
  if (!res.ok) {
    throw new FollowError(res.status, `mock 数据加载失败（${res.status}）`);
  }
  await sleep(MOCK_DELAY);
  return res.json() as Promise<T>;
}

/** 所有关注端请求的唯一出口（同源 cookie 会话）。 */
async function followFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  headers.set('Accept', 'application/json');

  const res = await fetch(path, {
    ...init,
    credentials: 'same-origin',
    headers,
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
    throw new FollowError(res.status, message, code);
  }

  const text = await res.text();
  if (!text.trim()) return undefined as T;
  return JSON.parse(text) as T;
}

/* ------------------------------ mock 状态 -------------------------------- */

// mock 模式没有会话；用两个进程内集合让「关注 / 取消关注」在预览里可点。
const mockFollowing = new Set<string>();
const mockUnfollowed = new Set<string>();

/* -------------------------------- 端点函数 ------------------------------- */

/** GET /api/v1/following：当前用户的关注列表（按关注时间倒序）。 */
export async function fetchFollowing(
  cursor: string | null = null,
  limit: number = 30
): Promise<FollowingResponse> {
  if (USE_MOCK) {
    const data = await mockJson<FollowingResponse>('following');
    const items = data.items.filter((item) => !mockUnfollowed.has(item.blog_id));
    return { items, next_cursor: null, total: items.length };
  }
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return followFetch<FollowingResponse>(`${BASE}?${params.toString()}`);
}

/** GET /api/v1/following/articles：关注更新流（按发布时间倒序）；blogId 非空时只返回该博客。 */
export async function fetchFollowingArticles(
  cursor: string | null = null,
  limit: number = 30,
  blogId: string | null = null
): Promise<FollowingArticlesResponse> {
  if (USE_MOCK) {
    const data = await mockJson<FollowingArticlesResponse>('following-articles');
    const items = data.items.filter(
      (item) => !mockUnfollowed.has(item.blog_id) && (!blogId || item.blog_id === blogId)
    );
    return {
      items,
      next_cursor: null,
      day_groups: data.day_groups.filter((day) => items.some((item) => item.day_group === day)),
    };
  }
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  if (blogId) params.set('blog_id', blogId);
  params.set('limit', String(limit));
  return followFetch<FollowingArticlesResponse>(`${BASE}/articles?${params.toString()}`);
}

/** GET /api/v1/following/{blog_id}；未登录（401）返回 null，由 UI 展示登录入口。 */
export async function fetchFollowStatus(blogId: string): Promise<FollowStatus | null> {
  if (USE_MOCK) {
    const following = mockFollowing.has(blogId);
    return { blog_id: blogId, following, follower_count: following ? 1 : 0 };
  }
  try {
    return await followFetch<FollowStatus>(`${BASE}/${encodeURIComponent(blogId)}`);
  } catch (err) {
    if (err instanceof FollowError && err.status === 401) return null;
    throw err;
  }
}

/** POST /api/v1/following/{blog_id}（幂等）。 */
export async function followBlog(blogId: string): Promise<FollowStatus> {
  if (USE_MOCK) {
    mockFollowing.add(blogId);
    mockUnfollowed.delete(blogId);
    return { blog_id: blogId, following: true, follower_count: 1 };
  }
  return followFetch<FollowStatus>(`${BASE}/${encodeURIComponent(blogId)}`, { method: 'POST' });
}

/** DELETE /api/v1/following/{blog_id}（幂等）。 */
export async function unfollowBlog(blogId: string): Promise<FollowStatus> {
  if (USE_MOCK) {
    mockFollowing.delete(blogId);
    mockUnfollowed.add(blogId);
    return { blog_id: blogId, following: false, follower_count: 0 };
  }
  return followFetch<FollowStatus>(`${BASE}/${encodeURIComponent(blogId)}`, {
    method: 'DELETE',
  });
}
