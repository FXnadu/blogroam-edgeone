package relation

// relation_test.go 覆盖 F-14 §5 三态状态机的用例层语义（不发网络、不碰数据库）：
// 幂等、任意两态直达、目标校验顺序、两个上限独立计数、只删指定状态。
// 仓储层的真实 SQLite 语义见 adapter/outbound/sqlite/relations_test.go。

import (
	"context"
	"errors"
	"testing"

	"blogroam/core/model"
)

type relKey struct {
	user model.UserID
	blog model.BlogID
}

type fakeStore struct {
	blogs   map[model.BlogID]model.BlogStatus
	states  map[relKey]State
	setLog  []State // 记录每次实际 SetState 的目标状态
	clrLog  []State // 记录每次实际 ClearState 的状态参数
	listErr error
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		blogs:  map[model.BlogID]model.BlogStatus{},
		states: map[relKey]State{},
	}
}

func (f *fakeStore) BlogStatus(_ context.Context, id model.BlogID) (model.BlogStatus, bool, error) {
	st, ok := f.blogs[id]
	return st, ok, nil
}

func (f *fakeStore) StateOf(_ context.Context, u model.UserID, b model.BlogID) (State, error) {
	if s, ok := f.states[relKey{u, b}]; ok {
		return s, nil
	}
	return StateNeutral, nil
}

func (f *fakeStore) CountState(_ context.Context, u model.UserID, s State) (int, error) {
	n := 0
	for k, v := range f.states {
		if k.user == u && v == s {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) SetState(_ context.Context, u model.UserID, b model.BlogID, s State) (bool, error) {
	k := relKey{u, b}
	if f.states[k] == s {
		return false, nil
	}
	f.states[k] = s
	f.setLog = append(f.setLog, s)
	return true, nil
}

func (f *fakeStore) ClearState(_ context.Context, u model.UserID, b model.BlogID, s State) (bool, error) {
	k := relKey{u, b}
	f.clrLog = append(f.clrLog, s)
	if f.states[k] != s {
		return false, nil
	}
	delete(f.states, k)
	return true, nil
}

func (f *fakeStore) ListBlocked(_ context.Context, u model.UserID) ([]*BlockedBlog, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := []*BlockedBlog{}
	for k, v := range f.states {
		if k.user == u && v == StateBlocked {
			out = append(out, &BlockedBlog{BlogID: k.blog, Name: "n-" + string(k.blog), ChangedAt: 1})
		}
	}
	return out, nil
}

var _ Store = (*fakeStore)(nil)

func TestBlockIsIdempotentAndReportsChangeOnce(t *testing.T) {
	ctx := context.Background()
	f := newFakeStore()
	f.blogs["b1"] = model.BlogStatusNormal
	uc := New(f, Config{MaxBlocked: 2})

	first, err := uc.Block(ctx, "u1", "b1")
	if err != nil || first.State != StateBlocked || !first.Changed {
		t.Fatalf("first block = %+v / %v, want blocked+changed", first, err)
	}
	second, err := uc.Block(ctx, "u1", "b1")
	if err != nil || second.State != StateBlocked || second.Changed {
		t.Fatalf("duplicate block = %+v / %v, want blocked+unchanged", second, err)
	}
	if len(f.setLog) != 1 {
		t.Fatalf("SetState called %d times, want 1（幂等不重复写）", len(f.setLog))
	}
	if got, _ := f.StateOf(ctx, "u1", "b1"); got != StateBlocked {
		t.Fatalf("state = %s, want blocked", got)
	}
}

func TestBlockFromFollowingOverwritesWithoutUnfollow(t *testing.T) {
	ctx := context.Background()
	f := newFakeStore()
	f.blogs["b1"] = model.BlogStatusNormal
	f.states[relKey{"u1", "b1"}] = StateFollowing
	uc := New(f, Config{})

	res, err := uc.Block(ctx, "u1", "b1")
	if err != nil || res.State != StateBlocked || !res.Changed {
		t.Fatalf("block from following = %+v / %v", res, err)
	}
	if len(f.clrLog) != 0 {
		t.Fatalf("ClearState called %v, want none（任意两态 UPSERT 直达）", f.clrLog)
	}
	if len(f.states) != 1 || f.states[relKey{"u1", "b1"}] != StateBlocked {
		t.Fatalf("states = %v, want one blocked row", f.states)
	}
}

func TestUnblockKeepsFollowingAndReportsRealState(t *testing.T) {
	ctx := context.Background()
	f := newFakeStore()
	f.blogs["b1"] = model.BlogStatusNormal
	f.states[relKey{"u1", "b1"}] = StateFollowing
	uc := New(f, Config{})

	// 当前是 following 时取消隐藏：ClearState(blocked) 不得删掉这一行。
	res, err := uc.Unblock(ctx, "u1", "b1")
	if err != nil || res.Changed || res.State != StateFollowing {
		t.Fatalf("unblock on following = %+v / %v, want following+unchanged", res, err)
	}
	if _, ok := f.states[relKey{"u1", "b1"}]; !ok {
		t.Fatal("following row was deleted by unblock")
	}
	if len(f.clrLog) != 1 || f.clrLog[0] != StateBlocked {
		t.Fatalf("ClearState state = %v, want [blocked]", f.clrLog)
	}

	// 正常路径：blocked → neutral（幂等）。
	f.states[relKey{"u1", "b1"}] = StateBlocked
	for i := 0; i < 2; i++ {
		res, err = uc.Unblock(ctx, "u1", "b1")
		if err != nil || res.State != StateNeutral {
			t.Fatalf("unblock #%d = %+v / %v, want neutral", i+1, res, err)
		}
	}
	if len(f.states) != 0 {
		t.Fatalf("states = %v, want empty", f.states)
	}
}

func TestBlockRejectsMissingOfflineAndLimit(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name  string
		setup func(*fakeStore)
		want  error
	}{
		{
			name:  "博客不存在 → 404 先例 ErrBlogNotFound",
			setup: func(f *fakeStore) {},
			want:  ErrBlogNotFound,
		},
		{
			name: "offline 禁止新增隐藏",
			setup: func(f *fakeStore) {
				f.blogs["b1"] = model.BlogStatusOffline
			},
			want: ErrBlogOffline,
		},
		{
			name: "已达上限（BLOCK_MAX_COUNT=1）",
			setup: func(f *fakeStore) {
				f.blogs["b1"] = model.BlogStatusNormal
				f.states[relKey{"u1", "b9"}] = StateBlocked
			},
			want: ErrLimitReached,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStore()
			tc.setup(f)
			uc := New(f, Config{MaxBlocked: 1})
			_, err := uc.Block(ctx, "u1", "b1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(f.setLog) != 0 {
				t.Fatalf("SetState called %v on rejected write", f.setLog)
			}
		})
	}
}

