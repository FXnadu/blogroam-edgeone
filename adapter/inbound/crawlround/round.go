// Package crawlround 是 T-2.5 的轮执行器（inbound / driving）：
// 固定 worker pool、单源超时、失败重试、全局 deadline 与 backlog、
// 防重入、crawl_runs 留痕（F-09 §3/§5；调度本身仍由 systemd timer 承担，
// 选型 2.4）。
//
// 依赖规则（结构 §5）：本包只 import core/** 与标准库；对 ingest 用例、
// crawl_runs 留痕与 304 探测都通过 consumer 侧接口解耦：
//   - Sourcer：*ingest.UseCase 结构性满足（IngestSource 是稳定原语）；
//   - RunLog：adapter/outbound/sqlite.CrawlRunStore 结构性满足
//     （方法参数用基本类型，避免 outbound 反向 import inbound）；
//   - NotModifiedProbe：rss.Fetcher 的 WasNotModified 结构性满足。
package crawlround

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
)

// ErrReentry 表示防重入命中（E-09-01）：上一轮仍在跑，本轮直接退出。
// 调用方（cmd/crawl）应记录日志并以 0 退出，不视为本轮失败。
var ErrReentry = errors.New("crawlround: 上一轮仍在进行，本轮退出（C-12 防重入）")

// Sourcer 是对 ingest 用例的最小依赖（*ingest.UseCase 满足）。
type Sourcer interface {
	IngestSource(ctx context.Context, s *model.Source) (int, error)
}

// RunLog 是 crawl_runs 留痕端口（sqlite.CrawlRunStore 满足）。
type RunLog interface {
	// ActiveRun 返回仍在进行的轮次 id（空 = 无）；实现应先把超时的
	// running 记录收敛为 failed（E-09-04：进程被杀后的恢复路径）。
	ActiveRun(ctx context.Context, staleAfter time.Duration) (string, error)
	// StartRun 建 running 记录并返回 runID（B-09-01）。
	StartRun(ctx context.Context, sourcesDue int) (string, error)
	// FinishRun 写终态与统计（X-02 §1.1 crawl_runs 列；backlogJSON /
	// errorSummaryJSON 由调用方序列化好传入）。
	FinishRun(ctx context.Context, runID, status string, ok, failed, skipped304, newArticles int, backlogJSON, errorSummaryJSON string, peakMemMB int) error
}

// NotModifiedProbe 报告某源最近一次抓取是否 304（rss.Fetcher 满足），
// 用于 skipped_304 统计；nil 表示无法探测（不计入）。
type NotModifiedProbe interface {
	WasNotModified(id model.SourceID) bool
}

// HealthHook 是源健康状态机对轮执行器的可选挂载点（T-2.12）。
// core/usecase/health.UseCase 结构性满足；nil = 沿用既有的 MarkFailure / Save
// 记账（保证 T-2.5 的既有行为与测试不变）。
type HealthHook interface {
	OnFailure(ctx context.Context, s *model.Source, reason string) error
	OnSuccess(ctx context.Context, s *model.Source) error
}

// ValidatorProbe 报告某源本轮响应的条件请求验证器（rss.Fetcher 满足）。
type ValidatorProbe interface {
	ValidatorsOf(id model.SourceID) (etag, lastModified string)
}

// ValidatorStore 持久化验证器（sqlite.Repository 满足，T-2.9 剩余）。
type ValidatorStore interface {
	SaveValidators(ctx context.Context, id model.SourceID, etag, lastModified string) error
}

// Option 是轮执行器的可选装配项（T-2.9 / T-2.12 增量接入，不改既有调用签名）。
type Option func(*Runner)

// WithHealth 挂载源健康状态机（失败计数、转 abnormal、恢复判定）。
func WithHealth(h HealthHook) Option { return func(r *Runner) { r.health = h } }

// WithValidators 挂载验证器读回与持久化（probe / store 都非 nil 才生效）。
func WithValidators(p ValidatorProbe, s ValidatorStore) Option {
	return func(r *Runner) {
		if p != nil && s != nil {
			r.vprobe, r.vstore = p, s
		}
	}
}

// Config 是轮参数（需求 4.2 / 4.3；组合根从 platform/config 注入）。
type Config struct {
	Concurrency int           // 并发 worker 数；默认 20
	Timeout     time.Duration // 单源超时（含重定向链）；默认 10s
	Retries     int           // 失败重试次数；默认 1
	Deadline    time.Duration // 单轮全局 deadline；默认 25m
}

func (c *Config) normalize() {
	if c.Concurrency <= 0 {
		c.Concurrency = 20
	}
	if c.Timeout <= 0 {
		c.Timeout = 10 * time.Second
	}
	if c.Retries <= 0 {
		c.Retries = 1 // 需求 4.3：失败重试 1 次（固定口径，非可选项）
	}
	if c.Deadline <= 0 {
		c.Deadline = 25 * time.Minute
	}
}

