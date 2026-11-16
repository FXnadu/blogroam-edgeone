package submission

// 状态机 / 自动检查三项 / 通过即已认领 / 通知入队 / 越权：全部用 fake，不发网络。
// 真实迁移 + 临时 SQLite 的 Store 级验证见 adapter/outbound/sqlite/t4_test.go。

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
)

type fakeClock struct{ t time.Time }

func (c fakeClock) Now() time.Time { return c.t }

type fakeSubStore struct {
	items    map[string]*Submission
	taken    map[string]bool
	approved int
}

func newFakeSubStore() *fakeSubStore {
	return &fakeSubStore{items: map[string]*Submission{}, taken: map[string]bool{}}
}

func (s *fakeSubStore) Create(_ context.Context, x *Submission) error {
	s.items[x.ID] = x
	return nil
}
func (s *fakeSubStore) Get(_ context.Context, id string) (*Submission, bool, error) {
	x, ok := s.items[id]
	return x, ok, nil
}
func (s *fakeSubStore) Save(_ context.Context, x *Submission) error {
	s.items[x.ID] = x
	return nil
}
func (s *fakeSubStore) ListMine(_ context.Context, _, _ string, _ int) ([]*Submission, error) {
	return nil, nil
}
func (s *fakeSubStore) ListQueue(_ context.Context, _ string, _ int) ([]*Submission, error) {
	return nil, nil
}
func (s *fakeSubStore) FeedTaken(_ context.Context, feedURL, _ string) (bool, error) {
	return s.taken[feedURL], nil
}
func (s *fakeSubStore) Approve(_ context.Context, x *Submission, _ string, _ int64) (bool, error) {
	if x.Status != StatusPendingReview {
		return false, nil
	}
	x.Status = StatusApproved
	s.approved++
	return true, nil
}
func (s *fakeSubStore) SetRejected(_ context.Context, id, reason, _ string, _ int64) (bool, error) {
	x, ok := s.items[id]
	if !ok || x.Status != StatusPendingReview {
		return false, nil
	}
	x.Status = StatusRejected
	x.RejectReason = reason
	return true, nil
}

type fakeChecker struct {
	res port.FeedCheckResult
	err error
}

