package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"blogroam/core/model"
)

// worker 单测：fake OutboxConsumer + fake Notifier，不启数据库、不发网络
//（F-11 §10 验收口径：失败重试 / 退避 / 达上限 / 成功置 sent）。

type fakeOutbox struct {
	rows []*model.OutboxMessage
}

func (f *fakeOutbox) ListDue(_ context.Context, _ time.Time, _ int) ([]*model.OutboxMessage, error) {
	var due []*model.OutboxMessage
	for _, m := range f.rows {
		if m.Status == model.OutboxStatusPending || m.Status == model.OutboxStatusRetry {
			due = append(due, m)
		}
	}
	return due, nil
}
func (f *fakeOutbox) MarkSent(_ context.Context, id string, now time.Time) error {
	for _, m := range f.rows {
		if m.ID == id {
			m.Status = model.OutboxStatusSent
			m.Attempts++
			m.SentAt = now.Unix()
		}
	}
	return nil
}
func (f *fakeOutbox) MarkRetry(_ context.Context, id string, sendErr error, next, _ time.Time) error {
	for _, m := range f.rows {
		if m.ID == id {
			m.Status = model.OutboxStatusRetry
			m.Attempts++
			m.NextRetryAt = next.Unix()
			m.LastError = sendErr.Error()
		}
	}
	return nil
}
func (f *fakeOutbox) MarkDead(_ context.Context, id string, sendErr error, _ time.Time) error {
	for _, m := range f.rows {
		if m.ID == id {
			m.Status = model.OutboxStatusFailed
			m.Attempts++
			m.LastError = sendErr.Error()
		}
	}
	return nil
}
func (f *fakeOutbox) CleanSent(context.Context, time.Time) (int64, error) { return 0, nil }

type fakeNotifier struct {
	failFor map[string]error // 按 outbox id 注入失败
	sent    []string
}

func (f *fakeNotifier) Send(_ context.Context, m *model.OutboxMessage) error {
	if err, ok := f.failFor[m.ID]; ok {
		return err
	}
	f.sent = append(f.sent, m.ID)
	return nil
}

func runOnce(t *testing.T, outbox OutboxConsumer, notifier *fakeNotifier, retryMax int) {
	t.Helper()
	send(context.Background(), outbox, notifier, firstDue(t, outbox), &WorkerOptions{RetryMax: retryMax, BackoffBase: 30 * time.Second}, nil)
}

func firstDue(t *testing.T, outbox OutboxConsumer) *model.OutboxMessage {
	t.Helper()
	due, err := outbox.ListDue(context.Background(), time.Now(), 10)
	if err != nil || len(due) == 0 {
		t.Fatalf("no due rows: %v", err)
	}
	return due[0]
}

func TestWorkerSendSuccess(t *testing.T) {
	outbox := &fakeOutbox{rows: []*model.OutboxMessage{
		{ID: "o1", Kind: model.OutboxKindEmailVerify, Recipient: "email:a@b.c", Status: model.OutboxStatusPending},
	}}
	notifier := &fakeNotifier{}
	runOnce(t, outbox, notifier, 5)

	m := outbox.rows[0]
	if m.Status != model.OutboxStatusSent || m.Attempts != 1 || m.SentAt == 0 {
		t.Fatalf("after success: %+v", m)
	}
	if len(notifier.sent) != 1 || notifier.sent[0] != "o1" {
		t.Fatalf("sent = %v", notifier.sent)
	}
}

