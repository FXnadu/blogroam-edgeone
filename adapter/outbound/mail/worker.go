package mail

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
)

// OutboxConsumer 是发信 worker 对 outbox 表的消费视图（F-11 §5/§6）。
// adapter/outbound/sqlite.OutboxStore 结构性满足；本包不 import 任何
// 其他 outbound 包（结构 §5），具体实现由 cmd/serve 组合根注入。
type OutboxConsumer interface {
	ListDue(ctx context.Context, now time.Time, limit int) ([]*model.OutboxMessage, error)
	MarkSent(ctx context.Context, id string, now time.Time) error
	MarkRetry(ctx context.Context, id string, sendErr error, nextRetryAt, now time.Time) error
	MarkDead(ctx context.Context, id string, sendErr error, now time.Time) error
	CleanSent(ctx context.Context, olderThan time.Time) (int64, error)
}

// WorkerOptions 是 worker 参数（X-05 §1.2；默认值以该表为准）。
type WorkerOptions struct {
	ScanInterval time.Duration // OUTBOX_SCAN_INTERVAL，默认 10s
	RetryMax     int           // OUTBOX_RETRY_MAX，默认 5
	BackoffBase  time.Duration // OUTBOX_BACKOFF_BASE，默认 30s（指数退避）
	Retention    time.Duration // OUTBOX_RETENTION_DAYS，默认 7 天
	BatchLimit   int           // 单次扫描上限，默认 50
}

func (o *WorkerOptions) normalize() {
	if o.ScanInterval <= 0 {
		o.ScanInterval = 10 * time.Second
	}
	if o.RetryMax <= 0 {
		o.RetryMax = 5
	}
	if o.BackoffBase <= 0 {
		o.BackoffBase = 30 * time.Second
	}
	if o.Retention <= 0 {
		o.Retention = 7 * 24 * time.Hour
	}
	if o.BatchLimit <= 0 {
		o.BatchLimit = 50
	}
}

// RunWorker 是 serve 进程内的后台发信 worker（F-11 §6：唯一注册点是
// cmd/serve 组合根；cmd/crawl 不装配，因此 crawl 进程结构上不可能发信）。
//
// 循环：每 ScanInterval 扫一批到期待发记录 → 逐条 Notifier.Send →
// 成功置 sent / 失败按指数退避重试（E-11-01）→ 达上限置 failed 留痕
// （E-11-02）→ 周期清理超保留期的 sent 记录。serve 重启后继续扫描
// 未完成记录（E-11-09）。ctx 取消即退出。
func RunWorker(ctx context.Context, outbox OutboxConsumer, notifier port.Notifier, opts WorkerOptions, log *slog.Logger) {
	opts.normalize()
	if log == nil {
		log = slog.Default()
	}
	log.Info("mailworker_start", "feature", "F-11",
		"scan_interval", opts.ScanInterval.String(),
		"retry_max", opts.RetryMax, "backoff_base", opts.BackoffBase.String())

	ticker := time.NewTicker(opts.ScanInterval)
	defer ticker.Stop()
	lastClean := time.Now()

	sweep := func() {
		now := time.Now()
		due, err := outbox.ListDue(ctx, now, opts.BatchLimit)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				log.Error("mailworker_list_failed", "feature", "F-11", "error", err.Error())
			}
			return
		}
		for _, m := range due {
			send(ctx, outbox, notifier, m, &opts, log)
		}
		// 保留期清理：每小时最多一次，避免高频小 DELETE。
		if time.Since(lastClean) >= time.Hour {
			if n, err := outbox.CleanSent(ctx, now.Add(-opts.Retention)); err != nil {
				log.Warn("mailworker_clean_failed", "feature", "F-11", "error", err.Error())
			} else if n > 0 {
				log.Info("mailworker_cleaned", "feature", "F-11", "rows", n)
			}
			lastClean = now
		}
	}

	sweep() // 启动即扫一轮：重启后 pending 不丢（E-11-09）
	for {
		select {
		case <-ctx.Done():
			log.Info("mailworker_stop", "feature", "F-11")
			return
		case <-ticker.C:
			sweep()
		}
	}
}

// send 处理一条记录：成功 → sent；日志模式未投递 → failed；失败 → 退避重试或置 failed。
func send(ctx context.Context, outbox OutboxConsumer, notifier port.Notifier, m *model.OutboxMessage, opts *WorkerOptions, log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	now := time.Now()
	err := notifier.Send(ctx, m)
	switch {
	case err == nil:
		if err := outbox.MarkSent(ctx, m.ID, now); err != nil {
			log.Error("mailworker_mark_sent_failed", "feature", "F-11",
				"outbox_id", m.ID, "error", err.Error())
		}
		log.Info("mailworker_sent", "feature", "F-11",
			"outbox_id", m.ID, "kind", string(m.Kind), "channel", string(m.Channel))
	case errors.Is(err, ErrLogOnlyNotDelivered):
		// 日志模式不是成功投递：直接置 failed 终态，不重试，也不让 sent 计数虚高。
		if err := outbox.MarkDead(ctx, m.ID, err, now); err != nil {
			log.Error("mailworker_mark_dead_failed", "feature", "F-11",
				"outbox_id", m.ID, "error", err.Error())
		}
		log.Error("mailworker_not_delivered", "feature", "F-11",
			"outbox_id", m.ID, "kind", string(m.Kind), "reason", "log-only mode")
	case errors.Is(err, context.Canceled):
		return // 进程退出，记录留待下次扫描
	default:
		attempts := m.Attempts + 1
		if attempts >= opts.RetryMax {
			// UC-11-04：达到重试上限，置 failed 终态，保留记录待人工处理。
			if err := outbox.MarkDead(ctx, m.ID, err, now); err != nil {
				log.Error("mailworker_mark_dead_failed", "feature", "F-11",
					"outbox_id", m.ID, "error", err.Error())
			}
			log.Error("mailworker_dead", "feature", "F-11",
				"outbox_id", m.ID, "kind", string(m.Kind),
				"attempts", attempts, "error", err.Error())
			return
		}
		// E-11-01：指数退避（base * 2^attempts），失败留痕。
		next := now.Add(opts.BackoffBase << uint(attempts))
		if err := outbox.MarkRetry(ctx, m.ID, err, next, now); err != nil {
			log.Error("mailworker_mark_retry_failed", "feature", "F-11",
				"outbox_id", m.ID, "error", err.Error())
		}
		log.Warn("mailworker_retry", "feature", "F-11",
			"outbox_id", m.ID, "kind", string(m.Kind),
			"attempts", attempts, "next_retry_at", next.Unix(), "error", err.Error())
	}
}
