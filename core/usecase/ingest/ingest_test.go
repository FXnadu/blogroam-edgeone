package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"blogroam/core/event"
	"blogroam/core/model"
	"blogroam/core/port"
)

// ---- fakes：不启数据库、不发网络请求（结构 §10 指标 2）----

type fakeFetcher struct {
	feeds  map[model.SourceID]*port.FetchedFeed
	errFor map[model.SourceID]error
	calls  []model.SourceID
}

func (f *fakeFetcher) Fetch(_ context.Context, s *model.Source) (*port.FetchedFeed, error) {
	f.calls = append(f.calls, s.ID)
	if err, ok := f.errFor[s.ID]; ok {
		return nil, err
	}
	feed := f.feeds[s.ID]
	if feed == nil {
		return &port.FetchedFeed{}, nil
	}
	return feed, nil
}

type fakeWriter struct {
	// inserted 按 URL 顺序返回「新插入」的 ID 子集（模拟 ON CONFLICT 忽略）
	inserted map[string]bool // url -> is new
	idSeq    int
	got      []*model.Article
}

func (w *fakeWriter) UpsertBatch(_ context.Context, items []*model.Article) ([]model.ArticleID, error) {
	w.got = append(w.got, items...)
	var ids []model.ArticleID
	for _, it := range items {
		if w.inserted[it.URL] {
			w.idSeq++
			// 与真实适配层一致：ID 在写入时生成（结构 §4.1）
			it.ID = model.ArticleID(fakeID(w.idSeq))
			ids = append(ids, it.ID)
		}
	}
	return ids, nil
}

func fakeID(n int) string {
	// 26 位定长的伪 ID，形状与 ULID 一致即可
	const alpha = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	s := make([]byte, 26)
	for i := range s {
		s[i] = alpha[n%(i+7)%len(alpha)]
	}
	return "01JTEST" + string(s[7:])
}

type fakeBus struct {
	events []event.Event
}

func (b *fakeBus) Publish(_ context.Context, e event.Event) error {
	b.events = append(b.events, e)
	return nil
}

type fakeRepo struct {
	due      []*model.Source
	saved    []*model.Source
	failed   []model.SourceID
	failErrs []error
}

func (r *fakeRepo) ListDue(_ context.Context, _ time.Time, _ int) ([]*model.Source, error) {
	return r.due, nil
}

func (r *fakeRepo) Save(_ context.Context, s *model.Source) error {
	r.saved = append(r.saved, s)
	return nil
}

