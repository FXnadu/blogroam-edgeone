package memory

import (
	"context"
	"errors"
	"testing"

	"blogroam/core/event"
)

type testEvent struct{ n int }

func (testEvent) Name() string { return "test_event" }

type otherEvent struct{}

func (otherEvent) Name() string { return "other_event" }

func TestPublishNoSubscriber(t *testing.T) {
	b := NewEventBus()
	if err := b.Publish(context.Background(), testEvent{1}); err != nil {
		t.Fatalf("publish with no subscriber: %v", err)
	}
}

func TestSubscribeAndPublish(t *testing.T) {
	b := NewEventBus()
	var got []int
	if err := b.Subscribe("test_event", func(_ context.Context, e event.Event) error {
		got = append(got, e.(testEvent).n)
		return nil
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	_ = b.Publish(context.Background(), testEvent{1})
	_ = b.Publish(context.Background(), testEvent{2})
	_ = b.Publish(context.Background(), otherEvent{}) // 不同事件名，不应命中
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("got %v, want [1 2]", got)
	}
}

func TestMultipleSubscribersAllCalledDespiteError(t *testing.T) {
	// 一个订阅者出错不阻断其余订阅者；Publish 返回聚合错误
	b := NewEventBus()
	var called []int
	_ = b.Subscribe("test_event", func(context.Context, event.Event) error {
		called = append(called, 1)
		return errors.New("boom")
	})
	_ = b.Subscribe("test_event", func(context.Context, event.Event) error {
		called = append(called, 2)
		return nil
	})
	err := b.Publish(context.Background(), testEvent{0})
	if err == nil {
		t.Fatal("want joined error when a subscriber fails")
	}
	if len(called) != 2 || called[0] != 1 || called[1] != 2 {
		t.Fatalf("called %v, want both subscribers", called)
	}
}

func TestSubscribeDuringPublishNoDeadlock(t *testing.T) {
	// 订阅者内再注册订阅：快照后解锁，不死锁（重入安全）
	b := NewEventBus()
	done := make(chan struct{})
	_ = b.Subscribe("test_event", func(_ context.Context, _ event.Event) error {
		_ = b.Subscribe("test_event", func(context.Context, event.Event) error { return nil })
		close(done)
		return nil
	})
	_ = b.Publish(context.Background(), testEvent{0})
	<-done
}
