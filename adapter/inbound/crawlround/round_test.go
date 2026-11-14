package crawlround

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
)

// crawlround 单测：全部用 fake（ingest / 留痕 / 源仓储），不发网络、
// 不启数据库（结构 §10.2 口径）。覆盖 T-2.5 的行为契约：
// 并发上限、失败重试一次、deadline→backlog、防重入、304 统计、
// 成功清零失败计数（F-07 E-07-10）。

// ---- fakes ----

type fakeIngest struct {
	mu       sync.Mutex
	attempts map[model.SourceID]int
	errFor   map[model.SourceID]error // 每次尝试都返回
	errOnce  map[model.SourceID]error // 仅第一次失败（重试成功）
	nFor     map[model.SourceID]int
}

func (f *fakeIngest) IngestSource(_ context.Context, s *model.Source) (int, error) {
	f.mu.Lock()
	f.attempts[s.ID]++
	attempt := f.attempts[s.ID]
	errOnce := f.errOnce[s.ID]
	errFor := f.errFor[s.ID]
	n := f.nFor[s.ID]
	f.mu.Unlock()
	if attempt == 1 && errOnce != nil {
		return 0, errOnce
	}
	if errFor != nil {
		return 0, errFor
	}
	return n, nil
}

type fakeRuns struct {
	started   []int
	finished  []finishRecord
	active    string
	reapCalls int
}

type finishRecord struct {
	runID, status string
	ok, failed    int
	skipped304    int
	backlogJSON   string
}

func (f *fakeRuns) ActiveRun(_ context.Context, _ time.Duration) (string, error) {
	f.reapCalls++
	return f.active, nil
}

func (f *fakeRuns) StartRun(_ context.Context, due int) (string, error) {
	f.started = append(f.started, due)
	return "run-1", nil
}

func (f *fakeRuns) FinishRun(_ context.Context, runID, status string, ok, failed, skipped304, newArticles int, backlogJSON, errorSummaryJSON string, peakMemMB int) error {
	f.finished = append(f.finished, finishRecord{runID, status, ok, failed, skipped304, backlogJSON})
	return nil
}

type fakeSources struct {
	mu      sync.Mutex
	due     []*model.Source
	saved   []*model.Source
	failed  []model.SourceID
	failMsg []string
}

func (f *fakeSources) ListDue(_ context.Context, _ time.Time, _ int) ([]*model.Source, error) {
	return f.due, nil
}

func (f *fakeSources) Save(_ context.Context, s *model.Source) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, s)
	return nil
}

func (f *fakeSources) MarkFailure(_ context.Context, id model.SourceID, reason error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = append(f.failed, id)
	f.failMsg = append(f.failMsg, reason.Error())
	return nil
}

type fakeProbe struct{ ids map[model.SourceID]bool }

func (p *fakeProbe) WasNotModified(id model.SourceID) bool { return p.ids[id] }

type fakeClock struct{ t time.Time }

func (c fakeClock) Now() time.Time { return c.t }

