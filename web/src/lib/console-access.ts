/**
 * 管理后台的入口身份判定（v0.3 邮箱一次性令牌）
 * ---------------------------------------------------------------------------
 * 站点是 Astro 静态构建，读不到 localStorage（v0.3 也不再有会话）。
 * 管理员通过邮件里的 ?token=... 进入 /admin，本模块把令牌换取后台访问凭证
 * 并存入 localStorage；后续每个写请求都带 X-Email-Token，服务端校验
 * purpose=admin + ADMIN_EMAILS 白名单。
 *
 * 输出三种明确状态：
 *   checking     首帧，尚未确认（由 ConsoleLayout 的 is:inline 脚本同步写入）
 *   granted      本地持有 admin 令牌，显示后台内容
 *   guest        尚未取得令牌，显示「发送管理员邮件」说明页
 *   unavailable  换取令牌时服务异常，显示可重试说明页
 *
 * 安全边界：这只是展示层门控，不是权限控制。所有 /api/v1/admin/* 端点
 * 在服务端 requireAdmin 校验 purpose=admin + 邮箱白名单（X-04）；401 时
 * identity.ts 会清令牌并广播 IDENTITY_EXPIRED_EVENT，布局随即落回 guest。
 */
import {
  exchangeAdminToken,
  getAdminToken,
  getEmail,
  clearTokens,
  IDENTITY_EXPIRED_EVENT,
} from './identity.ts';

export type ConsoleAccessState = 'checking' | 'granted' | 'guest' | 'unavailable';

export interface ConsoleAccess {
  state: ConsoleAccessState;
  /** granted 时是本地记录的管理员邮箱（仅展示，不作权限依据）。 */
  email: string | null;
}

export const CONSOLE_ACCESS_EVENT = 'blogroam:console-access';

const CACHE_KEY = '__blogRoamConsoleAccess';

type ConsoleDocument = Document & {
  [CACHE_KEY]?: Promise<ConsoleAccess>;
};

/** 与 AdminIsland 同口径的本地预览：dev 且 ?preview=1 时用 mock 数据看后台。 */
function isPreview(): boolean {
  return (
    import.meta.env.DEV &&
    new URLSearchParams(window.location.search).get('preview') === '1'
  );
}

function publish(result: ConsoleAccess): ConsoleAccess {
  document.documentElement.dataset.consoleAccess = result.state;
  document.dispatchEvent(new CustomEvent<ConsoleAccess>(CONSOLE_ACCESS_EVENT, { detail: result }));
  return result;
}

/** 取本页唯一的身份判定结果；布局与 island 共享同一个 in-flight Promise。 */
export function resolveConsoleAccess(): Promise<ConsoleAccess> {
  const doc = document as ConsoleDocument;
  if (!doc[CACHE_KEY]) {
    doc[CACHE_KEY] = (async (): Promise<ConsoleAccess> => {
      if (isPreview()) return publish({ state: 'granted', email: null });

      const urlToken = new URLSearchParams(window.location.search).get('token');
      if (urlToken) {
        try {
          const data = await exchangeAdminToken(urlToken);
          return publish({ state: 'granted', email: data.email });
        } catch {
          // 令牌失效 / 已用 / 过期：落回 guest 说明页，不猜身份。
          return publish({ state: 'guest', email: null });
        }
      }

      if (getAdminToken()) {
        return publish({ state: 'granted', email: getEmail() });
      }
      return publish({ state: 'guest', email: null });
    })();
  }
  return doc[CACHE_KEY]!;
}

/** unavailable 页的「重试」：丢弃缓存，回到 checking 后重新核验一次。 */
export function retryConsoleAccess(): Promise<ConsoleAccess> {
  delete (document as ConsoleDocument)[CACHE_KEY];
  document.documentElement.dataset.consoleAccess = 'checking';
  return resolveConsoleAccess();
}

/** 清除本地令牌并重新核验（后台「清除令牌」按钮 / 401 事件）。 */
export function revokeConsoleAccess(): Promise<ConsoleAccess> {
  clearTokens();
  return retryConsoleAccess();
}

/** 监听写操作 401：令牌失效时立刻从 granted 切回 guest 说明页。 */
export function watchIdentityExpiry(): void {
  document.addEventListener(IDENTITY_EXPIRED_EVENT, () => {
    void revokeConsoleAccess();
  });
}
