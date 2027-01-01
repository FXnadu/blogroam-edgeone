// Package identity 承载 v0.3 去账号后的「邮箱一次性令牌」用例。
//
// 站上没有账号、会话与 Cookie；身份由一次性邮箱令牌证明，博客归属仍由
// 站点 challenge（rss_challenge / meta_tag）证明，两层独立。令牌三类用途
// （verify_email / edit_blog / admin）严格隔离，只存哈希、15 分钟 TTL、
// 用后即焚；管理员令牌只对 ADMIN_EMAILS 白名单内的邮箱签发。
//
// 本包只依赖 core/model、core/port 与标准库：store 与 notices 都是窄端口，
// 具体实现由组合根注入（结构 §5 依赖方向）。
package identity
