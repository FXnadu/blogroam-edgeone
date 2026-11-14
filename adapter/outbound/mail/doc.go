// Package mail 是 driven 适配器：实现 port.Notifier 与 serve 进程内的
// 后台发信 worker（F-11；结构 §7「go mailworker.Run(...)」的落地处）。
//
// 当前实现（T-2.4 基础设施 + Q-09 落地，2026-11-14）：
//   - SmtpNotifier：SMTP 真实发信（wneessen/go-mail，选型 2.5）。凭据
//     齐备时由 serve 组合根注入；user:<id> 收件人经 EmailResolver 查
//     users.email，纯 GitHub 账号自动跳过邮件（站内提示照常）；
//   - LogNotifier：日志版 Notifier，收件人脱敏后记日志并视为发送成功。
//     未配置 SMTP 凭据时回落本实现，本地开发不受影响；
//   - RunWorker：扫描 pending/retry → 发送 → 指数退避重试 → 达上限置
//     failed 留痕 → 周期清理超保留期记录。只在 cmd/serve 组合根注册；
//     cmd/crawl 不注入 Notifier，进程内不存在邮件 I/O（UC-11-02）。
//
// 两份 Notifier 实现共用同一 port 与 worker，互不影响（F-11 §6）。
package mail
