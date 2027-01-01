package claim

// 认领状态机 / 唯一认领人（SingleOwnerPolicy）/ 通知入队 / 越权：全部用 fake，
// 不发网络。真实迁移 + C-09 部分唯一索引的兜底验证见
// adapter/outbound/sqlite/t4_test.go。

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"blogroam/core/model"
)

type fakeClock struct{ t time.Time }

func (c fakeClock) Now() time.Time { return c.t }

type fakeClaimStore struct {
	claims map[string]*Claim
	blogs  map[string]bool // blogID → 存在（非 offline）
}

func newFakeClaimStore() *fakeClaimStore {
	return &fakeClaimStore{claims: map[string]*Claim{}, blogs: map[string]bool{}}
}

func (s *fakeClaimStore) Create(_ context.Context, c *Claim) error {
	s.claims[c.ID] = c
	return nil
}
func (s *fakeClaimStore) Get(_ context.Context, id string) (*Claim, bool, error) {
	c, ok := s.claims[id]
	if !ok {
		return nil, false, nil
	}
	// 与 sqlite scanClaim 一致：返回独立副本，用例对返回值的内存改动
	// 不会直接改写仓储中的同一对象（RecordMiss 才是唯一写入点）。
	cp := *c
	return &cp, true, nil
}
func (s *fakeClaimStore) BlogInfo(_ context.Context, blogID string) (bool, bool, error) {
	return s.blogs[blogID], false, nil
}
func (s *fakeClaimStore) ActiveClaim(_ context.Context, blogID string) (*Claim, bool, error) {
	for _, c := range s.claims {
		if c.BlogID == blogID && c.Status == StatusClaimed {
			return c, true, nil
		}
	}
	return nil, false, nil
}
func (s *fakeClaimStore) MarkClaimed(_ context.Context, id, blogID string, now int64) (bool, error) {
	c := s.claims[id]
	if c == nil || (c.Status != StatusPending && c.Status != StatusManualReview) {
		return false, nil
	}
	// C-09：该博客已有 claimed 记录则拒绝（部分唯一索引兜底语义）。
	if _, found, _ := s.ActiveClaim(context.Background(), blogID); found {
		return false, nil
	}
	c.Status = StatusClaimed
	c.VerifiedAt = now
	return true, nil
}
func (s *fakeClaimStore) RecordMiss(_ context.Context, id string, threshold int, _ int64) (Status, error) {
	c := s.claims[id]
	c.ConsecutiveMisses++
	if c.ConsecutiveMisses >= threshold {
		c.Status = StatusManualReview
	}
	return c.Status, nil
}
func (s *fakeClaimStore) SetRejected(_ context.Context, id string) (bool, error) {
	c := s.claims[id]
	if c == nil || (c.Status != StatusPending && c.Status != StatusManualReview) {
		return false, nil
	}
	c.Status = StatusRejected
	return true, nil
}
func (s *fakeClaimStore) SetRevoked(_ context.Context, id string, now int64) (bool, error) {
	c := s.claims[id]
	if c == nil || c.Status != StatusClaimed {
		return false, nil
	}
	c.Status = StatusRevoked
	c.RevokedAt = now
	return true, nil
}
func (s *fakeClaimStore) Abandon(_ context.Context, id, ownerEmail string) (bool, error) {
	c := s.claims[id]
	if c == nil || c.OwnerEmail != ownerEmail || (c.Status != StatusPending && c.Status != StatusManualReview) {
		return false, nil
	}
	c.Status = StatusRejected
	return true, nil
}
func (s *fakeClaimStore) ListQueue(_ context.Context, _ string, _ int) ([]*Claim, error) {
	return nil, nil
}
func (s *fakeClaimStore) ListMine(_ context.Context, _ string, _ string, _ int) ([]*MineItem, error) {
	return nil, nil
}

type fakeVerifier struct {
	hit bool
	err error
}

func (v *fakeVerifier) VerifyChallenge(_ context.Context, _, _, _ string) (bool, error) {
	return v.hit, v.err
}

type notifCall struct {
	kind      model.OutboxKind
	refID     string
	recipient string
	channel   model.OutboxChannel
}

type fakeNotifier struct{ calls []notifCall }

