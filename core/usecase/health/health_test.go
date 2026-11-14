package health

import (
	"context"
	"errors"
	"testing"
	"time"

	"blogroam/core/event"
	"blogroam/core/model"
	"blogroam/core/port"
)

// T-2.12 / T-2.13 状态机单测：fake 存储 / 通知 / 事件总线 / 发现器，
// 不启库、不发网络（结构 §10.2）。

type fakeClock struct{ t time.Time }

func (c fakeClock) Now() time.Time { return c.t }

type fakeStore struct {
	cur          *model.Source
	saveCalls    int
	markCalls    int
	updateCalls  int
	clearCalls   int
	lastUpdate   string
	lastFrom     string
	updateResult bool
	owner        string
	hasOwner     bool
}

func (s *fakeStore) SourceByID(_ context.Context, id model.SourceID) (*model.Source, bool, error) {
	if s.cur == nil || s.cur.ID != id {
		return nil, false, nil
	}
	cp := *s.cur
	return &cp, true, nil
}

func (s *fakeStore) Save(_ context.Context, v *model.Source) error {
	s.saveCalls++
	cp := *v
	s.cur = &cp
	return nil
}

func (s *fakeStore) MarkFailure(_ context.Context, _ model.SourceID, _ error) error {
	s.markCalls++
	if s.cur != nil {
		cp := *s.cur
		cp.ConsecutiveFailures++
		s.cur = &cp
	}
	return nil
}

func (s *fakeStore) UpdateFeed(_ context.Context, _ model.SourceID, _, newURL, from string, _ int64) (bool, error) {
	s.updateCalls++
	s.lastUpdate, s.lastFrom = newURL, from
	return s.updateResult, nil
}

func (s *fakeStore) ClearPendingFeed(context.Context, model.SourceID) error {
	s.clearCalls++
	return nil
}

func (s *fakeStore) OwnerOf(context.Context, model.SourceID) (string, bool, error) {
	return s.owner, s.hasOwner, nil
}

func (s *fakeStore) ListByStatus(_ context.Context, status model.BlogStatus, _ int) ([]*model.Source, error) {
	if s.cur != nil && s.cur.Status == status {
		return []*model.Source{s.cur}, nil
	}
	return nil, nil
}

type fakeNotices struct{ msgs []*model.OutboxMessage }

func (n *fakeNotices) Enqueue(_ context.Context, m *model.OutboxMessage) error {
	n.msgs = append(n.msgs, m)
	return nil
}

type fakeBus struct{ events []event.Event }

func (b *fakeBus) Publish(_ context.Context, e event.Event) error {
	b.events = append(b.events, e)
	return nil
}

type fakeDiscoverer struct {
	candidates []port.FeedCandidate
	valid      map[string]bool
	verified   []string
}

func (d *fakeDiscoverer) Candidates(context.Context, *model.Source) ([]port.FeedCandidate, error) {
	return d.candidates, nil
}

func (d *fakeDiscoverer) VerifyFeed(_ context.Context, u string) (bool, error) {
	d.verified = append(d.verified, u)
	return d.valid[u], nil
}

func newFixture(threshold int) (*UseCase, *fakeStore, *fakeNotices, *fakeBus, *fakeDiscoverer) {
	st := &fakeStore{
		cur:          &model.Source{ID: "s-1", Name: "测试博客", FeedURL: "https://a.example/feed", Status: model.BlogStatusNormal},
		updateResult: true, hasOwner: true, owner: "u-1",
	}
	no, bus := &fakeNotices{}, &fakeBus{}
	disc := &fakeDiscoverer{valid: map[string]bool{}}
	uc := New(st, no, bus, disc, threshold, fakeClock{t: time.Unix(1_700_000_000, 0)})
	return uc, st, no, bus, disc
}

func TestOnFailureTurnsAbnormalAtThreshold(t *testing.T) {
	uc, st, no, bus, disc := newFixture(3)
	disc.candidates = []port.FeedCandidate{{URL: "https://a.example/new", From: "homepage_link"}}
	ctx := context.Background()

	for i := 1; i <= 2; i++ {
		if err := uc.OnFailure(ctx, st.cur, "timeout"); err != nil {
			t.Fatalf("第 %d 次失败: %v", i, err)
		}
		if st.cur.Status != model.BlogStatusNormal {
			t.Fatalf("第 %d 次失败不应转 abnormal", i)
		}
	}
	if err := uc.OnFailure(ctx, st.cur, "timeout"); err != nil {
		t.Fatalf("第 3 次失败: %v", err)
	}
	if st.cur.Status != model.BlogStatusAbnormal || st.cur.ConsecutiveFailures != 3 {
		t.Fatalf("达阈值应转 abnormal: %+v", st.cur)
	}
	if len(bus.events) != 1 {
		t.Fatalf("应发布 1 个异常事件，实际 %d", len(bus.events))
	}
	if _, ok := bus.events[0].(event.SourceBecameUnhealthy); !ok {
		t.Fatalf("事件类型错误: %T", bus.events[0])
	}
	if len(no.msgs) != 1 || no.msgs[0].Kind != model.OutboxKindSourceUnhealthy {
		t.Fatalf("应入队 1 条源异常通知，实际 %+v", no.msgs)
	}
	if no.msgs[0].Recipient != "user:u-1" {
		t.Fatalf("通知收件人应按认领关系解析: %q", no.msgs[0].Recipient)
	}
	// 转 abnormal 时顺带触发一次自动发现（T-2.13）。
	if len(disc.verified) != 1 {
		t.Fatalf("转异常后应尝试自动发现，实际验证 %v", disc.verified)
	}
}

