/**
 * 认证端 API 封装（F-04 / UC-04-11 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - 默认走运行时 /api/v1/auth/*（Go 后端，同源 HttpOnly cookie 会话）；
 *   与 src/lib/api.ts 一致：PUBLIC_USE_MOCK=1 时用于无后端的离线联调。
 * - 认证依赖真实 cookie 会话，mock 目录下没有（也不该有）账号 / 会话样例，
 *   因此 mock 模式不伪造任何登录态或用户信息：me() 视为未登录，写操作仅让
 *   前端流程可走通、不产生任何可展示数据（页面统一文案不依赖响应内容）。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }，统一解析并
 *   抛出携带 HTTP 状态与 code 的 AuthError（对齐 src/lib/admin.ts 的风格）。
 * - redirect_to 白名单按 F-04 §6 / E-04-12：只允许站内相对路径，拒绝绝对
 *   URL 与 // 协议相对地址；非法值回落到 /，不报错，防开放重定向。
 */

const USE_MOCK = import.meta.env.PUBLIC_USE_MOCK === '1';
const BASE = '/api/v1/auth';

/**
 * 登录入口（2026-11-15 前后台入口隔离）。账号与会话只有一套，共用同一个
 * 数据库；scope 只声明「这次从哪个入口签发」，由服务端写进会话：
 *   reader  = 面向读者的 /login，管理员账号会被服务端拒绝；
 *   console = 管理后台 /admin/login，非管理员账号会被服务端拒绝。
 * 所有封装默认 reader，后台登录页必须显式传 console——漏传不会意外提权。
 */
export type LoginScope = 'reader' | 'console';
export const READER_SCOPE: LoginScope = 'reader';
export const CONSOLE_SCOPE: LoginScope = 'console';

/* ------------------------------- 响应类型 -------------------------------- */

/** GET /api/v1/auth/me → { id, display_name, role, ... }（F-04 §6 / v0.2）。 */
export interface Me {
  id: string;
  display_name: string;
  role: string;
  /** 会话签发入口（reader / console）；后台门控据此与 role 一起判定。旧后端可能不返回。 */
  scope?: string;
  /** F-04 v0.2：身份标记与本人邮箱。旧后端可能不返回，故可选。 */
  email?: string;
  has_github?: boolean;
  has_email?: boolean;
  /** F-04 v0.6：是否已设置密码。旧后端可能不返回，故可选。 */
  has_password?: boolean;
  /** F-04 v0.9：头像外链（用户自填或 GitHub 带入）；空串 / 缺省 = 用昵称首字。 */
  avatar_url?: string;
  /** F-04 v0.13：待执行注销的时间（unix 秒），0 / 缺省 = 没有待执行注销；
   *  非零时账号进入冷静期，到期由后台匿名化。 */
  deletion_scheduled_at?: number;
}

export interface MagicLinkResult {
  sent: boolean;
}

/** 携带 HTTP 状态与错误码，供 UI 区分 401/403/503 并展示 message。 */
export class AuthError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = 'AuthError';
    this.status = status;
    this.code = code;
  }
}

/* --------------------------- redirect_to 白名单 -------------------------- */

/**
 * F-04 §6 / E-04-12：读者端只允许站内相对路径白名单
 *   / 、/blogs（含子路径，对应博客详情页）、/dashboard（含 /dashboard/*）、
 *   /submit（入驻提交页，F-06 未登录回流落点）、
 *   /following（F-13 关注页）、/blocks（F-14 隐藏清单页）、
 *   /account（F-04 v0.2 账号页，精确路径）。
 * 绝对 URL、// 协议相对地址、反斜杠、控制字符一律回落到 /，不报错。
 * 注意 1：/account/bind/* 是后端内部绑定凭证前缀，不属于公开白名单。
 * 注意 2（2026-11-15）：/admin、/admin/login、/ops 一律不接受——面向读者的
 *   这一端不允许出现任何通往后台的落点。后台登录页用固定的 /admin，由服务端
 *   的 console 白名单单独放行；两边白名单必须一起改，不要单边放宽这里。
 */