func (n *fakeNotifier) Notify(_ context.Context, kind model.OutboxKind, refID, recipient, _ string, channel model.OutboxChannel) error {
	n.calls = append(n.calls, notifCall{kind, refID, recipient, channel})
	return nil
}

var _ Store = (*fakeClaimStore)(nil)
var _ ChallengeVerifier = (*fakeVerifier)(nil)
var _ NoticeWriter = (*fakeNotifier)(nil)

func newUC(st *fakeClaimStore, ver *fakeVerifier, nt *fakeNotifier) *UseCase {
	seq := 0
	newID := func() string { seq++; return fmt.Sprintf("claim-%d", seq) }
	return New(st, ver, nt, newID, fakeClock{time.Unix(1_700_000_000, 0)})
}

func principal(id string, role string) model.Identity {
	return model.Identity{Email: id + "@example.com", IsAdmin: role == "admin"}
}

// 状态机主路径：pending →（服务端抓取命中）→ claimed，并写认领结果通知。
func TestStateMachineVerifyHitAndNotify(t *testing.T) {
	ctx := context.Background()
	st := newFakeClaimStore()
	st.blogs["blog-1"] = true
	ver := &fakeVerifier{hit: true}
	nt := &fakeNotifier{}
	uc := newUC(st, ver, nt)

	c, err := uc.Create(ctx, principal("user-1", "blogger"), "blog-1", MethodRSSChallenge)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if c.Status != StatusPending || c.Challenge == "" {
		t.Fatalf("create: %+v", c)
	}
	got, err := uc.Verify(ctx, principal("user-1", "blogger"), c.ID)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got.Status != StatusClaimed || got.VerifiedAt == 0 {
		t.Fatalf("verify: status=%s verified_at=%d", got.Status, got.VerifiedAt)
	}
	if len(nt.calls) != 1 {
		t.Fatalf("通知入队 %d 条, want 1", len(nt.calls))
	}
	call := nt.calls[0]
	if call.kind != model.OutboxKindClaimResult || call.channel != model.OutboxChannelBoth ||
		call.recipient != "email:user-1@example.com" || call.refID != c.ID {
		t.Fatalf("通知载荷 = %+v", call)
	}
	// 已认领的记录不可再次 Verify（状态机终态）。
	if _, err := uc.Verify(ctx, principal("user-1", "blogger"), c.ID); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("verify claimed err = %v, want ErrInvalidState", err)
	}
}

// SingleOwnerPolicy / C-09：同一博客只允许一个 claimed，第二个得到 E-05-02。
func TestSingleOwnerPolicyOnlyOneClaimer(t *testing.T) {
	ctx := context.Background()
	st := newFakeClaimStore()
	st.blogs["blog-1"] = true
	ver := &fakeVerifier{hit: true}
	uc := newUC(st, ver, &fakeNotifier{})

	// 两人同时对同一未认领博客发起（此时都允许）。
	c1, err := uc.Create(ctx, principal("user-1", "blogger"), "blog-1", MethodRSSChallenge)
	if err != nil {
		t.Fatalf("create c1: %v", err)
	}
	c2, err := uc.Create(ctx, principal("user-2", "blogger"), "blog-1", MethodMetaTag)
	if err != nil {
		t.Fatalf("create c2: %v", err)
	}
	if _, err := uc.Verify(ctx, principal("user-1", "blogger"), c1.ID); err != nil {
		t.Fatalf("verify c1: %v", err)
	}
	// 第二个并发命中：MarkClaimed 条件更新失败 → ErrAlreadyClaimed。
	if _, err := uc.Verify(ctx, principal("user-2", "blogger"), c2.ID); !errors.Is(err, ErrAlreadyClaimed) {
		t.Fatalf("verify c2 err = %v, want ErrAlreadyClaimed", err)
	}
	if _, found, _ := st.ActiveClaim(ctx, "blog-1"); !found {
		t.Fatal("应恰有一个 claimed 记录")
	}
	claimed := 0
	for _, x := range st.claims {
		if x.Status == StatusClaimed {
			claimed++
		}
	}
	if claimed != 1 {
		t.Fatalf("claimed 记录数 = %d, want 1", claimed)
	}
	// 已被他人认领后，新发起直接被拒（读侧 CanClaim）。
	if _, err := uc.Create(ctx, principal("user-3", "blogger"), "blog-1", MethodRSSChallenge); !errors.Is(err, ErrAlreadyClaimed) {
		t.Fatalf("create after claimed err = %v, want ErrAlreadyClaimed", err)
	}
}