func TestOnSuccessClearsFailuresAndRecovers(t *testing.T) {
	uc, st, no, bus, _ := newFixture(5)
	st.cur.Status = model.BlogStatusAbnormal
	st.cur.ConsecutiveFailures = 7
	st.cur.LastFailureReason = "timeout"
	ctx := context.Background()
	if err := uc.OnSuccess(ctx, &model.Source{ID: "s-1", LastSuccessAt: 111, LastCheckedAt: 222}); err != nil {
		t.Fatalf("OnSuccess: %v", err)
	}
	if st.cur.Status != model.BlogStatusNormal || st.cur.ConsecutiveFailures != 0 || st.cur.LastFailureReason != "" {
		t.Fatalf("成功后应回 normal 且清零: %+v", st.cur)
	}
	if st.cur.LastSuccessAt != 111 || st.cur.LastCheckedAt != 222 {
		t.Fatalf("成功时间未记账: %+v", st.cur)
	}
	if len(no.msgs) != 1 || no.msgs[0].Kind != model.OutboxKindSourceRecovered {
		t.Fatalf("恢复通知缺失: %+v", no.msgs)
	}
	if len(bus.events) != 1 {
		t.Fatalf("恢复事件缺失: %+v", bus.events)
	}
	if _, ok := bus.events[0].(event.SourceRecovered); !ok {
		t.Fatalf("事件类型错误: %T", bus.events[0])
	}
}

func TestDiscoverPicksFirstValidCandidateAndUpdatesFeed(t *testing.T) {
	uc, st, _, bus, disc := newFixture(5)
	disc.candidates = []port.FeedCandidate{
		{URL: "https://a.example/link", From: "homepage_link"},
		{URL: "https://a.example/feed2", From: "common_path"},
	}
	disc.valid["https://a.example/feed2"] = true
	ok, err := uc.Discover(context.Background(), st.cur)
	if err != nil || !ok {
		t.Fatalf("应命中第二个候选: ok=%v err=%v", ok, err)
	}
	if st.lastUpdate != "https://a.example/feed2" || st.lastFrom != "common_path" {
		t.Fatalf("feed 更新参数错误: %q / %q", st.lastUpdate, st.lastFrom)
	}
	if st.clearCalls != 0 {
		t.Fatal("命中后不应清 pending")
	}
	if len(bus.events) != 1 {
		t.Fatalf("应发布恢复事件，实际 %+v", bus.events)
	}
}

func TestDiscoverKeepsAbnormalWhenNothingWorks(t *testing.T) {
	uc, st, _, _, disc := newFixture(5)
	disc.candidates = []port.FeedCandidate{{URL: "https://a.example/dead", From: "common_path"}}
	ok, err := uc.Discover(context.Background(), st.cur)
	if err != nil || ok {
		t.Fatalf("无有效候选应返回 false: ok=%v err=%v", ok, err)
	}
	if st.updateCalls != 0 || st.clearCalls != 1 {
		t.Fatalf("不应改 feed，且要清 pending: update=%d clear=%d", st.updateCalls, st.clearCalls)
	}
}

func TestChangeFeedRejectsInvalidWithoutOverwriting(t *testing.T) {
	uc, st, _, _, disc := newFixture(5)
	original := st.cur.FeedURL
	_, err := uc.ChangeFeed(context.Background(), "s-1", "https://a.example/broken", "manual")
	if !errors.Is(err, ErrFeedInvalid) {
		t.Fatalf("验证失败应返回 ErrFeedInvalid，实际 %v", err)
	}
	if st.updateCalls != 0 || st.cur.FeedURL != original {
		t.Fatalf("无效 feed 不得覆盖原值: %q", st.cur.FeedURL)
	}
	disc.valid["https://a.example/ok"] = true
	status, err := uc.ChangeFeed(context.Background(), "s-1", "https://a.example/ok", "manual")
	if err != nil || status != model.BlogStatusNormal {
		t.Fatalf("验证通过应生效: status=%v err=%v", status, err)
	}
	if st.lastUpdate != "https://a.example/ok" {
		t.Fatalf("未写入新 feed: %q", st.lastUpdate)
	}
}

func TestRetryAndOffline(t *testing.T) {
	uc, st, _, _, disc := newFixture(5)
	st.cur.Status = model.BlogStatusAbnormal
	disc.valid[st.cur.FeedURL] = true
	status, err := uc.Retry(context.Background(), "s-1")
	if err != nil || status != model.BlogStatusNormal {
		t.Fatalf("当前 feed 可解析应恢复: status=%v err=%v", status, err)
	}
	if err := uc.Offline(context.Background(), "s-1"); err != nil {
		t.Fatalf("Offline: %v", err)
	}
	if st.cur.Status != model.BlogStatusOffline {
		t.Fatalf("下架应只改状态: %+v", st.cur)
	}
	if _, err := uc.Retry(context.Background(), "missing"); err == nil {
		t.Fatal("不存在的源应返回错误（E-07-07）")
	}
}
