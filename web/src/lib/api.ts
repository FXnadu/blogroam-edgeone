import type { FeedResponse, SearchResponse, BlogsResponse, BlogDetailResponse, BlogListItem } from '../types';

// 数据来源：默认走 EdgeOne 云函数 GET /api/v1/read?op=...；
// 设 PUBLIC_USE_MOCK=1 时回落 /mock/*.json（仅前端联调 / 无后端环境）。
const USE_MOCK = import.meta.env.PUBLIC_USE_MOCK === '1';

const MOCK_DELAY = 300;

function sleep(ms: number) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function mockFileFromPath(path: string): string {
  // op 值即 mock 文件名：feed / search / blogs / blog / blog-articles
  const query = path.split('?')[1] ?? '';
  const op = new URLSearchParams(query).get('op');
  return op ?? 'unknown';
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

// ---- 会话级读缓存 ------------------------------------------------------
// 生产形态是静态 MPA：每次点击导航都是一次全新文档加载，岛重新挂载就重新
// 请求，内容区于是先出一帧骨架、几百毫秒后整屏换成列表——这就是「切换页面时
// 内容区重画一下」的来源。云函数对公开读返回 Cache-Control: max-age=60,
// s-maxage=300，但浏览器层不足以覆盖一次连续浏览，所以在 sessionStorage 里
// 自持一份：命中立刻渲染，同时后台回源刷新，下一次导航拿到的就是新数据。
//
// 白名单只认公开读（op 由 URL 决定），任何带身份或写操作的端点都不在这里。
const CACHEABLE_PREFIX = '/api/v1/read';
const CACHE_NS = 'blogroam:read:';
// 10 分钟：够覆盖一次连续浏览，又不至于让隔了很久重进的用户看到过期列表。
const CACHE_MAX_AGE = 10 * 60 * 1000;
// 单条上限，超出就不写：实测最大的两条是 feed 约 14KB、search(limit=30) 约 17KB，
// 离 256KB 很远。将来响应放宽超限也只是「不缓存」，功能不受影响。
const CACHE_MAX_BYTES = 256 * 1024;

function readCache<T>(key: string): T | undefined {
  try {
    const raw = sessionStorage.getItem(CACHE_NS + key);
    if (!raw) return undefined;
    const hit = JSON.parse(raw) as { t: number; d: T };
    if (Date.now() - hit.t > CACHE_MAX_AGE) {
      sessionStorage.removeItem(CACHE_NS + key);
      return undefined;
    }
    return hit.d;
  } catch {
    return undefined;
  }
}

function writeCache(key: string, data: unknown): void {
  try {
    const raw = JSON.stringify({ t: Date.now(), d: data });
    if (raw.length > CACHE_MAX_BYTES) return;
    sessionStorage.setItem(CACHE_NS + key, raw);
  } catch {
    // 隐私模式或配额已满：缓存不是功能依赖，丢掉即可。
  }
}

// requestJson 是唯一的真实出口（契约 X-01 v1.0）。
async function requestJson<T>(path: string): Promise<T> {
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

// apiFetch 是所有公开读接口的单一出口：mock 走 web/public/mock/*.json
// （与 testdata/api/v1/ 同源的共享样例），真实请求先查会话级读缓存。
async function apiFetch<T>(path: string): Promise<T> {
  if (USE_MOCK) {
    return mockFetch<T>(path);
  }
  if (!path.startsWith(CACHEABLE_PREFIX)) {
    return requestJson<T>(path);
  }

  const hit = readCache<T>(path);
  if (hit !== undefined) {
    // 后台刷新：失败不惊动用户（这份缓存下次还能用），成功则供下次导航渲染。
    void requestJson<T>(path).then(
      (fresh) => writeCache(path, fresh),
      () => {}
    );
    return hit;
  }
  const fresh = await requestJson<T>(path);
  writeCache(path, fresh);
  return fresh;
}

export async function fetchFeed(cursor: string | null = null, limit: number = 30): Promise<FeedResponse> {
  const params = new URLSearchParams({ op: 'feed' });
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return apiFetch<FeedResponse>(`/api/v1/read?${params.toString()}`);
}

export async function searchArticles(
  q: string = '',
  tag: string = '',
  cursor: string | null = null,
  limit: number = 30
): Promise<SearchResponse> {
  const params = new URLSearchParams({ op: 'search' });
  if (q) params.set('q', q);
  if (tag) params.set('tag', tag);
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return apiFetch<SearchResponse>(`/api/v1/read?${params.toString()}`);
}

/** blogTag = 博客自填标签（个人站已不再让站长填，保留参数以便调用方不改）；
 *  q = 站点目录搜索关键词（博客名 / 域名 / 简介，独立于 /search 的文章搜索）；
 *  page = 目录页码，从 1 开始：目录要能直接跳页、页码能分享，
 *  所以用页码而不是 cursor——第一页不带 page 参数，保持 URL 干净。 */
export async function fetchBlogs(
  page: number = 1,
  tag: string = '',
  limit: number = 30,
  blogTag: string = '',
  q: string = ''
): Promise<BlogsResponse> {
  const params = new URLSearchParams({ op: 'blogs' });
  if (page > 1) params.set('page', String(page));
  if (tag) params.set('tag', tag);
  if (blogTag) params.set('blog_tag', blogTag);
  if (q) params.set('q', q);
  params.set('limit', String(limit));
  return apiFetch<BlogsResponse>(`/api/v1/read?${params.toString()}`);
}

export async function fetchBlog(id: string): Promise<BlogDetailResponse> {
  const params = new URLSearchParams({ op: 'blog', id });
  return apiFetch<BlogDetailResponse>(`/api/v1/read?${params.toString()}`);
}

export async function fetchBlogArticles(
  id: string,
  cursor: string | null = null,
  limit: number = 30
) {
  const params = new URLSearchParams({ op: 'blog-articles', id });
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  return apiFetch<any>(`/api/v1/read?${params.toString()}`);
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
