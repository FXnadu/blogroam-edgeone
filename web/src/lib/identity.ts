/**
 * v0.3 邮箱一次性令牌身份（无账号 / 无 session / 无 cookie）
 * ---------------------------------------------------------------------------
 * 身份由邮箱一次性令牌证明；令牌只存 localStorage（隐藏降级，非权限边界），
 * 每次写请求随 X-Email-Token 出示，服务端用后即焚并在响应头链式续期下一枚。
 *
 * 三类用途严格隔离（服务端校验）：
 *   verify_email  入驻 / 认领等前台写操作
 *   edit_blog     已认领博主编辑指定博客（绑定 blog_id）
 *   admin         仅 ADMIN_EMAILS 白名单可申请，用于 /api/v1/admin/*
 *
 * 前端门控（console-access.ts / submit 页）只是提示；真正权限边界在服务端。
 */

export type TokenPurpose = 'verify_email' | 'edit_blog' | 'admin';

const EDIT_KEY = 'blogroam:email-token';
const ADMIN_KEY = 'blogroam:admin-token';
const EMAIL_KEY = 'blogroam:email';
const HEADER = 'X-Email-Token';

/** 令牌失效事件：写操作收到 401 时广播，页面据此提示重新验证邮箱。 */
export const IDENTITY_EXPIRED_EVENT = 'blogroam:identity-expired';

export class AuthError extends Error {
  status: number;
  code: string;

  constructor(message: string, status: number, code = '') {
    super(message);
    this.name = 'AuthError';
    this.status = status;
    this.code = code;
  }
}

function storage(): Storage | null {
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

export function getEditToken(): string | null {
  return storage()?.getItem(EDIT_KEY) || null;
}

export function getAdminToken(): string | null {
  return storage()?.getItem(ADMIN_KEY) || null;
}

export function getEmail(): string | null {
  return storage()?.getItem(EMAIL_KEY) || null;
}

export function setEditToken(token: string, email?: string): void {
  const s = storage();
  if (!s) return;
  s.setItem(EDIT_KEY, token);
  if (email) s.setItem(EMAIL_KEY, email);
}

export function setAdminToken(token: string, email?: string): void {
  const s = storage();
  if (!s) return;
  s.setItem(ADMIN_KEY, token);
  if (email) s.setItem(EMAIL_KEY, email);
}

export function clearTokens(): void {
  const s = storage();
  if (!s) return;
  s.removeItem(EDIT_KEY);
  s.removeItem(ADMIN_KEY);
  s.removeItem(EMAIL_KEY);
}

function parseError(body: unknown, status: number): AuthError {
  const err = (body as { error?: { code?: string; message?: string } } | null)?.error;
  return new AuthError(err?.message || `请求失败（${status}）`, status, err?.code || '');
}

/** 申请邮箱一次性令牌并发送含链接的邮件（防枚举：任意邮箱均返回 202）。 */
export async function requestEmailToken(
  email: string,
  purpose: TokenPurpose,
  blogId?: string
): Promise<void> {
  const res = await fetch('/api/v1/email/verify', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify({ email, purpose, blog_id: blogId || '' }),
  });
  if (!res.ok) {
    let body: unknown = null;
    try {
      body = await res.json();
    } catch {
      // 非 JSON 错误体保留默认文案
    }
    throw parseError(body, res.status);
  }
}

/** 邮件里的 /api/v1/edit/{token} 落点：用后即焚换取新的编辑凭证。 */
export async function exchangeEditToken(token: string): Promise<{
  email: string;
  blog_id: string;
  edit_token: string;
}> {
  const res = await fetch(`/api/v1/edit/${encodeURIComponent(token)}`, {
    headers: { Accept: 'application/json' },
  });
  if (!res.ok) {
    let body: unknown = null;
    try {
      body = await res.json();
    } catch {
      // 非 JSON 错误体保留默认文案
    }
    throw parseError(body, res.status);
  }
  const data = (await res.json()) as {
    email: string;
    blog_id: string;
    edit_token: string;
  };
  setEditToken(data.edit_token, data.email);
  // 令牌绝不留在 URL 里（防历史记录 / Referer 泄露）。
  const url = new URL(window.location.href);
  if (url.searchParams.has('token')) {
    url.searchParams.delete('token');
    window.history.replaceState(null, '', url.pathname + url.search + url.hash);
  }
  return data;
}

/** 后台邮件里的 ?token=...：用 admin 令牌换取后台访问凭证。 */
export async function exchangeAdminToken(token: string): Promise<{
  email: string;
  admin_token: string;
}> {
  const res = await fetch('/api/v1/admin/session', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify({ token }),
  });
  if (!res.ok) {
    let body: unknown = null;
    try {
      body = await res.json();
    } catch {
      // 非 JSON 错误体保留默认文案
    }
    throw parseError(body, res.status);
  }
  const data = (await res.json()) as { email: string; admin_token: string };
  setAdminToken(data.admin_token, data.email);
  const url = new URL(window.location.href);
  if (url.searchParams.has('token')) {
    url.searchParams.delete('token');
    window.history.replaceState(null, '', url.pathname + url.search + url.hash);
  }
  return data;
}

/** 统一写请求出口：自动带令牌、保存链式续期的新令牌、401 时清理并广播。 */
export async function apiRequest<T = unknown>(
  path: string,
  init: RequestInit = {}
): Promise<T> {
  const isAdmin = path.startsWith('/api/v1/admin');
  const token = isAdmin ? getAdminToken() : getEditToken();
  const headers = new Headers(init.headers);
  headers.set('Accept', 'application/json');
  if (init.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  if (token) headers.set(HEADER, token);

  const res = await fetch(path, { ...init, headers });
  const next = res.headers.get(HEADER);
  if (next) {
    if (isAdmin) setAdminToken(next);
    else setEditToken(next);
  }
  if (!res.ok) {
    let body: unknown = null;
    try {
      body = await res.json();
    } catch {
      // 非 JSON 错误体保留默认文案
    }
    const err = parseError(body, res.status);
    if (res.status === 401) {
      clearTokens();
      document.dispatchEvent(new CustomEvent(IDENTITY_EXPIRED_EVENT, { detail: err }));
    }
    throw err;
  }
  // decide / offline / patch 等端点可能返回 200 且无响应体。
  const text = await res.text();
  if (!text || !text.trim()) return undefined as T;
  try {
    return JSON.parse(text) as T;
  } catch {
    return undefined as T;
  }
}
