/**
 * 条款与隐私政策共用的站点信息。
 *
 * CONTACT_EMAIL 是服务条款与隐私政策里唯一的正式联系入口：下架申请、
 * 认领申诉、账号注销、个人信息查询都指向它。上线前只改这一处即可，
 * 两个页面都会同步。
 *
 * 生产值由构建期环境变量 PUBLIC_CONTACT_EMAIL 注入（Astro 要求 PUBLIC_ 前缀）。
 * deploy/production/build-release.sh 会强制校验该变量不是示例地址，并在构建后
 * 扫描产物里是否还残留 hello@example.com——带占位值上线的产物会被直接拒绝。
 *
 * 未配置时回落下面的占位值，仅供本地开发预览两个法务页面的排版。
 */
const configured = String(import.meta.env.PUBLIC_CONTACT_EMAIL ?? '').trim();

export const CONTACT_EMAIL = configured || 'hello@example.com';
