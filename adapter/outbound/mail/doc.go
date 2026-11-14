// Package mail 是 driven 适配器：实现 port.Notifier 与 serve 进程内的
// 后台发信 worker（F-11；结构 §7「go mailworker.Run(...)」的落地处）。
//
// 当前实现（T-2.4 基础设施）：
//   - LogNotifier：日志版 Notifier，收件人脱敏后记日志并视为发送成功。
//     真实邮件通道（wneessen/go-mail 或第三方 API）随 Q-09 定案引入，
//     届时本包新增 smtp.go，端口与调用方不动（F-11 §6 / 选型 2.5）；
//   - RunWorker：扫描 pending/retry → 发送 → 指数退避重试 → 达上限置
//     failed 留痕 → 周期清理超保留期记录。只在 cmd/serve 组合根注册；
//     cmd/crawl 不注入 Notifier，进程内不存在邮件 I/O（UC-11-02）。
package mail
