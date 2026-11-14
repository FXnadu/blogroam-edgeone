/**
 * 移动端适配层的会话探针（本层内部共享，可随整层一起移除）
 * ---------------------------------------------------------------------------
 * 背景：
 * - 站点是 Astro 静态构建（无 adapter），构建期读不到 HttpOnly cookie 会话，
 *   登录态只能由客户端 GET /api/v1/auth/me 确认。
 * - 底栏、页脚门控与 /me 页都要用同一份登录态。若各自调用 me()，移动端
 *   每页会多出 2~3 次相同的轻量请求；更重要的是三处可能拿到不同结果。
 *
 * 为什么缓存在 document 上，而不是模块作用域：
 * - Astro 会把各组件的 <script> 分别打包成独立 bundle，模块级变量不保证
 *   跨 bundle 共享；document 是同一页面内唯一可靠的共享点。
 * - 探针是「一次 in-flight Promise」：谁先调用谁创建，后调用者复用同一个
 *   Promise，与两个 bundle 的执行先后无关。
 *
 * 失败口径（fail-closed）：401 由 me() 转成 null，网络异常 / 5xx 也回落 null，
 * 一律视为未登录——宁可暂时不显示「提交 / 进驻」入口，也不向未确认身份的
 * 会话暴露需要登录的功能。禁用 JS 时同样保持隐藏（与 /submit 页 noscript
 * 「提交入驻需要启用 JavaScript」的既有口径一致）。
 *
 * 缓存随 document 销毁而消失（页面导航 / 刷新）；退出登录时显式清理一次，
 * 避免 bfcache 恢复时复用旧会话结果。
 */
import { me, type Me } from './auth.ts';

const CACHE_KEY = '__blogRoamSessionProbe';

type SessionDocument = Document & {
  [CACHE_KEY]?: Promise<Me | null>;
};

/** 取得本页唯一的登录态结果；me() 直接复用 lib/auth.ts，不重复实现请求逻辑。 */
export function sessionProbe(): Promise<Me | null> {
  const doc = document as SessionDocument;
  if (!doc[CACHE_KEY]) {
    doc[CACHE_KEY] = me().catch(() => null);
  }
  return doc[CACHE_KEY];
}

/** 退出登录成功后调用：清掉缓存，后续若仍停留在本页会重新探测。 */
export function clearSessionProbe(): void {
  delete (document as SessionDocument)[CACHE_KEY];
}