export function normalizeRedirectTo(value: string | null | undefined): string {
  const raw = (value ?? '').trim();
  if (!raw || !raw.startsWith('/') || raw.startsWith('//')) return '/';
  if (raw.includes('\\') || /[\u0000-\u001F\u007F]/.test(raw)) return '/';

  // 只取 pathname 做白名单校验；站内 query / hash 原样保留为登录落点。
  const qIndex = raw.search(/[?#]/);
  const pathname = qIndex === -1 ? raw : raw.slice(0, qIndex);

  const allowed =
    pathname === '/' ||
    pathname === '/blogs' || pathname.startsWith('/blogs/') ||
    pathname === '/dashboard' || pathname.startsWith('/dashboard/') ||
    pathname === '/submit' || pathname.startsWith('/submit/') ||
    pathname === '/following' || // F-13 关注页
    pathname === '/blocks' || // F-14 隐藏清单页（精确路径）
    pathname === '/account'; // 精确路径；/account/bind/* 是后端内部凭证，拒绝
  return allowed ? raw : '/';
}

/* ------------------------------- 内部工具 -------------------------------- */

/** 所有认证端请求的唯一出口（同源 cookie 会话）。 */
async function authFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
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
    throw new AuthError(res.status, message, code);
  }

  // logout 可能返回 200 且无响应体。
  const text = await res.text();
  if (!text || !text.trim()) return undefined as T;
  try {
    return JSON.parse(text) as T;
  } catch {
    return undefined as T;
  }
}

/* -------------------------------- 端点函数 ------------------------------- */

/** GET /auth/me；401（未登录 / 会话失效）返回 null，其余错误抛出。 */
export async function me(): Promise<Me | null> {
  // mock 模式没有真实会话，也不伪造账号：一律视为未登录。
  if (USE_MOCK) return null;
  try {
    return await authFetch<Me>(`${BASE}/me`);
  } catch (err) {
    if (err instanceof AuthError && err.status === 401) return null;
    throw err;
  }
}

/**
 * POST /auth/magic-link。后端无论账号是否存在都返回同一个 {"sent":true}
 * （F-04 §6 防邮箱枚举），因此这里忽略响应体，UI 统一展示同一文案。
 */
export async function requestMagicLink(
  email: string,
  redirectTo: string,
  scope: LoginScope = READER_SCOPE,
): Promise<void> {
  // 离线联调：不产生任何账号 / 会话 / 可展示数据，仅让前端流程可走通。
  if (USE_MOCK) return;
  // scope 随一次性验证码凭证落库：后续 verify-code 从凭证读，请求体改不了。
  await authFetch<MagicLinkResult>(`${BASE}/magic-link`, {
    method: 'POST',
    body: JSON.stringify({ email, redirect_to: redirectTo, scope }),
  });
}

/** POST /auth/magic-link/verify-code 的成功响应（F-04 v0.4）。 */
export interface VerifyCodeResult {
  ok: boolean;
  /** 服务端白名单净化后的站内落点；前端跳转用它，不用本地推测。 */
  redirect_to: string;
}

/**
 * POST /auth/magic-link/verify-code —— 邮箱验证码登录（F-04 v0.4；v0.5 起唯一邮箱登录方式）。
 * 验证码由服务端从一次性凭证派生，用后即焚；错误抛 AuthError
 * （E-04-08 已使用 / E-04-09 过期 / E-04-05 邮箱非法），message 可直接展示。
 */
export async function verifyMagicCode(email: string, code: string): Promise<VerifyCodeResult> {
  if (USE_MOCK) return { ok: true, redirect_to: '/' };
  return authFetch<VerifyCodeResult>(`${BASE}/magic-link/verify-code`, {
    method: 'POST',
    body: JSON.stringify({ email, code }),
  });
}

/* ------------------------------ 密码登录（F-04 v0.6）--------------------- */

/**
 * POST /auth/password/login —— 邮箱 + 密码登录（F-04 v0.6）。
 * 只对「已绑定邮箱且已设置密码」的账号有效；失败统一 401 E-04-18
 * （不区分账号不存在 / 未设密码 / 密码错误，防枚举），message 可直接展示。
 * 成功后服务端下发新会话 cookie，redirect_to 为白名单净化后的站内落点。
 */
export async function loginPassword(
  email: string,
  password: string,
  redirectTo: string,
  scope: LoginScope = READER_SCOPE,
): Promise<VerifyCodeResult> {
  if (USE_MOCK) return { ok: true, redirect_to: '/' };
  return authFetch<VerifyCodeResult>(`${BASE}/password/login`, {
    method: 'POST',
    body: JSON.stringify({ email, password, redirect_to: redirectTo, scope }),
  });
}

