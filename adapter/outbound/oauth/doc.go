// Package oauth 是 driven 适配器：GitHub OAuth 授权码流程
// （state + S256 PKCE、固定 redirect_uri、token 不进日志；选型 2.5 / X-04 S-04）。
//
// 凭据（OAUTH_CLIENT_ID / OAUTH_CLIENT_SECRET / OAUTH_REDIRECT_URI）由组合根
// 从 platform/config 注入；Configured() 为 false 时 /auth/github/start 返回
// 明确错误而非 panic。token 交换与 /user 取身份共用一个带超时的 net/http
// 客户端，失败即熔断、不重试（F-04 E-04-04）。
package oauth
