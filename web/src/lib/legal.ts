/**
 * 站点唯一对外联系邮箱。
 *
 * 2026-11-17 起写死为 hello@blogroam.com：关于页、条款、隐私政策、账号绑定
 * 说明与问题反馈页都从这里取值，不再跟随构建期环境变量。站点只有一个正式
 * 联系地址，写死才能保证改一处不会在另一页留下旧地址。
 *
 * 注意：后端反馈收件人由 FEEDBACK_TO_EMAIL 单独配置（默认同址
 * hello@blogroam.com）。它是运行期配置、不出现在前台，因此与本常量分开；
 * 换邮箱时要同时改这里与 platform/config 的 DefaultFeedbackTo。
 */
export const CONTACT_EMAIL = 'hello@blogroam.com';