/**
 * POST /auth/password —— 为当前登录账号设置 / 修改密码（F-04 v0.6）。
 * - 首次设置：currentPassword 传空串（登录会话即证明）；
 * - 修改：必须带当前密码（E-04-20 旧密码错 / E-04-19 强度不足抛 AuthError）。
 */
export async function setPassword(newPassword: string, currentPassword = ''): Promise<void> {
  // 离线联调：不产生任何账号 / 会话数据，仅让前端流程可走通。
  if (USE_MOCK) return;
  await authFetch(`${BASE}/password`, {
    method: 'POST',
    body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
  });
}

/* ------------------------------ 账号资料（F-04 v0.7）--------------------- */

export interface UpdateMeResult {
  ok: boolean;
  /** 服务端 trim 后的昵称；前端用它同步昵称与首字头像。 */
  display_name: string;
}

/**
 * PATCH /auth/me —— 修改当前账号昵称（昵称首字是头像的兜底显示）。
 * 空 / 超过 40 字符 / 含控制字符会抛 AuthError（E-04-21）。
 */
export async function updateDisplayName(displayName: string): Promise<UpdateMeResult> {
  if (USE_MOCK) return { ok: true, display_name: displayName.trim() };
  return authFetch<UpdateMeResult>(`${BASE}/me`, {
    method: 'PATCH',
    body: JSON.stringify({ display_name: displayName }),
  });
}

/**
 * POST /auth/email/bind —— F-04 v0.2 登录态绑定：为**当前已登录账号**申请
 * 一封带绑定意图的一次性链接。与公开登录申请不同，这里需要有效会话；
 * 邮箱被其它账号占用等冲突会在点链接时以 409 E-04-16 呈现。
 */
export async function requestEmailBind(email: string): Promise<void> {
  if (USE_MOCK) return;
  await authFetch<MagicLinkResult>(`${BASE}/email/bind`, {
    method: 'POST',
    body: JSON.stringify({ email }),
  });
}

/**
 * POST /auth/email/change/code —— F-04 v0.11 换绑邮箱：向**当前邮箱**发验证码。
 * 仅无密码账号需要这一步；有密码的账号直接提交当前密码。
 */
export async function requestEmailChangeCode(): Promise<void> {
  if (USE_MOCK) return;
  await authFetch<MagicLinkResult>(`${BASE}/email/change/code`, {
    method: 'POST',
    body: JSON.stringify({}),
  });
}

/**
 * POST /auth/email/change —— F-04 v0.11 换绑邮箱第一步。
 * 已设密码传 password，未设密码传发到当前邮箱的 code；旧身份校验通过后
 * 服务端向新邮箱发确认链接（点击链接才真正替换邮箱）。
 * 失败：E-04-20 当前密码错 / E-04-08、E-04-09 验证码失效 / E-04-16 邮箱被占用。
 */
export async function requestEmailChange(input: {
  email: string;
  password?: string;
  code?: string;
}): Promise<void> {
  if (USE_MOCK) return;
  await authFetch<MagicLinkResult>(`${BASE}/email/change`, {
    method: 'POST',
    body: JSON.stringify(input),
  });
}

/** POST /auth/logout → 清 cookie（F-04 §6 / B-04-07）。 */
export async function logout(): Promise<void> {
  if (USE_MOCK) return;
  await authFetch<void>(`${BASE}/logout`, { method: 'POST' });
}

/* ------------------------------ 自助注销（F-04 v0.13 冷静期）---------------- */

/**
 * POST /account/delete/request —— 申请注销当前账号（UC-04-18）。
 * 注销不再即时生效，而是进入 7 天冷静期：服务端校验旧身份后把
 * deletion_scheduled_at 设为 now + 7d，到期由后台循环真正匿名化。
 *
 * 身份校验口径（与换绑邮箱一致）：
 *   - 已设密码 → 传 password；
 *   - 未设密码但已绑定邮箱 → 先调 requestEmailChangeCode() 发验证码，再传 code；
 *   - 纯 GitHub 账号（无密码、无邮箱）→ 不传任何字段，会话本身即所有权证明。
 *
 * 返回 { scheduled_at }（unix 秒 UTC），供前端展示冷静期到期时间。
 * 失败：E-04-20 当前密码错 / E-04-08、E-04-09 验证码失效 / E-04-26 最后一个管理员。
 */
