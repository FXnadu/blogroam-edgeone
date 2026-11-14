// Package timer 是 driving 适配器：把「systemd timer 触发的一轮抓取」
// 映射为一次用例调用（结构 §4）。调度本身由 systemd timer 承担
// （选型 2.4：每小时触发 crawl 进程，不引入应用内调度库）；本包只做
// 触发打点、耗时统计与错误归口，让 cmd/crawl 组合根保持纯装配。
//
// 触发的具体动作（跑一轮抓取）由组合根以闭包注入——闭包内构造
// crawlround.Runner 并执行，本包不感知任何抓取细节。
package timer

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// RunOnce 执行一次触发映射：打点开始 → 调用 run → 打点结束（耗时与结果）。
// run 返回 error 会被记录并原样返回（进程退出码非 0，journald 可见）；
// context 取消（systemd stop / SIGTERM）不视为错误。
func RunOnce(ctx context.Context, run func(context.Context) error, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	start := time.Now()
	log.Info("timer_round_start", "feature", "F-09")
	err := run(ctx)
	if err != nil && errors.Is(err, context.Canceled) {
		log.Info("timer_round_cancelled", "feature", "F-09", "elapsed", time.Since(start).String())
		return nil
	}
	if err != nil {
		log.Error("timer_round_failed", "feature", "F-09",
			"elapsed", time.Since(start).String(), "error", err.Error())
		return err
	}
	log.Info("timer_round_finished", "feature", "F-09", "elapsed", time.Since(start).String())
	return nil
}
