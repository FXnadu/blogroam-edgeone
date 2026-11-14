package sqlite

import (
	"context"
	"testing"
	"time"

	"blogroam/core/model"
)

// outbox 集成测试（F-11 §10：幂等入队 / 扫描 / 状态机 / 保留清理）。

func newOutboxStore(t *testing.T) *OutboxStore {
	t.Helper()
	db, _ := openTestDB(t)
	return NewOutboxStore(db, clk)
}

func msg(kind model.OutboxKind, refID, recipient string) *model.OutboxMessage {
	return &model.OutboxMessage{
		Kind:      kind,
		RefID:     refID,
		Recipient: recipient,
		Payload:   `{"k":"v"}`,
		Channel:   model.OutboxChannelBoth,
	}
}

func TestOutboxEnqueueIdempotent(t *testing.T) {
	s := newOutboxStore(t)
	ctx := context.Background()

	if err := s.Enqueue(ctx, msg(model.OutboxKindSourceUnhealthy, "s1", "user:u1")); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// UC-11-05：同一 (kind, ref_id, recipient) 重复入队，幂等键命中，不新增。
	if err := s.Enqueue(ctx, msg(model.OutboxKindSourceUnhealthy, "s1", "user:u1")); err != nil {
		t.Fatalf("re-enqueue: %v", err)
	}
	// ref_id 空串与 NULL 在 C-13 里视同（COALESCE），也应幂等。
	if err := s.Enqueue(ctx, msg(model.OutboxKindSourceRecovered, "", "user:u1")); err != nil {
		t.Fatalf("enqueue empty ref: %v", err)
	}
	if err := s.Enqueue(ctx, msg(model.OutboxKindSourceRecovered, "", "user:u1")); err != nil {
		t.Fatalf("re-enqueue empty ref: %v", err)
	}

	got, err := s.ListDue(ctx, clk.t, 10)
	if err != nil {
		t.Fatalf("list due: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("after idempotent enqueue: %d rows, want 2", len(got))
	}
	for _, m := range got {
		if m.Status != model.OutboxStatusPending || m.Attempts != 0 {
			t.Fatalf("fresh row status=%s attempts=%d, want pending/0", m.Status, m.Attempts)
		}
	}
}

func TestOutboxListDueRespectsBackoff(t *testing.T) {
	s := newOutboxStore(t)
	ctx := context.Background()
	if err := s.Enqueue(ctx, msg(model.OutboxKindMagicLink, "", "email:a@b.c")); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	rows, _ := s.ListDue(ctx, clk.t, 10)
	id := rows[0].ID

	// 失败一次 → retry，退避 60s；退避未到不可见，退避过后可见（S-11-2 → S-11-1）。
	next := clk.t.Add(60 * time.Second)
	if err := s.MarkRetry(ctx, id, errStub("smtp down"), next, clk.t); err != nil {
		t.Fatalf("mark retry: %v", err)
	}
	if got, _ := s.ListDue(ctx, clk.t.Add(30*time.Second), 10); len(got) != 0 {
		t.Fatalf("before backoff: %d rows, want 0", len(got))
	}
	got, err := s.ListDue(ctx, clk.t.Add(61*time.Second), 10)
	if err != nil {
		t.Fatalf("list due: %v", err)
	}
	if len(got) != 1 || got[0].ID != id || got[0].Status != model.OutboxStatusRetry || got[0].Attempts != 1 {
		t.Fatalf("after backoff: %+v", got)
	}
}

func TestOutboxMarkSentAndClean(t *testing.T) {
	s := newOutboxStore(t)
	ctx := context.Background()
	if err := s.Enqueue(ctx, msg(model.OutboxKindClaimResult, "c1", "user:u2")); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	rows, _ := s.ListDue(ctx, clk.t, 10)
	id := rows[0].ID

	if err := s.MarkSent(ctx, id, clk.t); err != nil {
		t.Fatalf("mark sent: %v", err)
	}
	if got, _ := s.ListDue(ctx, clk.t, 10); len(got) != 0 {
		t.Fatalf("after sent: %d due rows, want 0", len(got))
	}

	// 保留期内不清理；过期后清理（X-05 OUTBOX_RETENTION_DAYS：
	// worker 以 now-7d 为界，删除 sent_at 更早的记录）。
	now6d := clk.t.Add(6 * 24 * time.Hour)
	if n, _ := s.CleanSent(ctx, now6d.Add(-7*24*time.Hour)); n != 0 {
		t.Fatalf("within retention: cleaned %d, want 0", n)
	}
	now8d := clk.t.Add(8 * 24 * time.Hour)
	n, err := s.CleanSent(ctx, now8d.Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("clean sent: %v", err)
	}
	if n != 1 {
		t.Fatalf("after retention: cleaned %d, want 1", n)
	}
}

func TestOutboxMarkDeadKeepsRecord(t *testing.T) {
	s := newOutboxStore(t)
	ctx := context.Background()
	if err := s.Enqueue(ctx, msg(model.OutboxKindSubmissionResult, "sub1", "user:u3")); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	rows, _ := s.ListDue(ctx, clk.t, 10)
	id := rows[0].ID

	// UC-11-04：达到重试上限置 failed，记录保留（不丢）。
	if err := s.MarkDead(ctx, id, errStub("provider 5xx x5"), clk.t); err != nil {
		t.Fatalf("mark dead: %v", err)
	}
	if got, _ := s.ListDue(ctx, clk.t, 10); len(got) != 0 {
		t.Fatalf("after dead: %d due rows, want 0", len(got))
	}
	var status, lastErr string
	var attempts int
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT status, last_error, attempts FROM notification_outbox WHERE id = ?`, id).
		Scan(&status, &lastErr, &attempts); err != nil {
		t.Fatalf("query dead row: %v", err)
	}
	if status != "failed" || lastErr == "" || attempts != 1 {
		t.Fatalf("dead row status=%s lastErr=%q attempts=%d", status, lastErr, attempts)
	}
}

type errStub string

func (e errStub) Error() string { return string(e) }