// BacklogItem 是未完成源的记录（F-09 §4：下轮优先补抓）。
type BacklogItem struct {
	SourceID string `json:"source_id"`
	Reason   string `json:"reason"`
}

// Stats 是一轮的结果（口径对齐 X-02 crawl_runs）。
type Stats struct {
	Due         int
	OK          int
	Failed      int
	NewArticles int
	Skipped304  int
	Backlog     []BacklogItem
	// Status：completed | deadline_exceeded（failed 留给进程级崩溃，E-09-04）。
	Status string
	RunID  string
}

// Runner 执行一轮抓取。并发安全（单进程内只应跑一个 Run）。
type Runner struct {
	cfg     Config
	ingest  Sourcer
	sources port.SourceRepository
	runs    RunLog
	probe   NotModifiedProbe
	clock   port.Clock
	log     *slog.Logger

	health HealthHook     // T-2.12，可为 nil
	vprobe ValidatorProbe // T-2.9 剩余，可为 nil
	vstore ValidatorStore // T-2.9 剩余，可为 nil
}

// New 构造轮执行器；probe 可为 nil（无法统计 304 时跳过）。
// opts 为增量装配项（WithHealth / WithValidators），既有 7 参调用保持兼容。
func New(cfg Config, ingest Sourcer, sources port.SourceRepository, runs RunLog, probe NotModifiedProbe, clock port.Clock, log *slog.Logger, opts ...Option) *Runner {
	cfg.normalize()
	if log == nil {
		log = slog.Default()
	}
	if clock == nil {
		clock = systemClock{}
	}
	r := &Runner{cfg: cfg, ingest: ingest, sources: sources, runs: runs, probe: probe, clock: clock, log: log}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// Run 跑一轮：防重入 → ListDue → StartRun → worker pool → FinishRun。
// 返回的 Stats 已写进 crawl_runs；ctx 取消（如 SIGTERM）时尽快收尾。
func (r *Runner) Run(ctx context.Context) (Stats, error) {
	// ---- 防重入（C-12；flock 仅运维排障，不是运行期机制）----
	stale := r.cfg.Deadline + 5*time.Minute
	if active, err := r.runs.ActiveRun(ctx, stale); err != nil {
		return Stats{}, fmt.Errorf("crawlround: 检查进行中轮次失败: %w", err)
	} else if active != "" {
		r.log.Warn("crawl_reentry_blocked", "feature", "F-09", "active_run", active)
		return Stats{}, ErrReentry
	}

	due, err := r.sources.ListDue(ctx, r.clock.Now(), 0)
	if err != nil {
		return Stats{}, fmt.Errorf("crawlround: ListDue 失败: %w", err)
	}
	runID, err := r.runs.StartRun(ctx, len(due))
	if err != nil {
		return Stats{}, fmt.Errorf("crawlround: StartRun 失败: %w", err)
	}
	st := Stats{Due: len(due), Status: "completed", RunID: runID}
	r.log.Info("crawl_round_start", "feature", "F-09",
		"run_id", runID, "sources", len(due),
		"concurrency", r.cfg.Concurrency, "timeout_ms", r.cfg.Timeout.Milliseconds())

	// ---- 全局 deadline（需求 4.2：25 分钟硬上限）----
	rctx, cancel := context.WithTimeout(ctx, r.cfg.Deadline)
	defer cancel()

	var (
		mu          sync.Mutex // 保护 st 与 errorCounts
		errorCounts = map[string]int{}
	)

	sem := make(chan struct{}, r.cfg.Concurrency)
	var wg sync.WaitGroup
dispatch:
	for i := range due {
		select {
		case <-rctx.Done(): // B-09-05：到点停止派发，未派发源入 backlog
			mu.Lock()
			st.Status = "deadline_exceeded"
			for _, s := range due[i:] {
				st.Backlog = append(st.Backlog, BacklogItem{SourceID: s.ID.String(), Reason: "deadline"})
			}
			mu.Unlock()
			break dispatch
		case sem <- struct{}{}:
		}
		s := due[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			r.process(rctx, s, &mu, &st, errorCounts)
		}()
	}
	wg.Wait()

	// ---- 留痕（X-02 crawl_runs 全列）----
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	peakMemMB := int(ms.Sys >> 20)

	backlogJSON := []byte("[]")
	if len(st.Backlog) > 0 {
		if b, err := json.Marshal(st.Backlog); err == nil {
			backlogJSON = b
		}
	}
	errSummaryJSON := []byte("{}")
	if b, err := json.Marshal(errorCounts); err == nil {
		errSummaryJSON = b
	}
	if err := r.runs.FinishRun(ctx, runID, st.Status,
		st.OK, st.Failed, st.Skipped304, st.NewArticles,
		string(backlogJSON), string(errSummaryJSON), peakMemMB); err != nil {
		r.log.Error("crawl_round_finish_failed", "feature", "F-09", "run_id", runID, "error", err.Error())
	}
	r.log.Info("crawl_round_end", "feature", "F-09",
		"run_id", runID, "status", st.Status,
		"sources", st.Due, "ok", st.OK, "failed", st.Failed,
		"skipped_304", st.Skipped304, "new_articles", st.NewArticles,
		"backlog", len(st.Backlog), "peak_mem_mb", peakMemMB)
	return st, nil
}

// process 处理单源：单源超时 + 失败重试 + 成功/失败/304 记账。
// 轮 deadline 取消导致的未完成归入 backlog（不是失败，E-09-03：已完成部分不回滚）。
// 持久化 I/O（MarkFailure / Save）在锁外做，锁只保护内存计数。
func (r *Runner) process(rctx context.Context, s *model.Source, mu *sync.Mutex, st *Stats, errorCounts map[string]int) {
	attempt := func() (int, error) {
		sctx, cancel := context.WithTimeout(rctx, r.cfg.Timeout)
		defer cancel()
		return r.ingest.IngestSource(sctx, s)
	}

	// 首次尝试 + 至多 Retries 次重试（需求 4.3：失败重试 1 次，按轮计一次失败）。
	n, err := attempt()
	for retry := 0; err != nil && retry < r.cfg.Retries && rctx.Err() == nil; retry++ {
		r.log.Warn("source_retry", "feature", "F-09", "source_id", s.ID.String(), "reason", reasonOf(err))
		n, err = attempt()
	}

	if err != nil {
		if rctx.Err() != nil {
			// 轮 deadline 内未完成：backlog（B-09-05），不计失败。
			mu.Lock()
			st.Backlog = append(st.Backlog, BacklogItem{SourceID: s.ID.String(), Reason: "deadline"})
			st.Status = "deadline_exceeded"
			mu.Unlock()
			return
		}
		reason := reasonOf(err)
		if r.health != nil {
			// T-2.12：状态机接管失败记账（计数、阈值转 abnormal、通知、自动发现）。
			if hErr := r.health.OnFailure(rctx, s, reason); hErr != nil {
				r.log.Warn("source_health_failure_failed", "feature", "F-07", "source_id", s.ID.String(), "error", hErr.Error())
			}
		} else if mfErr := r.sources.MarkFailure(rctx, s.ID, reasonErr(err)); mfErr != nil {
			r.log.Warn("source_mark_failure_failed", "feature", "F-07", "source_id", s.ID.String(), "error", mfErr.Error())
		}
		r.log.Warn("source_failed", "feature", "F-09",
			"source_id", s.ID.String(), "reason", reason, "error", err.Error())
		mu.Lock()
		st.Failed++
		errorCounts[reason]++
		mu.Unlock()
		return
	}

	// 成功：先持久化源记账（F-07 E-07-10：成功或 304 即清零失败计数），
	// 再更新内存统计。
	now := r.clock.Now()
	updated := *s
	updated.LastSuccessAt = now.Unix()
	updated.LastCheckedAt = now.Unix()
	updated.ConsecutiveFailures = 0
	updated.LastFailureReason = ""
	if r.health != nil {
		// T-2.12：成功清零 / 恢复判定由状态机统一落库。
		if hErr := r.health.OnSuccess(rctx, &updated); hErr != nil {
			r.log.Warn("source_health_success_failed", "feature", "F-07", "source_id", s.ID.String(), "error", hErr.Error())
		}
	} else if saveErr := r.sources.Save(rctx, &updated); saveErr != nil {
		r.log.Warn("source_save_success_failed", "feature", "F-07", "source_id", s.ID.String(), "error", saveErr.Error())
	}
	// T-2.9 剩余：把本轮响应验证器写回 blogs，下一轮才能发条件请求（304）。
	if r.vprobe != nil && r.vstore != nil {
		etag, lastModified := r.vprobe.ValidatorsOf(s.ID)
		if etag != "" || lastModified != "" {
			if vErr := r.vstore.SaveValidators(rctx, s.ID, etag, lastModified); vErr != nil {
				r.log.Warn("source_save_validators_failed", "feature", "F-09",
					"source_id", s.ID.String(), "error", vErr.Error())
			}
		}
	}
	mu.Lock()
	st.OK++
	st.NewArticles += n
	// 304 统计（F-09 §4 skipped_304；304 不计失败，E-09-09）。
	if n == 0 && r.probe != nil && r.probe.WasNotModified(s.ID) {
		st.Skipped304++
	}
	mu.Unlock()
}

// Reasoner 由带枚举原因的错误实现（rss 包的 BlockedError / StatusError /
// TooLargeError 等结构性满足；本包因此无需 import outbound）。
type Reasoner interface {
	Reason() string
}

// reasonOf 把错误归类为枚举（F-09 §4 error_summary / F-07 last_failure_reason）。
func reasonOf(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var re Reasoner
	if errors.As(err, &re) {
		return re.Reason()
	}
	return "source_failed"
}

// reasonErr 把枚举包成 error：MarkFailure 存 last_failure_reason（F-07 枚举口径），
// 完整错误已在日志里。
type reasonError string

func (e reasonError) Error() string { return string(e) }

func reasonErr(err error) error {
	return reasonError(reasonOf(err))
}
