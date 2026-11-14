// Package account 承载登录 / session / role：GitHub OAuth、邮箱魔法链接、
// 会话建立与注销（F-04 / T-2.1 / T-2.2 / T-2.3）。
//
// 边界：本包只依赖 core/model、core/port 与标准库，零框架、零 adapter 依赖。
// Store（持久化）、GitHubClient（外呼）、port.OutboxWriter（通知入队）与
// port.Clock（时钟）由组合根注入具体实现。
//
// 安全口径（X-04 S-02 / S-03 / S-04）：state / magic-link token / session
// token 由 crypto/rand 生成、只以 SHA-256 十六进制小写哈希入库；PKCE
// verifier 明文存 oauth_states（短 TTL、一次性、不进日志）；日志不记邮箱明文、
// token、state、verifier；redirect_to 只接受站内白名单相对路径；
// OAUTH_REDIRECT_URI 是固定配置值，不接受请求参数覆盖。
package account
