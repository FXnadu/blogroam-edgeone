import type { FeedResponse, SearchResponse, BlogsResponse, BlogDetailResponse, BlogListItem } from '../types';

const MOCK_DELAY = 300;

function sleep(ms: number) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function mockFetch<T>(path: string): Promise<T> {
  const file = path.replace('/api/v1/', '').replace(/\//g, '-');
  const res = await fetch(`/mock/${file}.json`);
  if (!res.ok) {
    throw new Error(`mock fetch failed: ${res.status}`);
  }
  await sleep(MOCK_DELAY);
  return res.json() as Promise<T>;
}

export async function fetchFeed(cursor: string | null = null, limit: number = 30): Promise<FeedResponse> {
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return mockFetch<FeedResponse>(`/api/v1/feed?${params.toString()}`);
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
  return mockFetch<SearchResponse>(`/api/v1/search?${params.toString()}`);
}

export async function fetchBlogs(cursor: string | null = null, tag: string = '', limit: number = 30): Promise<BlogsResponse> {
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  if (tag) params.set('tag', tag);
  params.set('limit', String(limit));
  return mockFetch<BlogsResponse>(`/api/v1/blogs?${params.toString()}`);
}

export async function fetchBlog(id: string): Promise<BlogDetailResponse> {
  return mockFetch<BlogDetailResponse>(`/api/v1/blogs/${id}`);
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
  return mockFetch<any>(`/api/v1/blogs/${id}/articles?${params.toString()}`);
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
