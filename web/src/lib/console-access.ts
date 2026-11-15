/**
 * 管理后台的入口身份判定（唯一一次会话探测）
 * ---------------------------------------------------------------------------
 * 站点是 Astro 静态构建（无 adapter），构建期读不到 HttpOnly cookie 会话，
 * 登录态只能由客户端 GET /api/v1/auth/me 确认。因此后台把「谁能看到后台」
 * 收敛成这一处，输出五种明确状态：
 *
 *   checking     首帧，尚未确认（由 ConsoleLayout 的 is:inline 脚本同步写入）
 *   granted      role=admin 且会话从后台入口签发（scope=console），显示后台内容
 *   guest        未登录 / 会话失效，显示「这是管理后台」说明页
 *   forbidden    已登录但不是管理员，或会话不是后台入口签发的，显示说明页
 *   unavailable  身份服务异常，显示「暂时无法核验权限」+ 重试
 *
 * 为什么缓存挂在 document 上：Astro 会把布局与各个 island 的 <script> 打成
 * 独立 bundle，模块级变量不保证跨 bundle 共享；document 是同一页面内唯一可靠
 * 的共享点。一次 in-flight Promise 让布局、AdminIsland、OpsIsland 复用同一份
 * 结果，既避免重复请求，也避免三处拿到互相矛盾的登录态。
 *
 * 安全边界：这只是**展示层门控**，不是权限控制。所有 /api/v1/admin/* 端点
 * 在服务端 requireAdmin 同时校验 role=admin 与 scope=console（X-04 / F-08），
 * 即便前端被绕过也拿不到数据。islands 里原有的 401/403 处理仍保留，作为
 * 会话中途失效的二次防线。
 *
 * 前台不使用本模块；后台也不引用 lib/mobile-session.ts（那是移动端独立层的
 * 内部探针，可随该层整体移除）。两套布局互不依赖。
 */
import { me, type Me } from './auth.ts';

export type ConsoleAccessState =
  | 'checking'
  | 'granted'
  | 'guest'
  | 'forbidden'
  | 'unavailable';

export interface ConsoleAccess {
  state: ConsoleAccessState;
  /** granted / forbidden 时是已登录账号；guest / unavailable 为 null。 */
  user: Me | null;
}

/** 布局与 island 若需要订阅状态变化，监听这个事件（detail 为 ConsoleAccess）。 */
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

/**
 * 取本页唯一的身份判定结果。谁先调用谁发起请求，后调用者复用同一个 Promise，
 * 与布局 / island 脚本的执行先后无关。
 */
export function resolveConsoleAccess(): Promise<ConsoleAccess> {
  const doc = document as ConsoleDocument;
  if (!doc[CACHE_KEY]) {
    doc[CACHE_KEY] = (async (): Promise<ConsoleAccess> => {
      // 预览模式不伪造用户对象：只放行展示，island 自己用 mock 数据。
      if (isPreview()) return publish({ state: 'granted', user: null });

      let user: Me | null;
      try {
        user = await me();
      } catch {
        // 网络异常 / 5xx：与权限问题区分开，给可重试的说明页，不猜身份。
        return publish({ state: 'unavailable', user: null });
      }

      if (!user) return publish({ state: 'guest', user: null });
      // 与服务端 requireAdmin 同口径：role 不再是唯一依据，前台签发的会话
      // （scope=reader）即便角色是 admin 也不放行后台。
      if (user.role !== 'admin' || user.scope !== 'console') {
        return publish({ state: 'forbidden', user });
      }
      return publish({ state: 'granted', user });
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
