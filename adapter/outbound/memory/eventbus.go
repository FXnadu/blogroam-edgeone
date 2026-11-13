package memory

import (
	"context"
	"errors"
	"sync"

	"blogroam/core/event"
	"blogroam/core/port"
)

// EventBus 是进程内同步分发的事件总线（结构 §8：零额外进程、不引入 MQ）。
// Publish 在调用方 goroutine 内同步逐个调用订阅者——订阅者因此必须只做
// 进程内、无网络 I/O 的工作（写 outbox 表、失效缓存、记审计）。
// 一个订阅者出错：记录后继续调用其余订阅者，最终以 joined error 返回，
// 由发布方决定是否只留日志（ingest 用例即如此）。
type EventBus struct {
	mu   sync.RWMutex
	subs map[string][]func(context.Context, event.Event) error
}

// 编译期断言：实现 port.EventBus（Publisher + Subscriber 唯一定义处，结构 §6）。
var _ port.EventBus = (*EventBus)(nil)

// NewEventBus 构造总线；组合根装配用（bus.Subscribe 只出现在组合根）。
func NewEventBus() *EventBus {
	return &EventBus{subs: make(map[string][]func(context.Context, event.Event) error)}
}

// Subscribe 注册某事件名的订阅者。
func (b *EventBus) Subscribe(name string, h func(context.Context, event.Event) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[name] = append(b.subs[name], h)
	return nil
}

// Publish 同步分发事件；无订阅者时为 no-op。
func (b *EventBus) Publish(ctx context.Context, e event.Event) error {
	b.mu.RLock()
	subs := b.subs[e.Name()]
	// 快照后解锁：允许订阅者内再触发 Publish/Subscribe 而不死锁。
	handlers := make([]func(context.Context, event.Event) error, len(subs))
	copy(handlers, subs)
	b.mu.RUnlock()

	var errs []error
	for _, h := range handlers {
		if err := h(ctx, e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
