package port

import (
	"context"

	"blogroam/core/event"
)

// Publisher 是用例侧的事件发布窄接口：核心用例只 Publish，不关心谁订阅。
type Publisher interface {
	Publish(ctx context.Context, e event.Event) error
}

// Subscriber 是订阅注册接口：只在组合根装配时调用（bus.Subscribe）。
// 订阅者只允许做进程内、无网络 I/O 的工作（结构 §8）。
type Subscriber interface {
	Subscribe(name string, h func(context.Context, event.Event) error) error
}

// EventBus 供组合根装配用（同时具备 Publish 与 Subscribe）；
// 用例只依赖上面的窄接口，避免拿到订阅权限。
// 唯一定义处在本文件；core/event 只放事件类型（结构 §6 要点）。
type EventBus interface {
	Publisher
	Subscriber
}
