// 设计取舍（F-11 / T-2.4 / T-4.6）
//
//   - 用例与事件订阅者只调 port.OutboxWriter；发送由 cmd/serve 注册的
//     后台 worker 完成，crawl 侧只写表、不注入 port.Notifier。
//   - Enqueue 先幂等写 outbox（C-13），再给 user:<id> 收件人写站内提示；
//     站内写入失败只记 warn，不拖垮业务（E-11-01）。
//   - 源异常 / 恢复的入队已由 health.UseCase 按认领关系完成（T-2.12）；
//     认领结果与审核结果的入队属 T-4.6 剩余部分，届时复用 Notify()，
//     不需要改动端口、worker 或本包。
package notify