func (r *fakeRepo) MarkFailure(_ context.Context, id model.SourceID, reason error) error {
	r.failed = append(r.failed, id)
	r.failErrs = append(r.failErrs, reason)
	return nil
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

var testTime = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func newUseCase(ff *fakeFetcher, fw *fakeWriter, bus port.Publisher, fr *fakeRepo) *UseCase {
	return New(fr, ff, fw, bus, &fakeClock{t: testTime})
}

func src(id model.SourceID) *model.Source {
	return &model.Source{ID: id, Name: "n", SiteURL: "https://s", FeedURL: "https://f", Status: model.BlogStatusNormal}
}

// ---- IngestSource ----

func TestIngestSourceInsertsAndPublishes(t *testing.T) {
	ff := &fakeFetcher{feeds: map[model.SourceID]*port.FetchedFeed{
		"s1": {Items: []port.FetchedItem{
			{GUID: "g1", URL: "https://a/1", NormalizedURL: "https://a/1", Title: "t1", PublishedAt: 100, Tags: []model.Tag{"Go"}},
			{GUID: "", URL: "https://a/2", NormalizedURL: "https://a/2", Title: "t2", PublishedAt: 200},
		}},
	}}
	fw := &fakeWriter{inserted: map[string]bool{"https://a/1": true, "https://a/2": true}}
	fb := &fakeBus{}
	uc := newUseCase(ff, fw, fb, &fakeRepo{})

	n, err := uc.IngestSource(context.Background(), src("s1"))
	if err != nil {
		t.Fatalf("IngestSource: %v", err)
	}
	if n != 2 {
		t.Fatalf("new articles = %d, want 2", n)
	}
	if len(fw.got) != 2 {
		t.Fatalf("writer got %d items, want 2", len(fw.got))
	}
	if fw.got[0].BlogID != model.BlogID("s1") {
		t.Fatalf("BlogID = %q, want s1", fw.got[0].BlogID)
	}
	if fw.got[0].Tags[0] != model.Tag("Go") {
		t.Fatalf("tag not passed through: %q", fw.got[0].Tags[0])
	}
	if len(fb.events) != 2 {
		t.Fatalf("published %d events, want 2", len(fb.events))
	}
	for _, e := range fb.events {
		ad, ok := e.(event.ArticleDiscovered)
		if !ok {
			t.Fatalf("unexpected event type %T", e)
		}
		if ad.SourceID != "s1" || ad.At != testTime {
			t.Fatalf("bad event payload: %+v", ad)
		}
	}
}

func TestIngestSourceDuplicatesPublishNothing(t *testing.T) {
	// GUID / 规范化 URL 冲突：幂等忽略，不发布事件（需求 4.4）
	ff := &fakeFetcher{feeds: map[model.SourceID]*port.FetchedFeed{
		"s1": {Items: []port.FetchedItem{
			{URL: "https://a/1", NormalizedURL: "https://a/1", Title: "t", PublishedAt: 1},
		}},
	}}
	fw := &fakeWriter{inserted: map[string]bool{}} // 全部冲突
	fb := &fakeBus{}
	uc := newUseCase(ff, fw, fb, &fakeRepo{})

	n, err := uc.IngestSource(context.Background(), src("s1"))
	if err != nil || n != 0 {
		t.Fatalf("dup ingest: n=%d err=%v, want 0 nil", n, err)
	}
	if len(fb.events) != 0 {
		t.Fatalf("published %d events for duplicates, want 0", len(fb.events))
	}
}

func TestIngestSourceFetchError(t *testing.T) {
	boom := errors.New("timeout")
	ff := &fakeFetcher{errFor: map[model.SourceID]error{"s1": boom}}
	fw := &fakeWriter{}
	uc := newUseCase(ff, fw, &fakeBus{}, &fakeRepo{})

	n, err := uc.IngestSource(context.Background(), src("s1"))
	if err == nil {
		t.Fatal("want error on fetch failure")
	}
	if n != 0 || len(fw.got) != 0 {
		t.Fatalf("writer should not be called on fetch error (n=%d, items=%d)", n, len(fw.got))
	}
}

func TestIngestSourceEmptyFeedIsHealthy(t *testing.T) {
	// 304 / 空 feed：不算失败、不算新文章
	ff := &fakeFetcher{feeds: map[model.SourceID]*port.FetchedFeed{"s1": {}}}
	uc := newUseCase(ff, &fakeWriter{}, &fakeBus{}, &fakeRepo{})

	n, err := uc.IngestSource(context.Background(), src("s1"))
	if err != nil || n != 0 {
		t.Fatalf("empty feed: n=%d err=%v, want 0 nil", n, err)
	}
}

// ---- 认领验证文章筛除（F-05 §4）----

type fakeChallenges struct {
	tokens map[string][]string
	err    error
	calls  []string
}

func (f *fakeChallenges) ListChallenges(_ context.Context, blogID string) ([]string, error) {
	f.calls = append(f.calls, blogID)
	if f.err != nil {
		return nil, f.err
	}
	return f.tokens[blogID], nil
}

func TestIngestSourceSkipsOwnClaimChallengeOnly(t *testing.T) {
	// 只挡本博客用过的验证码：别的博客的凭证出现在标题里是正常内容，
	// 且包含口径要与归属验证一致（整串包含，不要求标题等于验证码）。
	ff := &fakeFetcher{feeds: map[model.SourceID]*port.FetchedFeed{
		"s1": {Items: []port.FetchedItem{
			{URL: "https://a/1", NormalizedURL: "https://a/1", Title: "普通文章", PublishedAt: 1},
			{URL: "https://a/2", NormalizedURL: "https://a/2", Title: "随笔一篇 BR-ownown", PublishedAt: 2},
			{URL: "https://a/3", NormalizedURL: "https://a/3", Title: "聊聊 BR-other 前缀", PublishedAt: 3},
		}},
	}}
	fw := &fakeWriter{inserted: map[string]bool{"https://a/1": true, "https://a/3": true}}
	fc := &fakeChallenges{tokens: map[string][]string{"s1": {"BR-ownown"}}}
	fr := &fakeRepo{}
	uc := New(fr, ff, fw, &fakeBus{}, &fakeClock{t: testTime}, WithClaimChallenges(fc))

	n, err := uc.IngestSource(context.Background(), src("s1"))
	if err != nil {
		t.Fatalf("IngestSource: %v", err)
	}
	if n != 2 || len(fw.got) != 2 {
		t.Fatalf("n=%d items=%d, want 2/2（只挡验证文章）", n, len(fw.got))
	}
	for _, it := range fw.got {
		if strings.Contains(it.Title, "BR-ownown") {
			t.Fatalf("验证文章仍被入库: %q", it.Title)
		}
	}
	if len(fc.calls) != 1 || fc.calls[0] != "s1" {
		t.Fatalf("challenge lookups = %v, want [s1]", fc.calls)
	}
}

func TestIngestSourceVerificationOnlyFeedIsHealthy(t *testing.T) {
	// 整份 feed 只有验证文章：不写库、不报错、源仍算健康。
	ff := &fakeFetcher{feeds: map[model.SourceID]*port.FetchedFeed{
		"s1": {Items: []port.FetchedItem{
			{URL: "https://a/1", NormalizedURL: "https://a/1", Title: "BR-ownown", PublishedAt: 1},
		}},
	}}
	fw := &fakeWriter{inserted: map[string]bool{"https://a/1": true}}
	fr := &fakeRepo{}
	uc := New(fr, ff, fw, &fakeBus{}, &fakeClock{t: testTime},
		WithClaimChallenges(&fakeChallenges{tokens: map[string][]string{"s1": {"BR-ownown"}}}))

	n, err := uc.IngestSource(context.Background(), src("s1"))
	if err != nil || n != 0 {
		t.Fatalf("n=%d err=%v, want 0 nil", n, err)
	}
	if len(fw.got) != 0 {
		t.Fatalf("writer got %d items, want 0", len(fw.got))
	}
	if len(fr.failed) != 0 {
		t.Fatalf("source marked failed: %v", fr.failed)
	}
}

func TestIngestSourceChallengeLookupFailureFailsOpen(t *testing.T) {
	// 读验证码失败一律放行：宁可多展示一篇验证文章，也不能把源判 abnormal。
	ff := &fakeFetcher{feeds: map[model.SourceID]*port.FetchedFeed{
		"s1": {Items: []port.FetchedItem{
			{URL: "https://a/1", NormalizedURL: "https://a/1", Title: "BR-ownown", PublishedAt: 1},
		}},
	}}
	fw := &fakeWriter{inserted: map[string]bool{"https://a/1": true}}
	fr := &fakeRepo{}
	uc := New(fr, ff, fw, &fakeBus{}, &fakeClock{t: testTime},
		WithClaimChallenges(&fakeChallenges{err: errors.New("db locked")}))

	n, err := uc.IngestSource(context.Background(), src("s1"))
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v, want 1 nil（fail-open）", n, err)
	}
}