var testClk = fakeClock{t: time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func mkSources(n int) []*model.Source {
	out := make([]*model.Source, n)
	for i := range out {
		out[i] = &model.Source{
			ID: model.SourceID(string(rune('A' + i))), Name: "s", Status: model.BlogStatusNormal,
			FeedURL: "https://example.com/feed", CreatedAt: testClk.t.Unix(),
		}
	}
	return out
}

func newRunner(ing Sourcer, runs RunLog, srcs port.SourceRepository, probe NotModifiedProbe, cfg Config) *Runner {
	return New(cfg, ing, srcs, runs, probe, testClk, quietLog())
}

// ---- 行为 ----

func TestRoundSuccessAndStats(t *testing.T) {
	ing := &fakeIngest{
		attempts: map[model.SourceID]int{},
		nFor:     map[model.SourceID]int{"A": 3, "B": 0},
	}
	srcs := &fakeSources{due: mkSources(2)}
	r := newRunner(ing, &fakeRuns{}, srcs, &fakeProbe{}, Config{})

	st, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Due != 2 || st.OK != 2 || st.Failed != 0 || st.NewArticles != 3 {
		t.Fatalf("stats = %+v", st)
	}
	if st.Status != "completed" || st.RunID != "run-1" {
		t.Fatalf("status/run = %s/%s", st.Status, st.RunID)
	}
	// 成功记账：last_success_at / last_checked_at 写入、失败计数清零（E-07-10）
	if len(srcs.saved) != 2 {
		t.Fatalf("saved = %d, want 2", len(srcs.saved))
	}
	if srcs.saved[0].LastSuccessAt != testClk.t.Unix() || srcs.saved[0].ConsecutiveFailures != 0 {
		t.Fatalf("成功记账不完整: %+v", srcs.saved[0])
	}
}

func TestRoundFailureRetriesOnceThenMarks(t *testing.T) {
	ing := &fakeIngest{
		attempts: map[model.SourceID]int{},
		errFor:   map[model.SourceID]error{"A": errTimeout{}},
	}
	srcs := &fakeSources{due: mkSources(1)}
	runs := &fakeRuns{}
	r := newRunner(ing, runs, srcs, &fakeProbe{}, Config{Retries: 1})

	st, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Failed != 1 || st.OK != 0 {
		t.Fatalf("stats = %+v", st)
	}
	if ing.attempts["A"] != 2 {
		t.Fatalf("应尝试 2 次（首试 + 重试 1 次），实际 %d", ing.attempts["A"])
	}
	if len(srcs.failed) != 1 {
		t.Fatalf("MarkFailure 应调用 1 次（按轮计一次失败）")
	}
	// 失败原因存枚举（F-07 last_failure_reason 口径）
	if srcs.failMsg[0] != "timeout" {
		t.Fatalf("failure reason = %q, want timeout", srcs.failMsg[0])
	}
	if runs.finished[0].status != "completed" {
		t.Fatalf("单源失败不阻塞整轮（需求 4.4），status = %q", runs.finished[0].status)
	}
}

func TestRoundRetrySucceeds(t *testing.T) {
	ing := &fakeIngest{
		attempts: map[model.SourceID]int{},
		errOnce:  map[model.SourceID]error{"A": errTimeout{}},
		nFor:     map[model.SourceID]int{"A": 2},
	}
	srcs := &fakeSources{due: mkSources(1)}
	r := newRunner(ing, &fakeRuns{}, srcs, &fakeProbe{}, Config{})
	st, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.OK != 1 || st.Failed != 0 || st.NewArticles != 2 {
		t.Fatalf("重试成功应计 ok: %+v", st)
	}
	if ing.attempts["A"] != 2 {
		t.Fatalf("attempts = %d, want 2", ing.attempts["A"])
	}
}

func TestRoundSkipped304(t *testing.T) {
	// 304 = IngestSource 返回 (0, nil) + probe 报告 not modified（port 口径）。
	ing := &fakeIngest{attempts: map[model.SourceID]int{}, nFor: map[model.SourceID]int{"A": 0}}
	probe := &fakeProbe{ids: map[model.SourceID]bool{"A": true, "B": false}}
	srcs := &fakeSources{due: mkSources(2)}
	r := newRunner(ing, &fakeRuns{}, srcs, probe, Config{})
	st, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Skipped304 != 1 || st.OK != 2 {
		t.Fatalf("304 统计失败: %+v", st)
	}
}

func TestRoundDeadlineBacklog(t *testing.T) {
	// 慢源阻塞到轮 deadline 之后返回取消：未完成 → backlog，不计失败
	//（B-09-05；E-09-03 已完成部分不回滚）。
	ing := &blockingIngest{wait: 350 * time.Millisecond}
	srcs := &fakeSources{due: mkSources(3)}
	runs := &fakeRuns{}
	r := newRunner(ing, runs, srcs, &fakeProbe{}, Config{Deadline: 300 * time.Millisecond, Timeout: 10 * time.Millisecond})

	st, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != "deadline_exceeded" {
		t.Fatalf("status = %s, want deadline_exceeded", st.Status)
	}
	// 3 个源全部在 deadline 内未完成 → 全部 backlog
	if len(st.Backlog) != 3 {
		t.Fatalf("backlog = %d, want 3", len(st.Backlog))
	}
	if st.Failed != 0 {
		t.Fatalf("deadline 未完成不应计失败: %+v", st)
	}
	if runs.finished[0].status != "deadline_exceeded" {
		t.Fatalf("crawl_runs 状态 = %s", runs.finished[0].status)
	}
	// 留痕 JSON 里有 backlog 内容
	if runs.finished[0].backlogJSON == "[]" {
		t.Fatalf("backlog JSON 不应为空: %q", runs.finished[0].backlogJSON)
	}
}

func TestRoundReentryBlocked(t *testing.T) {
	runs := &fakeRuns{active: "old-run"}
	r := newRunner(&fakeIngest{}, runs, &fakeSources{due: mkSources(1)}, &fakeProbe{}, Config{})
	_, err := r.Run(context.Background())
	if !errors.Is(err, ErrReentry) {
		t.Fatalf("应返回 ErrReentry（E-09-01），得到 %v", err)
	}
	if len(runs.started) != 0 {
		t.Fatal("防重入命中时不应 StartRun")
	}
}

func TestRoundConcurrencyLimit(t *testing.T) {
	// 5 个源、并发 2：任意时刻 in-flight ≤ 2。
	var inFlight, maxInFlight atomic.Int64
	release := make(chan struct{})
	ing := &countingIngest{inFlight: &inFlight, max: &maxInFlight, release: release}
	srcs := &fakeSources{due: mkSources(5)}
	r := newRunner(ing, &fakeRuns{}, srcs, &fakeProbe{}, Config{Concurrency: 2, Timeout: 5 * time.Second})

	done := make(chan struct{})
	go func() { _, _ = r.Run(context.Background()); close(done) }()
	time.Sleep(100 * time.Millisecond)
	if got := maxInFlight.Load(); got > 2 {
		t.Fatalf("并发超限：max in-flight = %d, want ≤2", got)
	}
	close(release)
	<-done
}

// ---- 错误分类 ----

func TestReasonOf(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{context.DeadlineExceeded, "timeout"},
		{errTimeout{}, "timeout"},            // Reasoner（rss 错误形态）
		{errBlocked{}, "ssrf_link_local"},    // Reasoner
		{errors.New("别的错"), "source_failed"}, // 兜底
	}
	for _, c := range cases {
		if got := reasonOf(c.err); got != c.want {
			t.Errorf("reasonOf(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// ---- fake 错误形态（模拟 rss 包的 Reasoner 实现）----

type errTimeout struct{}

func (errTimeout) Error() string  { return "timeout" }
func (errTimeout) Reason() string { return "timeout" }

type errBlocked struct{}

func (errBlocked) Error() string  { return "blocked" }
func (errBlocked) Reason() string { return "ssrf_link_local" }

// blockingIngest：慢源，阻塞 wait 时长后返回取消（模拟轮 deadline 内
// 一直未完成的 in-flight 源）。
type blockingIngest struct {
	wait time.Duration
}

func (b *blockingIngest) IngestSource(_ context.Context, _ *model.Source) (int, error) {
	time.Sleep(b.wait)
	return 0, context.Canceled
}

// countingIngest：统计并发 in-flight，挂起直到 release 关闭。
type countingIngest struct {
	inFlight *atomic.Int64
	max      *atomic.Int64
	release  chan struct{}
	first    atomic.Bool
}

func (c *countingIngest) IngestSource(ctx context.Context, _ *model.Source) (int, error) {
	n := c.inFlight.Add(1)
	for {
		m := c.max.Load()
		if n <= m || c.max.CompareAndSwap(m, n) {
			break
		}
	}
	defer c.inFlight.Add(-1)
	<-c.release
	return 0, nil
}

// 编译期断言：port.SourceRepository 的 fake 满足接口。
var _ port.SourceRepository = (*fakeSources)(nil)
