package claim

import (
	"context"
	"errors"
	"testing"
	"time"

	"blogroam/core/model"
)

// T-4.4 定期复查：命中清零、连续缺失达阈值解除并通知、网络故障不计缺失。

type reviewClock struct{ t time.Time }

func (c reviewClock) Now() time.Time { return c.t }

type fakeReviewStore struct {
	claims    []*Claim
	misses    map[string]int
	cleared   []string
	revoked   []string
	threshold int
	fetchErr  error
}

func newFakeReviewStore(c ...*Claim) *fakeReviewStore {
	return &fakeReviewStore{claims: c, misses: map[string]int{}, threshold: DefaultReviewMissThreshold}
}

func (s *fakeReviewStore) ListClaimed(context.Context, int) ([]*Claim, error) {
	return s.claims, nil
}

func (s *fakeReviewStore) RecordReviewMiss(_ context.Context, id string, threshold int, _ int64) (bool, error) {
	if s.fetchErr != nil {
		return false, s.fetchErr
	}
	s.misses[id]++
	return s.misses[id] >= threshold, nil
}

func (s *fakeReviewStore) ClearReviewMisses(_ context.Context, id string, _ int64) error {
	s.cleared = append(s.cleared, id)
	s.misses[id] = 0
	return nil
}

func (s *fakeReviewStore) Get(_ context.Context, id string) (*Claim, bool, error) {
	for _, c := range s.claims {
		if c.ID == id {
			return c, true, nil
		}
	}
	return nil, false, nil
}

func (s *fakeReviewStore) SetRevoked(_ context.Context, id string, _ int64) (bool, error) {
	for _, c := range s.claims {
		if c.ID == id && c.Status == StatusClaimed {
			c.Status = StatusRevoked
			s.revoked = append(s.revoked, id)
			return true, nil
		}
	}
	return false, nil
}

type fakeReviewVerifier struct {
	found map[string]bool
	err   error
}

func (v *fakeReviewVerifier) VerifyChallenge(_ context.Context, blogID, _, _ string) (bool, error) {
	if v.err != nil {
		return false, v.err
	}
	return v.found[blogID], nil
}

type fakeReviewNotifier struct{ kinds []model.OutboxKind }

func (n *fakeReviewNotifier) Notify(_ context.Context, kind model.OutboxKind, _, _, _ string, _ model.OutboxChannel) error {
	n.kinds = append(n.kinds, kind)
	return nil
}

func claimed(id string) *Claim {
	return &Claim{ID: id, BlogID: "b-" + id, OwnerEmail: "u-1",
		Method: MethodRSSChallenge, Challenge: "BR-" + id, Status: StatusClaimed}
}

func TestReviewClearsMissesWhenChallengePresent(t *testing.T) {
	c := claimed("c1")
	st := newFakeReviewStore(c)
	st.misses[c.ID] = 2
	rv := NewReviewer(st, &fakeReviewVerifier{found: map[string]bool{c.BlogID: true}},
		&fakeReviewNotifier{}, reviewClock{t: time.Unix(1700000000, 0)})
	checked, revoked, err := rv.Review(context.Background(), 10)
	if err != nil || checked != 1 || revoked != 0 {
		t.Fatalf("命中应检查 1 条且不解除: checked=%d revoked=%d err=%v", checked, revoked, err)
	}
	if len(st.cleared) != 1 || st.misses[c.ID] != 0 || c.Status != StatusClaimed {
		t.Fatalf("命中后应清零计数且不改状态: %+v", st)
	}
}

func TestReviewRevokesAfterConsecutiveMisses(t *testing.T) {
	c := claimed("c2")
	st := newFakeReviewStore(c)
	rv := NewReviewer(st, &fakeReviewVerifier{found: map[string]bool{}},
		&fakeReviewNotifier{}, reviewClock{t: time.Unix(1700000000, 0)})
	for i := 1; i <= 3; i++ {
		_, revoked, err := rv.Review(context.Background(), 10)
		if err != nil {
			t.Fatalf("第 %d 轮复查: %v", i, err)
		}
		if i < 3 && revoked != 0 {
			t.Fatalf("第 %d 次缺失不应解除认领", i)
		}
		if i == 3 && revoked != 1 {
			t.Fatalf("第 3 次连续缺失应解除 1 条，实际 %d", revoked)
		}
	}
	if c.Status != StatusRevoked || len(st.revoked) != 1 {
		t.Fatalf("状态未转为 revoked: %+v", c)
	}
	// 解除后不再进入复查列表（由 ListClaimed 的 status 过滤保证）。
	st.claims = nil
	checked, _, _ := rv.Review(context.Background(), 10)
	if checked != 0 {
		t.Fatalf("已解除记录不应再复查，实际 %d", checked)
	}
}

func TestReviewIgnoresNetworkFailure(t *testing.T) {
	c := claimed("c3")
	st := newFakeReviewStore(c)
	rv := NewReviewer(st, &fakeReviewVerifier{err: errors.New("timeout")},
		&fakeReviewNotifier{}, reviewClock{t: time.Unix(1700000000, 0)})
	checked, revoked, err := rv.Review(context.Background(), 10)
	if err != nil || checked != 0 || revoked != 0 {
		t.Fatalf("网络故障应跳过且不计缺失: checked=%d revoked=%d err=%v", checked, revoked, err)
	}
	if st.misses[c.ID] != 0 || c.Status != StatusClaimed {
		t.Fatalf("临时故障不得解除认领: %+v", st)
	}
}

func TestReviewRequiresVerifier(t *testing.T) {
	rv := NewReviewer(newFakeReviewStore(), nil, nil, reviewClock{t: time.Unix(1700000000, 0)})
	if _, _, err := rv.Review(context.Background(), 10); err == nil {
		t.Fatal("未装配 verifier 应明确报错，而不是静默跳过")
	}
}
