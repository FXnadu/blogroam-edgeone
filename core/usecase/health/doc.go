// 设计取舍（F-07 / T-2.12 / T-2.13）
//
//   - 状态迁移由 health.UseCase 统一负责，crawlround 只通过 HealthHook
//     上报一次成功 / 一次失败；MarkFailure 与 Save 不再在轮执行器里
//     各自为政，避免同轮重复计数。
//   - 「暂停抓取」不引入额外开关：ListDue 与信息流查询本就只取
//     status='normal'，转 abnormal 即自然生效；恢复同理。
//   - 通知收件人按 claims 认领关系解析，领域事件载荷只有 source_id，
//     所以入队发生在用例内，事件订阅者只做进程内日志 / 缓存失效
//     （结构 §8：订阅者禁止发邮件或外部 HTTP）。
//   - 自动发现只产生同站候选：首页 <link rel="alternate"> 优先，
//     /feed、/rss、/atom.xml 兜底；不猜测新域名（Q-11）。
//   - 所有外呼由 rss.FeedDiscoverer 适配器承担，核心不发网络请求。
package health