export async function requestAccountDeletion(input: {
  password?: string;
  code?: string;
}): Promise<{ scheduled_at: number }> {
  if (USE_MOCK) return { scheduled_at: Math.floor(Date.now() / 1000) + 7 * 24 * 3600 };
  return authFetch<{ scheduled_at: number }>('/api/v1/account/delete/request', {
    method: 'POST',
    body: JSON.stringify(input),
  });
}

/**
 * POST /account/delete/cancel —— 取消待执行的注销（冷静期内可随时撤销）。
 * 成功后 deletion_scheduled_at 被清掉，账号恢复正常态。
 */
export async function cancelAccountDeletion(): Promise<void> {
  if (USE_MOCK) return;
  await authFetch<void>('/api/v1/account/delete/cancel', { method: 'POST' });
}

/* ------------------------------ GitHub 入口 ------------------------------ */

/** GET /api/v1/auth/github/start 的站内相对 URL（正常返回 302 到 GitHub）。 */
export function githubStartUrl(redirectTo: string, scope: LoginScope = READER_SCOPE): string {
  const params = new URLSearchParams({ redirect_to: redirectTo, scope });
  return `${BASE}/github/start?${params.toString()}`;
}

export type GithubProbe =
  | { kind: 'redirect'; url: string }
  | { kind: 'unconfigured' }
  | { kind: 'unavailable'; message: string };

/**
 * 探测 GitHub 登录是否可用，避免直接导航撞上 503 页面（既不友好也像崩溃）：
 * - 已配置凭据 → 302（redirect:'manual' 下表现为 opaqueredirect）→ kind=redirect；
 * - 未配置凭据 → 503 E-04-04 → kind=unconfigured（页面提示「GitHub 登录暂未配置」）；
 * - 其它错误 / 网络异常 → kind=unavailable（「GitHub 暂时不可用，请稍后或用邮箱登录」）。
 *
 * 注意：探测本身会让后端写一次 oauth_state（F-04 §6），该 state 用后即焚、
 * 不影响随后真正的导航登录；这是换取可理解提示的既定代价。
 * opaqueredirect 无 body / Location 可读，故只判定「应跳转」，由页面用浏览器
 * 导航重新发起该 URL 真正落地。
 */
export async function probeGithubLogin(redirectTo: string, scope: LoginScope = READER_SCOPE): Promise<GithubProbe> {
  if (USE_MOCK) {
    return { kind: 'unavailable', message: '当前为离线 mock 模式，GitHub 登录需连接后端。' };
  }
  return probeGithubUrl(githubStartUrl(redirectTo, scope));
}

/** GET /api/v1/auth/github/bind/start —— 为当前会话绑定 GitHub（F-04 v0.2）。 */
export function githubBindStartUrl(): string {
  return `${BASE}/github/bind/start`;
}

/** 探测「绑定 GitHub」是否可用；与登录探测共用同一套判定。 */
export async function probeGithubBind(): Promise<GithubProbe> {
  if (USE_MOCK) {
    return { kind: 'unavailable', message: '当前为离线 mock 模式，绑定 GitHub 需连接后端。' };
  }
  return probeGithubUrl(githubBindStartUrl());
}

/** 探测逻辑的公共实现，url 必须来自上面的站内构造函数（不接受外部输入）。 */
async function probeGithubUrl(url: string): Promise<GithubProbe> {
  let res: Response;
  try {
    res = await fetch(url, { credentials: 'same-origin', redirect: 'manual' });
  } catch {
    return { kind: 'unavailable', message: 'GitHub 暂时不可用，请稍后或用邮箱登录。' };
  }

  // 302：手动重定向在浏览器里表现为 opaqueredirect（status 0，无 body）。
  if (res.type === 'opaqueredirect' || res.status === 0 || res.ok) {
    return { kind: 'redirect', url };
  }

  let code: string | undefined;
  let message: string | undefined;
  try {
    const body = (await res.json()) as { error?: { code?: string; message?: string } };
    code = body?.error?.code;
    message = body?.error?.message;
  } catch {
    // 非 JSON 错误体，保留默认文案
  }

  // 未配置 GitHub 凭据：503 / E-04-04（任务约定，提示「GitHub 登录暂未配置」）。
  if (res.status === 503 || code === 'E-04-04') {
    return { kind: 'unconfigured' };
  }
  return {
    kind: 'unavailable',
    message: message || 'GitHub 暂时不可用，请稍后或用邮箱登录。',
  };
}