func (c *fakeChecker) Check(_ context.Context, _, _ string) (port.FeedCheckResult, error) {
	return c.res, c.err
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

var _ Store = (*fakeSubStore)(nil)
var _ FeedChecker = (*fakeChecker)(nil)
var _ NoticeWriter = (*fakeNotifier)(nil)

func newUC(st *fakeSubStore, ck *fakeChecker, nt *fakeNotifier) (*UseCase, func() string) {
	seq := 0
	newID := func() string { seq++; return fmt.Sprintf("sub-%d", seq) }
	return New(st, ck, nt, newID, fakeClock{time.Unix(1_700_000_000, 0)}), newID
}

func principal(id string, role model.Role) *model.Principal {
	return &model.Principal{ID: model.UserID(id), Role: role}
}

func passedResult() port.FeedCheckResult {
	return port.FeedCheckResult{
		SiteReachable: true, FeedParseable: true, ArticleCount: 3,
		NormalizedFeed: "https://example.com/feed.xml",
	}
}

func validInput() Input {
	return Input{BlogName: "我的博客", SiteURL: "https://example.com", FeedURL: "https://example.com/feed.xml"}
}

// 状态机主路径 + 自动检查三项：三项全通过才入队，否则保持草稿。
func TestCreateStateMachineAndAutoCheck(t *testing.T) {
	ctx := context.Background()
	p := principal("user-1", model.RoleBlogger)

	// 检查不通过（0 篇）→ 保持 draft，不入队。
	st := newFakeSubStore()
	ck := &fakeChecker{res: port.FeedCheckResult{SiteReachable: true, FeedParseable: true, ArticleCount: 0}}
	uc, _ := newUC(st, ck, &fakeNotifier{})
	s, cr, err := uc.Create(ctx, p, validInput())
	if err != nil {
		t.Fatalf("create(draft): %v", err)
	}
	if s.Status != StatusDraft {
		t.Fatalf("status = %s, want draft", s.Status)
	}
	if cr.Passed() {
		t.Fatal("0 篇不应判 Passed")
	}
	if cr.SiteReachable != true || cr.FeedParseable != true || cr.ArticleCount != 0 {
		t.Fatalf("三项结果 = %+v", cr)
	}

	// 三项全通过 → pending_review。
	ck.res = passedResult()
	s2, cr2, err := uc.Create(ctx, p, validInput())
	if err != nil {
		t.Fatalf("create(pass): %v", err)
	}
	if s2.Status != StatusPendingReview {
		t.Fatalf("status = %s, want pending_review", s2.Status)
	}
	if !cr2.Passed() || cr2.ArticleCount != 3 {
		t.Fatalf("check = %+v, want passed with 3 articles", cr2)
	}
	if s2.FeedURL != "https://example.com/feed.xml" {
		t.Fatalf("feed_url 未采用规范化值: %s", s2.FeedURL)
	}

	// 必填缺失 → E-06-01 不写表。
	before := len(st.items)
	if _, _, err := uc.Create(ctx, p, Input{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid input err = %v, want ErrInvalidInput", err)
	}
	if len(st.items) != before {
		t.Fatal("非法输入不应写表")
	}

	// 重复 Feed → E-06-05。
	st.taken["https://example.com/feed.xml"] = true
	if _, _, err := uc.Create(ctx, p, validInput()); !errors.Is(err, ErrDuplicateFeed) {
		t.Fatalf("duplicate feed err = %v, want ErrDuplicateFeed", err)
	}
}

// CheckResult.Passed 必须三项同时满足（站点可达 / feed 可解析 / 至少 1 篇）。
func TestCheckResultPassedNeedsAllThree(t *testing.T) {
	base := CheckResult{SiteReachable: true, FeedParseable: true, ArticleCount: 1}
	if !base.Passed() {
		t.Fatal("base should pass")
	}
	cases := []CheckResult{
		{SiteReachable: false, FeedParseable: true, ArticleCount: 1},
		{SiteReachable: true, FeedParseable: false, ArticleCount: 1},
		{SiteReachable: true, FeedParseable: true, ArticleCount: 0},
	}
	for i, c := range cases {
		if c.Passed() {
			t.Fatalf("case %d = %+v 不应 Passed", i, c)
		}
	}
}

// 审核决定：通过即 approved + 通知入队（channel=both / user 收件人）；
// 拒绝必须填原因；重复决定幂等；被拒可重提。
func TestDecideApproveNotifyAndResubmit(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	ck := &fakeChecker{res: passedResult()}
	nt := &fakeNotifier{}
	uc, _ := newUC(st, ck, nt)
	p := principal("user-1", model.RoleBlogger)

	x, _, err := uc.Create(ctx, p, validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if x.Status != StatusPendingReview {
		t.Fatalf("pre status = %s", x.Status)
	}

	// 拒绝不填原因 → 拦截，状态不变。
	if _, err := uc.Decide(ctx, x.ID, "admin-1", false, ""); !errors.Is(err, ErrNeedReason) {
		t.Fatalf("reject without reason err = %v, want ErrNeedReason", err)
	}
	if x.Status != StatusPendingReview {
		t.Fatal("拒绝被拦但状态被改")
	}

	// 通过 → approved、写一次通知、单事务只消费一次。
	got, err := uc.Decide(ctx, x.ID, "admin-1", true, "")
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if got.Status != StatusApproved || st.approved != 1 {
		t.Fatalf("approve: status=%s approved=%d", got.Status, st.approved)
	}
	if len(nt.calls) != 1 {
		t.Fatalf("通知入队 %d 条, want 1", len(nt.calls))
	}
	c := nt.calls[0]
	if c.kind != model.OutboxKindSubmissionResult || c.channel != model.OutboxChannelBoth ||
		c.recipient != "user:user-1" || c.refID != x.ID {
		t.Fatalf("通知载荷 = %+v", c)
	}

	// 重复决定幂等（E-06-07）。
	if _, err := uc.Decide(ctx, x.ID, "admin-2", true, ""); !errors.Is(err, ErrAlreadyDecided) {
		t.Fatalf("second decide err = %v, want ErrAlreadyDecided", err)
	}
	if st.approved != 1 {
		t.Fatalf("approved = %d, 通过动作必须幂等", st.approved)
	}

	// 被拒 → 重提 → 回到 pending_review，重跑自动检查。
	x2, _, err := uc.Create(ctx, p, Input{
		BlogName: "B2", SiteURL: "https://b2.example.com", FeedURL: "https://b2.example.com/feed",
	})
	if err != nil {
		t.Fatalf("create x2: %v", err)
	}
	if _, err := uc.Decide(ctx, x2.ID, "admin-1", false, "内容不符"); err != nil {
		t.Fatalf("reject x2: %v", err)
	}
	got2, cr, err := uc.Resubmit(ctx, p, x2.ID)
	if err != nil {
		t.Fatalf("resubmit: %v", err)
	}
	if got2.Status != StatusPendingReview || !cr.Passed() {
		t.Fatalf("resubmit: status=%s check=%+v", got2.Status, cr)
	}
	if got2.RejectReason != "" {
		t.Fatal("重提应清空拒绝原因")
	}
}

// 越权编辑他人申请 → ErrForbidden。
func TestPatchForbidden(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	uc, _ := newUC(st, &fakeChecker{res: passedResult()}, &fakeNotifier{})
	x, _, err := uc.Create(ctx, principal("user-1", model.RoleBlogger), validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// pending_review 不可编辑，先用他人身份触发归属校验优先。
	if _, err := uc.Patch(ctx, principal("user-2", model.RoleBlogger), x.ID,
		map[string]string{"blog_name": "篡改"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("patch err = %v, want ErrForbidden", err)
	}
}

// ---- 博客自填标签（迁移 0016）----

func TestNormalizeBlogTags(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Go, 前端、随笔；Go", "Go,前端,随笔"},
		{"  摄影  ", "摄影"},
		{"", ""},
		{"a，b、c;d；e", "a,b,c,d,e"},
		{"1,2,3,4,5,6", "1,2,3,4,5,6"},
	}
	for _, c := range cases {
		got, err := NormalizeBlogTags(c.in)
		if err != nil {
			t.Fatalf("normalize %q: %v", c.in, err)
		}
		if got != c.want {
			t.Fatalf("normalize %q = %q, want %q", c.in, got, c.want)
		}
	}
	// 上限：标签 6 个、单个 40 字。
	if _, err := NormalizeBlogTags("1,2,3,4,5,6,7"); !errors.Is(err, ErrInvalidInput) {
		t.Fatal("标签超过 6 个应拒绝")
	}
	if _, err := NormalizeBlogTags(repeatRune('长', 41)); !errors.Is(err, ErrInvalidInput) {
		t.Fatal("单个标签超过 40 字应拒绝")
	}
	if got := BlogTagsOf("Go,前端"); len(got) != 2 || got[0] != "Go" || got[1] != "前端" {
		t.Fatalf("BlogTagsOf = %v", got)
	}
	if got := BlogTagsOf(""); len(got) != 0 {
		t.Fatalf("空标签应返回空数组，实际 %v", got)
	}
}

func repeatRune(r rune, n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = r
	}
	return string(out)
}

func TestSubmissionIconCreatePatchAndValidation(t *testing.T) {
	ctx := context.Background()
	p := principal("user-1", model.RoleBlogger)
	st := newFakeSubStore()
	uc, _ := newUC(st, &fakeChecker{res: passedResult()}, &fakeNotifier{})

	in := validInput()
	in.IconURL = "  https://cdn.example.com/favicon.ico  "
	x, _, err := uc.Create(ctx, p, in)
	if err != nil {
		t.Fatalf("create with icon: %v", err)
	}
	if x.IconURL != "https://cdn.example.com/favicon.ico" {
		t.Fatalf("icon_url = %q, want trimmed absolute URL", x.IconURL)
	}

	if _, err := uc.Decide(ctx, x.ID, "admin-1", false, "请补充资料"); err != nil {
		t.Fatalf("reject before patch: %v", err)
	}
	patched, err := uc.Patch(ctx, p, x.ID, map[string]string{"icon_url": "https://cdn.example.com/icon.svg"})
	if err != nil || patched.IconURL != "https://cdn.example.com/icon.svg" {
		t.Fatalf("patch icon = %q / %v", patched.IconURL, err)
	}
	patched, err = uc.Patch(ctx, p, x.ID, map[string]string{"icon_url": ""})
	if err != nil || patched.IconURL != "" {
		t.Fatalf("clear icon = %q / %v", patched.IconURL, err)
	}

	for _, iconURL := range []string{
		"javascript:alert(1)",
		"/favicon.ico",
		"https://example.com/" + repeatRune('a', 500),
	} {
		bad := validInput()
		bad.IconURL = iconURL
		if _, _, err := uc.Create(ctx, p, bad); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("icon_url %q err = %v, want ErrInvalidInput", iconURL, err)
		}
	}
}

func TestBlogTagsCreatePatchAndDecideOverride(t *testing.T) {
	ctx := context.Background()
	p := principal("user-1", model.RoleBlogger)
	st := newFakeSubStore()
	uc, _ := newUC(st, &fakeChecker{res: passedResult()}, &fakeNotifier{})

	in := validInput()
	in.BlogTags = "技术随笔, Go, 前端、Go"
	x, _, err := uc.Create(ctx, p, in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if x.BlogTags != "技术随笔,Go,前端" {
		t.Fatalf("博客标签未规范化落值: %q", x.BlogTags)
	}

	// 管理员审核时覆盖标签：写回 submission 后再走 Approve 单事务。
	newTags := "生活记录,摄影,旅行"
	if _, err := uc.DecideWithClassification(ctx, x.ID, "admin-1", true, "",
		&Classification{BlogTags: &newTags}); err != nil {
		t.Fatalf("decide with classification: %v", err)
	}
	if st.items[x.ID].BlogTags != "生活记录,摄影,旅行" {
		t.Fatalf("审核覆盖未生效: %+v", st.items[x.ID])
	}
	if st.approved != 1 {
		t.Fatalf("approve 调用次数 = %d, want 1", st.approved)
	}

	// PATCH 可修改与清空标签（草稿 / 被拒状态）；文章 tag 字段依旧不存在。
	draft := &Submission{
		ID: "draft-1", UserID: "user-1", BlogName: "草稿", SiteURL: "https://example.com",
		FeedURL: "https://example.com/feed.xml", Status: StatusDraft,
		BlogTags: "旧标签", CreatedAt: 1,
	}
	st.items[draft.ID] = draft
	patched, err := uc.Patch(ctx, p, draft.ID, map[string]string{"blog_tags": "新标签,另一个"})
	if err != nil || patched.BlogTags != "新标签,另一个" {
		t.Fatalf("patch 后标签 = %q / %v", patched.BlogTags, err)
	}
	patched, err = uc.Patch(ctx, p, draft.ID, map[string]string{"blog_tags": ""})
	if err != nil || patched.BlogTags != "" {
		t.Fatalf("清空标签 = %q / %v", patched.BlogTags, err)
	}
	if _, err := uc.Patch(ctx, p, draft.ID, map[string]string{"tags": "不该存在"}); err != nil {
		t.Fatalf("未知键应被忽略: %v", err)
	}
}
