package crawlround

import (
	"context"
	"sync"
	"testing"

	"blogroam/core/model"
)

// T-2.9 剩余 / T-2.12 的增量装配项：不挂载时行为不变，挂载后按轮
// 把验证器与失败/成功事件交给下层用例处理（全部 fake，不启库不发网络）。

type fakeVProbe struct{ etag, lm string }

func (p fakeVProbe) ValidatorsOf(model.SourceID) (string, string) { return p.etag, p.lm }

type fakeVStore struct {
	mu    sync.Mutex
	saved map[model.SourceID][2]string
}

func (s *fakeVStore) SaveValidators(_ context.Context, id model.SourceID, etag, lm string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saved == nil {
		s.saved = map[model.SourceID][2]string{}
	}
	s.saved[id] = [2]string{etag, lm}
	return nil
}

type fakeHealth struct {
	mu      sync.Mutex
	failed  []string
	success []string
}

func (h *fakeHealth) OnFailure(_ context.Context, s *model.Source, reason string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failed = append(h.failed, s.ID.String()+":"+reason)
	return nil
}

func (h *fakeHealth) OnSuccess(_ context.Context, s *model.Source) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.success = append(h.success, s.ID.String())
	return nil
}

func TestRoundWithValidatorsAndHealthHooks(t *testing.T) {
	ing := &fakeIngest{attempts: map[model.SourceID]int{}, nFor: map[model.SourceID]int{"A": 1}}
	srcs := &fakeSources{due: mkSources(1)}
	store := &fakeVStore{}
	health := &fakeHealth{}
	r := New(Config{}, ing, srcs, &fakeRuns{}, nil, testClk, quietLog(),
		WithValidators(fakeVProbe{etag: `"v9"`, lm: "Fri, 23 Oct 2015 07:28:00 GMT"}, store),
		WithHealth(health))

	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := store.saved["A"]; got != [2]string{`"v9"`, "Fri, 23 Oct 2015 07:28:00 GMT"} {
		t.Fatalf("验证器未持久化: %+v", got)
	}
	if len(health.success) != 1 || health.success[0] != "A" || len(health.failed) != 0 {
		t.Fatalf("健康钩子未按轮接管: success=%v failed=%v", health.success, health.failed)
	}
	// 挂载健康钩子时不应再直接 MarkFailure / Save（避免双重记账）。
	if len(srcs.failed) != 0 || len(srcs.saved) != 0 {
		t.Fatalf("健康钩子与既有记账重复: failed=%v saved=%d", srcs.failed, len(srcs.saved))
	}
}

func TestRoundHealthHookReceivesFailure(t *testing.T) {
	ing := &fakeIngest{attempts: map[model.SourceID]int{}, errFor: map[model.SourceID]error{"A": errTimeout{}}}
	srcs := &fakeSources{due: mkSources(1)}
	health := &fakeHealth{}
	r := New(Config{Retries: 1}, ing, srcs, &fakeRuns{}, nil, testClk, quietLog(), WithHealth(health))
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(health.failed) != 1 || health.failed[0] != "A:timeout" {
		t.Fatalf("失败未交给健康钩子: %v", health.failed)
	}
	if len(srcs.failed) != 0 {
		t.Fatal("挂载健康钩子后仍直接写 MarkFailure")
	}
}
