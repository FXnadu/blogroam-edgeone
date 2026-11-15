/**
 * 隐藏端 API 封装（F-14 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - 三个端点：GET /api/v1/blocks、POST|DELETE /api/v1/blocks/{blog_id}。
 *   全部走同源 HttpOnly cookie 会话；响应是用户态，不进公共缓存（E-12-06）。
 * - 关注、中性、隐藏是同一对 (user_id, blog_id) 的三态，前端不维护第二份名单：
 *   详情页状态与首页折叠判定都从 GET /blocks 的清单派生。
 * - 首页只在登录后拉一次清单并驻留内存；401 / 网络异常一律降级为空集，
 *   保持公共信息流原样，绝不因隐藏清单失败而拖垮首页。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }。
 */

import type { BlocksResponse, BlockItem, BlockStateResponse } from '../types';

const USE_MOCK = import.meta.env.PUBLIC_USE_MOCK === '1';
const BASE = '/api/v1/blocks';
const MOCK_DELAY = 200;

export class BlockError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = 'BlockError';
    this.status = status;
    this.code = code;
  }
}

async function blockFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  headers.set('Accept', 'application/json');
  const res = await fetch(path, { ...init, credentials: 'same-origin', headers });
  if (!res.ok) {
    let message = `请求失败（${res.status}）`;
    let code: string | undefined;
    try {
      const body = (await res.json()) as { error?: { code?: string; message?: string } };
      if (body?.error?.message) message = body.error.message;
      code = body?.error?.code;
    } catch {
      // 非 JSON 错误体，保留默认文案
    }
    throw new BlockError(res.status, message, code);
  }
  const text = await res.text();
  if (!text.trim()) return undefined as T;
  return JSON.parse(text) as T;
}

/* ------------------------------ mock 状态 -------------------------------- */
// mock 模式没有会话；用进程内集合让「隐藏 / 取消隐藏」在静态预览里可点。
// 初始清单一律取自 /mock/blocks.json（与 testdata/api/v1/ 同源），
// 避免预览与联调看到两份不同的样例。
const mockBlocks = new Map<string, BlockItem>();
let mockLoaded = false;

function sleep(ms: number) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function mockList(): Promise<BlockItem[]> {
  if (!mockLoaded) {
    mockLoaded = true;
    try {
      const res = await fetch('/mock/blocks.json');
      if (res.ok) {
        const data = (await res.json()) as BlocksResponse;
        for (const item of data.items) mockBlocks.set(item.blog_id, item);
      }
    } catch {
      // 没有 mock 文件时退回空清单：预览仍可正常隐藏 / 取消隐藏。
    }
  }
  await sleep(MOCK_DELAY);
  return [...mockBlocks.values()].sort((a, b) =>
    b.state_changed_at.localeCompare(a.state_changed_at)
  );
}

/**
 * GET /api/v1/blocks：返回当前用户的隐藏清单。
 * 返回 null 表示未登录（401），由调用方展示登录入口或保持公共流。
 */
export async function fetchBlockList(): Promise<BlockItem[] | null> {
  if (USE_MOCK) return mockList();
  try {
    const data = await blockFetch<BlocksResponse>(BASE);
    return data.items;
  } catch (err) {
    if (err instanceof BlockError && err.status === 401) return null;
    throw err;
  }
}

/**
 * 首页专用：任何失败都降级为空集，折叠只是呈现层增强，不能成为故障源。
 * 另加 1.5s 硬上限——清单请求卡住时首屏仍按公共流渲染，绝不拖慢 feed。
 * 清单只拉一次并驻留内存；超时后本页不再折叠（不重试、不闪烁）。
 */
const BLOCK_LIST_TIMEOUT = 1500;

export async function fetchBlockedIds(): Promise<Set<string>> {
  try {
    const items = await Promise.race([
      fetchBlockList(),
      new Promise<BlockItem[] | null>((resolve) =>
        setTimeout(() => resolve(null), BLOCK_LIST_TIMEOUT)
      ),
    ]);
    return new Set((items ?? []).map((item) => item.blog_id));
  } catch (err) {
    console.warn('[blocks] hidden list unavailable, feed stays public', err);
    return new Set();
  }
}

/** POST /api/v1/blocks/{blog_id}（幂等）；关注态会直接被覆盖为隐藏。 */
export async function blockBlog(blogId: string): Promise<void> {
  if (USE_MOCK) {
    mockBlocks.set(blogId, {
      blog_id: blogId,
      blog_name: `博客 ${blogId}`,
      state_changed_at: new Date().toISOString(),
    });
    return;
  }
  await blockFetch<BlockStateResponse>(`${BASE}/${encodeURIComponent(blogId)}`, {
    method: 'POST',
  });
}

/** DELETE /api/v1/blocks/{blog_id}（幂等）；回到中性，可逆且状态可见。 */
export async function unblockBlog(blogId: string): Promise<void> {
  if (USE_MOCK) {
    mockBlocks.delete(blogId);
    return;
  }
  await blockFetch<BlockStateResponse>(`${BASE}/${encodeURIComponent(blogId)}`, {
    method: 'DELETE',
  });
}
