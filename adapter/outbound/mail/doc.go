// Package mail 是 driven 适配器：实现 port.Notifier，消费 outbox 发送魔法链接
// 与通知邮件；只有 cmd/serve 的后台发信 worker 调用它（F-11 / 结构 §7）。
// 骨架阶段（T-1.1）仅占位；实现见 T-2.4（wneessen/go-mail 依赖随该任务引入，
// 邮件通道选型 Q-09 未定）。
package mail
