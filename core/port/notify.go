package port

import (
	"context"

	"blogroam/core/model"
)

// OutboxWriter 是通知入队端口：用例与事件订阅者只调它——写表、短事务、无网络 I/O
// （结构 §8；「通知不阻塞抓取」的结构前提）。
type OutboxWriter interface {
	Enqueue(ctx context.Context, m *model.OutboxMessage) error
}

// Notifier 是通知发送端口：只有 cmd/serve 组合根注册的后台发信 worker 调它；
// cmd/crawl 不注入任何实现，进程内不存在邮件 I/O（F-11 / 结构 §7）。
type Notifier interface {
	Send(ctx context.Context, m *model.OutboxMessage) error
}