// 未命中累计 → manual_review；管理员人工兜底（拒绝必填原因 / 重复决定幂等）。
func TestMissManualReviewAndDecide(t *testing.T) {
	ctx := context.Background()
	st := newFakeClaimStore()
	st.blogs["blog-1"] = true
	ver := &fakeVerifier{hit: false}
	nt := &fakeNotifier{}
	uc := newUC(st, ver, nt)
	c, err := uc.Create(ctx, principal("user-1", "blogger"), "blog-1", MethodRSSChallenge)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	for i := 0; i < 3; i++ {
		got, err := uc.Verify(ctx, principal("user-1", "blogger"), c.ID)
		if err != nil {
			t.Fatalf("verify miss %d: %v", i, err)
		}
		if got.Status == StatusClaimed {
			t.Fatal("未命中不应进入 claimed")
		}
	}
	if c.Status != StatusManualReview || c.ConsecutiveMisses != 3 {
		t.Fatalf("miss: status=%s misses=%d, want manual_review/3", c.Status, c.ConsecutiveMisses)
	}
	if _, err := uc.Decide(ctx, c.ID, false, ""); !errors.Is(err, ErrNeedReason) {
		t.Fatalf("reject without reason err = %v, want ErrNeedReason", err)
	}
	got, err := uc.Decide(ctx, c.ID, true, "")
	if err != nil {
		t.Fatalf("decide approve: %v", err)
	}
	if got.Status != StatusClaimed {
		t.Fatalf("decide: status=%s, want claimed", got.Status)
	}
	if len(nt.calls) != 1 || nt.calls[0].kind != model.OutboxKindClaimResult {
		t.Fatalf("人工兜底应写通知: %+v", nt.calls)
	}
	if _, err := uc.Decide(ctx, c.ID, true, ""); !errors.Is(err, ErrAlreadyDecided) {
		t.Fatalf("second decide err = %v, want ErrAlreadyDecided", err)
	}
}

// 越权查看他人认领 → ErrForbidden。
func TestGetForbidden(t *testing.T) {
	ctx := context.Background()
	st := newFakeClaimStore()
	st.blogs["blog-1"] = true
	uc := newUC(st, &fakeVerifier{hit: true}, &fakeNotifier{})
	c, err := uc.Create(ctx, principal("user-1", "blogger"), "blog-1", MethodRSSChallenge)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := uc.Get(ctx, principal("user-2", "blogger"), c.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("get err = %v, want ErrForbidden", err)
	}
	// 管理员可查看。
	if _, err := uc.Get(ctx, principal("admin-1", "admin"), c.ID); err != nil {
		t.Fatalf("admin get: %v", err)
	}
}

// 复查解除（revoked）写通知；本人放弃（abandon）→ rejected。
func TestRevokeAndAbandon(t *testing.T) {
	ctx := context.Background()
	st := newFakeClaimStore()
	st.blogs["blog-1"] = true
	nt := &fakeNotifier{}
	uc := newUC(st, &fakeVerifier{hit: true}, nt)
	c, err := uc.Create(ctx, principal("user-1", "blogger"), "blog-1", MethodRSSChallenge)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := uc.Verify(ctx, principal("user-1", "blogger"), c.ID); err != nil {
		t.Fatalf("verify: %v", err)
	}
	got, err := uc.Revoke(ctx, c.ID, "连续缺失")
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if got.Status != StatusRevoked || got.RevokedAt == 0 {
		t.Fatalf("revoke: %+v", got)
	}
	if len(nt.calls) != 2 {
		t.Fatalf("认领通过 + 解除应各写 1 条通知, got %d", len(nt.calls))
	}

	st.blogs["blog-2"] = true
	c2, err := uc.Create(ctx, principal("user-2", "blogger"), "blog-2", MethodMetaTag)
	if err != nil {
		t.Fatalf("create c2: %v", err)
	}
	got2, err := uc.Abandon(ctx, principal("user-2", "blogger"), c2.ID)
	if err != nil {
		t.Fatalf("abandon: %v", err)
	}
	if got2.Status != StatusRejected {
		t.Fatalf("abandon: status=%s, want rejected", got2.Status)
	}
}