// ---- RunRound ----

func TestRunRoundSingleFailureDoesNotBlock(t *testing.T) {
	// 需求 4.4：单源异常不阻塞整轮
	ff := &fakeFetcher{
		feeds: map[model.SourceID]*port.FetchedFeed{
			"s1": {Items: []port.FetchedItem{{URL: "https://a/1", NormalizedURL: "https://a/1", Title: "t", PublishedAt: 1}}},
		},
		errFor: map[model.SourceID]error{"s2": errors.New("404")},
	}
	fw := &fakeWriter{inserted: map[string]bool{"https://a/1": true}}
	fb := &fakeBus{}
	fr := &fakeRepo{due: []*model.Source{src("s1"), src("s2"), src("s3")}}
	uc := newUseCase(ff, fw, fb, fr)

	stats, err := uc.RunRound(context.Background(), testTime, 10)
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	if stats.Due != 3 || stats.OK != 2 || stats.Failed != 1 || stats.NewArticles != 1 {
		t.Fatalf("stats = %+v, want due=3 ok=2 failed=1 new=1", stats)
	}
	if len(fr.failed) != 1 || fr.failed[0] != "s2" {
		t.Fatalf("MarkFailure calls = %v, want [s2]", fr.failed)
	}
}

func TestRunRoundContextCancelStops(t *testing.T) {
	ff := &fakeFetcher{}
	fr := &fakeRepo{due: []*model.Source{src("s1"), src("s2")}}
	uc := newUseCase(ff, &fakeWriter{}, &fakeBus{}, fr)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := uc.RunRound(ctx, testTime, 10)
	if err == nil {
		t.Fatal("want ctx.Err() on cancelled context")
	}
}

func TestRunRoundPublishFailureDoesNotFailSource(t *testing.T) {
	// 订阅者出错：源仍算成功（事件订阅者不拖垮抓取，结构 §8）
	ff := &fakeFetcher{feeds: map[model.SourceID]*port.FetchedFeed{
		"s1": {Items: []port.FetchedItem{{URL: "https://a/1", NormalizedURL: "https://a/1", Title: "t", PublishedAt: 1}}},
	}}
	fw := &fakeWriter{inserted: map[string]bool{"https://a/1": true}}
	bus := &errBus{}
	fr := &fakeRepo{due: []*model.Source{src("s1")}}
	uc := newUseCase(ff, fw, bus, fr)

	stats, err := uc.RunRound(context.Background(), testTime, 10)
	if err != nil {
		t.Fatalf("RunRound: %v", err)
	}
	if stats.Failed != 0 || stats.OK != 1 || stats.NewArticles != 1 {
		t.Fatalf("stats = %+v, want ok=1 failed=0 new=1", stats)
	}
}

type errBus struct{}

func (errBus) Publish(context.Context, event.Event) error { return errors.New("subscriber boom") }