func TestWorkerRetryThenSucceed(t *testing.T) {
	outbox := &fakeOutbox{rows: []*model.OutboxMessage{
		{ID: "o2", Kind: model.OutboxKindClaimResult, Recipient: "user:u1", Status: model.OutboxStatusPending},
	}}
	notifier := &fakeNotifier{failFor: map[string]error{"o2": errors.New("smtp down")}}

	runOnce(t, outbox, notifier, 5) // 第一次失败 → retry
	m := outbox.rows[0]
	if m.Status != model.OutboxStatusRetry || m.Attempts != 1 || m.LastError != "smtp down" {
		t.Fatalf("after first failure: %+v", m)
	}
	if m.NextRetryAt <= time.Now().Unix() {
		t.Fatalf("next_retry_at not in future: %d", m.NextRetryAt)
	}

	delete(notifier.failFor, "o2") // 通道恢复
	runOnce(t, outbox, notifier, 5)
	m = outbox.rows[0]
	if m.Status != model.OutboxStatusSent || m.Attempts != 2 {
		t.Fatalf("after recovery: %+v", m)
	}
}

func TestWorkerDeadAfterMaxRetries(t *testing.T) {
	outbox := &fakeOutbox{rows: []*model.OutboxMessage{
		{ID: "o3", Kind: model.OutboxKindSubmissionResult, Recipient: "user:u2", Status: model.OutboxStatusPending},
	}}
	notifier := &fakeNotifier{failFor: map[string]error{"o3": errors.New("provider 5xx")}}

	const retryMax = 3
	for i := 0; i < retryMax; i++ { // 失败满 retryMax 次
		runOnce(t, outbox, notifier, retryMax)
	}
	m := outbox.rows[0]
	// 第 RetryMax 次失败即达上限（attempts == RetryMax）→ failed 终态、留痕。
	if m.Status != model.OutboxStatusFailed || m.Attempts != retryMax || m.LastError != "provider 5xx" {
		t.Fatalf("after max retries: %+v", m)
	}
	// 终态后不再被扫描，也不再发送。
	if due, _ := outbox.ListDue(context.Background(), time.Now(), 10); len(due) != 0 {
		t.Fatalf("dead row still due: %d", len(due))
	}
	if len(notifier.sent) != 0 {
		t.Fatalf("should never send: %v", notifier.sent)
	}
}

// TestWorkerLogModeMarksDead 验证日志模式不会把未投递记成 sent：
// worker 见到 ErrLogOnlyNotDelivered 应直接置 failed，不进入退避重试。
func TestWorkerLogModeMarksDead(t *testing.T) {
	outbox := &fakeOutbox{rows: []*model.OutboxMessage{
		{ID: "o4", Kind: model.OutboxKindEmailVerify, Recipient: "email:a@b.c", Status: model.OutboxStatusPending},
	}}
	notifier := &fakeNotifier{failFor: map[string]error{"o4": ErrLogOnlyNotDelivered}}

	runOnce(t, outbox, notifier, 5)

	m := outbox.rows[0]
	if m.Status != model.OutboxStatusFailed || m.Attempts != 1 || m.LastError != ErrLogOnlyNotDelivered.Error() {
		t.Fatalf("log mode should mark failed immediately: %+v", m)
	}
	if len(notifier.sent) != 0 {
		t.Fatalf("log mode should never report sent: %v", notifier.sent)
	}
}

// TestLogNotifierReturnsNotDelivered 固定 LogNotifier 的语义：
// 只打日志、不投递，必须返回 ErrLogOnlyNotDelivered。
func TestLogNotifierReturnsNotDelivered(t *testing.T) {
	n := NewLogNotifier(nil)
	err := n.Send(context.Background(), &model.OutboxMessage{ID: "o5", Recipient: "email:a@b.c"})
	if !errors.Is(err, ErrLogOnlyNotDelivered) {
		t.Fatalf("LogNotifier.Send 应返回 ErrLogOnlyNotDelivered，得到 %v", err)
	}
}

func TestMaskRecipient(t *testing.T) {
	cases := map[string]string{
		"user:01ABC":    "user:01ABC",
		"email:me@x.co": "email:m*@x.co",
		"email:@x.co":   "email:*@x.co",
		"email:no-at":   "email:<invalid>",
		"whatever:else": "whatever:else",
	}
	for in, want := range cases {
		if got := maskRecipient(in); got != want {
			t.Errorf("maskRecipient(%q) = %q, want %q", in, got, want)
		}
	}
}
