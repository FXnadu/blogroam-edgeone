import type { FeedResponse, SearchResponse, BlogsResponse, BlogDetailResponse, BlogListItem } from '../types';

// 数据来源（T-3.5 / 选型 2.6）：默认走运行时 /api/v1/*（Go 后端）；
// 设 PUBLIC_USE_MOCK=1 时回落 /mock/*.json（仅前端联调 / 无后端环境）。
// 生产形态由 Caddy 静态直发 dist 并把 /api 反代到 Go（deploy/Caddyfile）；
// astro dev 的 /api 代理见 astro.config.mjs。
const USE_MOCK = import.meta.env.PUBLIC_USE_MOCK === '1';

const MOCK_DELAY = 300;

function sleep(ms: number) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function mockFileFromPath(path: string): string {
  // strip query string
  const pathname = path.split('?')[0];
  const segments = pathname.replace(/^\/api\/v1\/?/, '').split('/').filter(Boolean);

  if (segments[0] === 'blogs' && segments.length === 2) {
    return 'blog';
  }
  if (segments[0] === 'blogs' && segments.length === 3 && segments[2] === 'articles') {
    return 'blog-articles';
  }
  return segments[0] ?? 'unknown';
}

async function mockFetch<T>(path: string): Promise<T> {
  const file = mockFileFromPath(path);
  const res = await fetch(`/mock/${file}.json`);
  if (!res.ok) {
    throw new Error(`mock fetch failed: ${res.status}`);
  }
  await sleep(MOCK_DELAY);
  return res.json() as Promise<T>;
}

/** 带 HTTP 状态码的接口错误，供调用方区分限流（429）等可预期失败。 */
export class ApiError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

// apiFetch 是唯一出口：真实走 /api/v1/*（契约 X-01 v1.0），mock 走
// web/public/mock/*.json（与 testdata/api/v1/ 同源的共享样例）。
async function apiFetch<T>(path: string): Promise<T> {
  if (USE_MOCK) {
    return mockFetch<T>(path);
  }
  const res = await fetch(path, { headers: { Accept: 'application/json' } });
  if (!res.ok) {
    // X-03 §1：错误体 {error:{code,message,request_id}}；展示 message。
    let message = `请求失败（${res.status}）`;
    try {
      const body = (await res.json()) as { error?: { message?: string } };
      if (body.error?.message) {
        message = body.error.message;
      }
    } catch {
      // 非 JSON 错误体，保留默认文案
    }
    throw new ApiError(message, res.status);
  }
  return res.json() as Promise<T>;
}

export async function fetchFeed(cursor: string | null = null, limit: number = 30): Promise<FeedResponse> {
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return apiFetch<FeedResponse>(`/api/v1/feed?${params.toString()}`);
}

export async function searchArticles(
  q: string = '',
  tag: string = '',
  cursor: string | null = null,
  limit: number = 30
): Promise<SearchResponse> {
  const params = new URLSearchParams();
  if (q) params.set('q', q);
  if (tag) params.set('tag', tag);
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return apiFetch<SearchResponse>(`/api/v1/search?${params.toString()}`);
}

/** tag = 文章派生标签；blogType = 博客自填类型（两套数据源，可叠加，F-2.5 v0.3）；
 *  q = 成员搜索关键词（博客名 / 域名 / 简介，独立于 /search 的文章搜索）。 */
export async function fetchBlogs(
  cursor: string | null = null,
  tag: string = '',
  limit: number = 30,
  blogType: string = '',
  q: string = ''
): Promise<BlogsResponse> {
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  if (tag) params.set('tag', tag);
  if (blogType) params.set('type', blogType);
  if (q) params.set('q', q);
  params.set('limit', String(limit));
  return apiFetch<BlogsResponse>(`/api/v1/blogs?${params.toString()}`);
}

export async function fetchBlog(id: string): Promise<BlogDetailResponse> {
  return apiFetch<BlogDetailResponse>(`/api/v1/blogs/${id}`);
}

export async function fetchBlogArticles(
  id: string,
  cursor: string | null = null,
  limit: number = 30
) {
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  return apiFetch<any>(`/api/v1/blogs/${id}/articles?${params.toString()}`);
}

export function statusText(status: BlogListItem['status']) {
  switch (status) {
    case 'normal':
      return '正常';
    case 'abnormal':
      return '源暂时不可用';
    case 'offline':
      return '已下架';
    default:
      return status;
  }
}