func TestBlockAlreadyBlockedBypassesOfflineAndLimit(t *testing.T) {
	ctx := context.Background()
	f := newFakeStore()
	f.blogs["b1"] = model.BlogStatusOffline // 下架后已有关系仍保留
	f.states[relKey{"u1", "b1"}] = StateBlocked
	uc := New(f, Config{MaxBlocked: 1})

	res, err := uc.Block(ctx, "u1", "b1")
	if err != nil || res.State != StateBlocked || res.Changed {
		t.Fatalf("repeat block on offline = %+v / %v, want blocked+unchanged", res, err)
	}
	// 下架博客也允许清理关系（B-14-09 / B-14-E5）。
	res, err = uc.Unblock(ctx, "u1", "b1")
	if err != nil || res.State != StateNeutral || !res.Changed {
		t.Fatalf("unblock offline = %+v / %v, want neutral+changed", res, err)
	}
}

func TestFollowLimitIsIndependentFromBlockLimit(t *testing.T) {
	ctx := context.Background()
	f := newFakeStore()
	f.blogs["b1"] = model.BlogStatusNormal
	// 一个 following 行不占隐藏额度。
	f.states[relKey{"u1", "b9"}] = StateFollowing
	uc := New(f, Config{MaxBlocked: 1})
	res, err := uc.Block(ctx, "u1", "b1")
	if err != nil || res.State != StateBlocked {
		t.Fatalf("block with one following = %+v / %v, want blocked", res, err)
	}
}

func TestListReturnsEmptyEnvelopeAndPropagatesError(t *testing.T) {
	ctx := context.Background()
	f := newFakeStore()
	uc := New(f, Config{})

	items, total, err := uc.List(ctx, "u1")
	if err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("empty list = %v / %d / %v", items, total, err)
	}
	f.states[relKey{"u1", "b1"}] = StateBlocked
	items, total, err = uc.List(ctx, "u1")
	if err != nil || total != 1 || len(items) != 1 || items[0].BlogID != "b1" {
		t.Fatalf("list = %+v / %d / %v", items, total, err)
	}
	// u2 看不到 u1 的隐藏项（用户隔离）。
	items, total, err = uc.List(ctx, "u2")
	if err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("u2 list = %+v / %d / %v, want empty", items, total, err)
	}
	want := errors.New("db down")
	f.listErr = want
	if _, _, err := uc.List(ctx, "u1"); !errors.Is(err, want) {
		t.Fatalf("List err = %v, want %v", err, want)
	}
}
