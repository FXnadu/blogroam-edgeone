package follow

import (
	"context"
	"errors"
	"testing"

	"blogroam/core/model"
)

// fakeStore 是端口的内存实现；只验证用例语义，不依赖 SQLite（结构 §10.2）。
type fakeStore struct {
	statuses map[model.BlogID]model.BlogStatus
	follows  map[string]bool // key = userID + "|" + blogID
	followU  int
	removeU  int
	list     []*FollowedBlog
	articles []*model.Article
	listQ    PageQuery
	feedQ    PageQuery
	err      error
}

func key(u model.UserID, b model.BlogID) string { return u.String() + "|" + b.String() }

func newFakeStore() *fakeStore {
	return &fakeStore{statuses: map[model.BlogID]model.BlogStatus{}, follows: map[string]bool{}}
}

func (f *fakeStore) BlogStatus(_ context.Context, id model.BlogID) (model.BlogStatus, bool, error) {
	if f.err != nil {
		return "", false, f.err
	}
	s, ok := f.statuses[id]
	return s, ok, nil
}

func (f *fakeStore) IsFollowing(_ context.Context, u model.UserID, b model.BlogID) (bool, error) {
	return f.follows[key(u, b)], nil
}

func (f *fakeStore) CountFollowing(_ context.Context, u model.UserID) (int, error) {
	n := 0
	for k := range f.follows {
		if len(k) > len(u.String()) && k[:len(u.String())+1] == u.String()+"|" {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) Follow(_ context.Context, u model.UserID, b model.BlogID) (bool, error) {
	f.followU++
	k := key(u, b)
	if f.follows[k] {
		return false, nil
	}
	f.follows[k] = true
	return true, nil
}

func (f *fakeStore) Unfollow(_ context.Context, u model.UserID, b model.BlogID) (bool, error) {
	f.removeU++
	k := key(u, b)
	if !f.follows[k] {
		return false, nil
	}
	delete(f.follows, k)
	return true, nil
}

func (f *fakeStore) FollowerCount(_ context.Context, b model.BlogID) (int, error) {
	n := 0
	for k, ok := range f.follows {
		if ok && len(k) > len(b.String()) && k[len(k)-len(b.String())-1:] == "|"+b.String() {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListFollowing(_ context.Context, _ model.UserID, q PageQuery) ([]*FollowedBlog, error) {
	f.listQ = q
	return f.list, nil
}

func (f *fakeStore) FollowingArticles(_ context.Context, _ model.UserID, q PageQuery) ([]*model.Article, error) {
	f.feedQ = q
	return f.articles, nil
}

const (
	u1 = model.UserID("u1")
	u2 = model.UserID("u2")
	b1 = model.BlogID("b1")
	b2 = model.BlogID("b2")
)

func seedBlogs(f *fakeStore) {
	f.statuses[b1] = model.BlogStatusNormal
	f.statuses[b2] = model.BlogStatusNormal
}

func TestFollowRejectsMissingAndOffline(t *testing.T) {
	f := newFakeStore()
	uc := New(f, Config{})
	if _, err := uc.Follow(context.Background(), u1, b1); !errors.Is(err, ErrBlogNotFound) {
		t.Fatalf("missing blog err = %v, want ErrBlogNotFound", err)
	}
	f.statuses[b1] = model.BlogStatusOffline
	if _, err := uc.Follow(context.Background(), u1, b1); !errors.Is(err, ErrBlogOffline) {
		t.Fatalf("offline blog err = %v, want ErrBlogOffline", err)
	}
	if f.followU != 0 {
		t.Fatalf("follow store called %d times for rejected targets", f.followU)
	}
}

func TestFollowIdempotentAndLimit(t *testing.T) {
	f := newFakeStore()
	seedBlogs(f)
	uc := New(f, Config{MaxFollowing: 1})
	ctx := context.Background()

	st, err := uc.Follow(ctx, u1, b1)
	if err != nil || !st.Following || st.FollowerCount != 1 || !st.Changed {
		t.Fatalf("first follow = (%+v,%v), want following count=1 changed", st, err)
	}
	// 重复关注同一博客：幂等，不占新额度、不重复写。
	st2, err := uc.Follow(ctx, u1, b1)
	if err != nil || !st2.Following || st2.FollowerCount != 1 || st2.Changed || f.followU != 1 {
		t.Fatalf("duplicate follow = (%+v,%v) calls=%d", st2, err, f.followU)
	}
	// 第二个博客超过上限。
	if _, err := uc.Follow(ctx, u1, b2); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("over limit err = %v, want ErrLimitReached", err)
	}
	// 其他用户不受影响。
	if _, err := uc.Follow(ctx, u2, b2); err != nil {
		t.Fatalf("other user follow: %v", err)
	}
}

func TestUnfollowIdempotentAndOfflineAllowed(t *testing.T) {
	f := newFakeStore()
	seedBlogs(f)
	uc := New(f, Config{})
	ctx := context.Background()

	if _, err := uc.Follow(ctx, u1, b1); err != nil {
		t.Fatalf("follow: %v", err)
	}
	// 博客下架后仍允许取消关注（清理入口不能被状态机挡住）。
	f.statuses[b1] = model.BlogStatusOffline
	st, err := uc.Unfollow(ctx, u1, b1)
	if err != nil || st.Following || st.FollowerCount != 0 || !st.Changed {
		t.Fatalf("unfollow offline = (%+v,%v)", st, err)
	}
	// 重复取消：幂等成功。
	st2, err := uc.Unfollow(ctx, u1, b1)
	if err != nil || st2.Following || st2.Changed || f.removeU != 2 {
		t.Fatalf("duplicate unfollow = (%+v,%v) calls=%d", st2, err, f.removeU)
	}
	if _, err := uc.Unfollow(ctx, u1, "missing"); !errors.Is(err, ErrBlogNotFound) {
		t.Fatalf("unfollow missing err = %v", err)
	}
}

func TestStatusAndListHidesOfflineLatest(t *testing.T) {
	f := newFakeStore()
	seedBlogs(f)
	f.follows[key(u1, b1)] = true
	f.statuses[b2] = model.BlogStatusOffline
	f.list = []*FollowedBlog{
		{Blog: model.Blog{ID: b1, Status: model.BlogStatusNormal}, FollowedAt: 10,
			LatestArticle: &LatestArticle{ID: "a1", Title: "t1"}},
		{Blog: model.Blog{ID: b2, Status: model.BlogStatusOffline}, FollowedAt: 20,
			LatestArticle: &LatestArticle{ID: "a2", Title: "t2"}},
	}
	uc := New(f, Config{})
	ctx := context.Background()

	st, err := uc.Status(ctx, u1, b1)
	if err != nil || !st.Following || st.FollowerCount != 1 {
		t.Fatalf("status = (%+v,%v)", st, err)
	}
	st2, err := uc.Status(ctx, u2, b1)
	if err != nil || st2.Following {
		t.Fatalf("other user status = (%+v,%v), want not following", st2, err)
	}

	items, total, err := uc.List(ctx, u1, PageQuery{Limit: 30})
	if err != nil || total != 1 || len(items) != 2 {
		t.Fatalf("list = (%d items, total %d, err %v)", len(items), total, err)
	}
	if items[0].LatestArticle == nil || items[1].LatestArticle != nil {
		t.Fatalf("offline latest article not hidden: %+v / %+v", items[0].LatestArticle, items[1].LatestArticle)
	}
	if f.listQ.Limit != 30 {
		t.Fatalf("list query not passed through: %+v", f.listQ)
	}
}

func TestUpdatesPassesQuery(t *testing.T) {
	f := newFakeStore()
	f.articles = []*model.Article{{ID: "a1", Title: "t1"}}
	uc := New(f, Config{})
	got, err := uc.Updates(context.Background(), u1, PageQuery{Cursor: "c", Limit: 7})
	if err != nil || len(got) != 1 || f.feedQ.Cursor != "c" || f.feedQ.Limit != 7 {
		t.Fatalf("updates = (%v,%v), query=%+v", got, err, f.feedQ)
	}
}
