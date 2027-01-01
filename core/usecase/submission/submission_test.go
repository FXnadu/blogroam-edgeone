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
	if !ok || (x.Status != StatusPendingReview && x.Status != StatusPendingOwnership) {
		return false, nil
	}
	x.Status = StatusRejected
	x.RejectReason = reason
	return true, nil
}
func (s *fakeSubStore) SetChallenge(_ context.Context, id, method, challenge string) (bool, error) {
	x, ok := s.items[id]
	if !ok || x.Status != StatusPendingOwnership {
		return false, nil
	}
	x.ChallengeMethod, x.Challenge, x.OwnershipVerifiedAt = method, challenge, 0
	return true, nil
}
func (s *fakeSubStore) MarkOwnershipVerified(_ context.Context, id string, now int64) (bool, error) {
	x, ok := s.items[id]
	if !ok || x.Status != StatusPendingOwnership {
		return false, nil
	}
	x.Status, x.OwnershipVerifiedAt = StatusPendingReview, now
	return true, nil
}

type fakeChecker struct {
	res port.FeedCheckResult
	err error
}

func (c *fakeChecker) Check(_ context.Context, _, _ string) (port.FeedCheckResult, error) {
	return c.res, c.err
}

// fakeVerifier 按「放置了哪些地址」判定命中，不发网络（F-06 §7）。
type fakeVerifier struct {
	hitOn map[string]bool // key: method + "|" + url
	errOn map[string]bool
	calls []string
}

func (v *fakeVerifier) VerifyOwnership(_ context.Context, siteURL, feedURL, method, challenge string) (bool, error) {
	target := feedURL
	if method == MethodMetaTag {
		target = siteURL
	}
	v.calls = append(v.calls, method+"|"+target)
	if v.errOn[method+"|"+target] {
		return false, errors.New("dns lookup failed")
	}
	// 命中条件：目标地址被标记，且 challenge 非空（模拟服务端真的抓到了那串码）。
	return challenge != "" && v.hitOn[method+"|"+target], nil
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
var _ ChallengeVerifier = (*fakeVerifier)(nil)
var _ NoticeWriter = (*fakeNotifier)(nil)

func newFakeVerifier() *fakeVerifier {
	return &fakeVerifier{hitOn: map[string]bool{}, errOn: map[string]bool{}}
}

// newUC 用「什么都不命中」的验证器装配，供只关心自动检查与表单的用例使用。
func newUC(st *fakeSubStore, ck *fakeChecker, nt *fakeNotifier) (*UseCase, func() string) {
	uc, _, id := newUCFull(st, ck, nt, newFakeVerifier())
	return uc, id
}

func newUCFull(st *fakeSubStore, ck *fakeChecker, nt *fakeNotifier, vv *fakeVerifier) (*UseCase, *fakeVerifier, func() string) {
	seq := 0
	newID := func() string { seq++; return fmt.Sprintf("sub-%d", seq) }
	return New(st, ck, vv, nt, newID, fakeClock{time.Unix(1_700_000_000, 0)}), vv, newID
}

// advanceToQueue 走完「发起归属验证 → 放置验证码 → 服务端校验」，把申请推进到
// pending_review，供既有主路径用例复用（归属链路的专项断言见 TestOwnership*）。
func advanceToQueue(t *testing.T, ctx context.Context, uc *UseCase, st *fakeSubStore,
	vv *fakeVerifier, p model.Identity, id string,
) {
	t.Helper()
	if _, err := uc.IssueOwnership(ctx, p, id, MethodRSSChallenge); err != nil {
		t.Fatalf("issue ownership: %v", err)
	}
	feed := st.items[id].FeedURL
	vv.hitOn[MethodRSSChallenge+"|"+feed] = true
	if _, ok, err := uc.VerifyOwnership(ctx, p, id); err != nil || !ok {
		t.Fatalf("verify ownership: ok=%v err=%v", ok, err)
	}
}

func principal(id string, role string) model.Identity {
	return model.Identity{Email: id + "@example.com", IsAdmin: role == "admin"}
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
	p := principal("user-1", "blogger")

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

	// 三项全通过 → 待验证归属（F-06 v0.5：不再直接进人工队列）。
	ck.res = passedResult()
	s2, cr2, err := uc.Create(ctx, p, validInput())
	if err != nil {
		t.Fatalf("create(pass): %v", err)
	}
	if s2.Status != StatusPendingOwnership {
		t.Fatalf("status = %s, want pending_ownership", s2.Status)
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

// 审核决定：先验归属才可能入队；通过即 approved + 通知入队（channel=both / user
// 收件人）；拒绝必须填原因；重复决定幂等；被拒可重提。
func TestDecideApproveNotifyAndResubmit(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	ck := &fakeChecker{res: passedResult()}
	nt := &fakeNotifier{}
	uc, vv, _ := newUCFull(st, ck, nt, newFakeVerifier())
	p := principal("user-1", "blogger")

	x, _, err := uc.Create(ctx, p, validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if x.Status != StatusPendingOwnership {
		t.Fatalf("pre status = %s", x.Status)
	}

	// 未验归属就想通过 → E-06-13（管理员直取 ID 也拦得住）。
	if _, err := uc.Decide(ctx, x.ID, "admin-1", true, ""); !errors.Is(err, ErrOwnershipUnverified) {
		t.Fatalf("approve before ownership err = %v, want ErrOwnershipUnverified", err)
	}
	if st.approved != 0 {
		t.Fatal("被拦的通过不得写库")
	}
	// 拒绝不需要先验归属：垃圾申请应当可以直接拒掉。
	if _, err := uc.Decide(ctx, x.ID, "admin-1", false, ""); !errors.Is(err, ErrNeedReason) {
		t.Fatalf("reject without reason err = %v, want ErrNeedReason", err)
	}

	advanceToQueue(t, ctx, uc, st, vv, p, x.ID)
	if x.Status != StatusPendingReview {
		t.Fatalf("after ownership status = %s", x.Status)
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
		c.recipient != "email:user-1@example.com" || c.refID != x.ID {
		t.Fatalf("通知载荷 = %+v", c)
	}

	// 重复决定幂等（E-06-07）。
	if _, err := uc.Decide(ctx, x.ID, "admin-2", true, ""); !errors.Is(err, ErrAlreadyDecided) {
		t.Fatalf("second decide err = %v, want ErrAlreadyDecided", err)
	}
	if st.approved != 1 {
		t.Fatalf("approved = %d, 通过动作必须幂等", st.approved)
	}

	// 被拒 → 重提 → 回到待验证归属（旧凭证作废），重跑自动检查。
	x2, _, err := uc.Create(ctx, p, Input{
		BlogName: "B2", SiteURL: "https://b2.example.com", FeedURL: "https://b2.example.com/feed",
	})
	if err != nil {
		t.Fatalf("create x2: %v", err)
	}
	advanceToQueue(t, ctx, uc, st, vv, p, x2.ID)
	if _, err := uc.Decide(ctx, x2.ID, "admin-1", false, "内容不符"); err != nil {
		t.Fatalf("reject x2: %v", err)
	}
	got2, cr, err := uc.Resubmit(ctx, p, x2.ID)
	if err != nil {
		t.Fatalf("resubmit: %v", err)
	}
	if got2.Status != StatusPendingOwnership || !cr.Passed() {
		t.Fatalf("resubmit: status=%s check=%+v", got2.Status, cr)
	}
	if got2.RejectReason != "" || got2.Challenge != "" || got2.OwnershipVerifiedAt != 0 {
		t.Fatalf("重提应清空拒绝原因与归属验证结果: %+v", got2)
	}
}

// 越权编辑他人申请 → ErrForbidden。
func TestPatchForbidden(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	uc, _ := newUC(st, &fakeChecker{res: passedResult()}, &fakeNotifier{})
	x, _, err := uc.Create(ctx, principal("user-1", "blogger"), validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// pending_review 不可编辑，先用他人身份触发归属校验优先。
	if _, err := uc.Patch(ctx, principal("user-2", "blogger"), x.ID,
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
	p := principal("user-1", "blogger")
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
	p := principal("user-1", "blogger")
	st := newFakeSubStore()
	uc, vv, _ := newUCFull(st, &fakeChecker{res: passedResult()}, &fakeNotifier{}, newFakeVerifier())

	in := validInput()
	in.BlogTags = "技术随笔, Go, 前端、Go"
	x, _, err := uc.Create(ctx, p, in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if x.BlogTags != "技术随笔,Go,前端" {
		t.Fatalf("博客标签未规范化落值: %q", x.BlogTags)
	}
	// 通过必须先过归属验证（E-06-13），否则管理员越过 S-06-5 就能收录。
	advanceToQueue(t, ctx, uc, st, vv, p, x.ID)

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
		ID: "draft-1", OwnerEmail: "user-1@example.com", BlogName: "草稿", SiteURL: "https://example.com",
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

// ---- F-06 v0.5 归属验证 ----

// 站点与 Feed 必须同主域名：跨域拒绝，同域 / 子域放行（E-06-12）。
func TestOwnershipRequiresSameDomain(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	ck := &fakeChecker{res: passedResult()}
	uc, _ := newUC(st, ck, &fakeNotifier{})
	p := principal("user-1", "blogger")

	cases := []struct {
		name          string
		site, feed    string
		wantDomainErr bool
	}{
		{"同域", "https://example.com", "https://example.com/feed.xml", false},
		{"feed 是站点的子域", "https://example.com", "https://blog.example.com/feed", false},
		{"站点是 feed 的子域", "https://blog.example.com", "https://example.com/feed", false},
		{"点边界防后缀伪装", "https://example.com", "https://notexample.com/feed", true},
		{"完全不同域", "https://example.com", "https://someone-else.org/rss", true},
		{"知名站名挂自己 feed", "https://example.com", "https://evil.com/feed.xml", true},
	}
	for _, c := range cases {
		ck.res.NormalizedFeed = c.feed
		_, _, err := uc.Create(ctx, p, Input{BlogName: c.name, SiteURL: c.site, FeedURL: c.feed})
		if c.wantDomainErr {
			if !errors.Is(err, ErrDomainMismatch) {
				t.Fatalf("%s: err = %v, want ErrDomainMismatch", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	if len(st.items) != 3 {
		t.Fatalf("跨域申请不得写表，实际 %d 条", len(st.items))
	}
}

// 发起 → 放置 → 校验：同方式幂等、换方式轮换、未命中保持待验证、命中入队。
func TestOwnershipIssueAndVerify(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	ck := &fakeChecker{res: passedResult()}
	uc, vv, _ := newUCFull(st, ck, &fakeNotifier{}, newFakeVerifier())
	p := principal("user-1", "blogger")

	x, _, err := uc.Create(ctx, p, validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// 还没发起就来校验 → 状态非法。
	if _, _, err := uc.VerifyOwnership(ctx, p, x.ID); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("verify before issue err = %v, want ErrInvalidState", err)
	}
	issued, err := uc.IssueOwnership(ctx, p, x.ID, MethodRSSChallenge)
	if err != nil || issued.Challenge == "" {
		t.Fatalf("issue: %+v %v", issued, err)
	}
	first := issued.Challenge
	// 同方式重复发起：幂等，不换码。
	again, err := uc.IssueOwnership(ctx, p, x.ID, MethodRSSChallenge)
	if err != nil || again.Challenge != first {
		t.Fatalf("同方式应复用凭证: %q vs %q (%v)", again.Challenge, first, err)
	}
	// 换方式：轮换。
	switched, err := uc.IssueOwnership(ctx, p, x.ID, MethodMetaTag)
	if err != nil || switched.Challenge == "" || switched.Challenge == first ||
		switched.ChallengeMethod != MethodMetaTag {
		t.Fatalf("换方式应轮换凭证: %+v %v", switched, err)
	}
	// 未放置 → 校验不命中，状态不变、不入队、可重试。
	if _, ok, err := uc.VerifyOwnership(ctx, p, x.ID); err != nil || ok {
		t.Fatalf("未放置时 ok=%v err=%v, want false/nil", ok, err)
	}
	if x.Status != StatusPendingOwnership || x.OwnershipVerifiedAt != 0 {
		t.Fatalf("未命中不得改状态: %s / %d", x.Status, x.OwnershipVerifiedAt)
	}
	// 放到站点首页 → meta_tag 命中 → 入人工队列。
	vv.hitOn[MethodMetaTag+"|"+x.SiteURL] = true
	if _, ok, err := uc.VerifyOwnership(ctx, p, x.ID); err != nil || !ok {
		t.Fatalf("放置后校验 ok=%v err=%v", ok, err)
	}
	if x.Status != StatusPendingReview || x.OwnershipVerifiedAt == 0 {
		t.Fatalf("命中后应入队: %s / %d", x.Status, x.OwnershipVerifiedAt)
	}
	// 入队后不能再发起验证。
	if _, err := uc.IssueOwnership(ctx, p, x.ID, MethodRSSChallenge); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("入队后发起验证 err = %v, want ErrInvalidState", err)
	}
	// 非法方式 → ErrInvalidMethod。
	if _, err := uc.IssueOwnership(ctx, p, "sub-1", "dns_txt"); !errors.Is(err, ErrInvalidMethod) {
		t.Fatalf("非法方式 err = %v, want ErrInvalidMethod", err)
	}
}

// 抓取失败（DNS / 超时 / SSRF）不判命中、不改状态，且与「未命中」区分（E-06-14）。
func TestOwnershipFetchFailureKeepsPending(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	ck := &fakeChecker{res: passedResult()}
	vv := newFakeVerifier()
	uc, _, _ := newUCFull(st, ck, &fakeNotifier{}, vv)
	p := principal("user-1", "blogger")

	x, _, err := uc.Create(ctx, p, validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := uc.IssueOwnership(ctx, p, x.ID, MethodRSSChallenge); err != nil {
		t.Fatalf("issue: %v", err)
	}
	vv.errOn[MethodRSSChallenge+"|"+x.FeedURL] = true
	if _, _, err := uc.VerifyOwnership(ctx, p, x.ID); !errors.Is(err, ErrOwnershipFetchFailed) {
		t.Fatalf("抓取失败 err = %v, want ErrOwnershipFetchFailed", err)
	}
	if x.Status != StatusPendingOwnership || x.OwnershipVerifiedAt != 0 {
		t.Fatalf("抓取失败不得推进状态: %s / %d", x.Status, x.OwnershipVerifiedAt)
	}
}

// 待验证归属期间改了站点 / Feed：旧凭证与验证结果一并作废，必须重新验证。
func TestOwnershipInvalidatedByURLEdit(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	ck := &fakeChecker{res: passedResult()}
	uc, vv, _ := newUCFull(st, ck, &fakeNotifier{}, newFakeVerifier())
	p := principal("user-1", "blogger")

	x, _, err := uc.Create(ctx, p, validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := uc.IssueOwnership(ctx, p, x.ID, MethodRSSChallenge); err != nil {
		t.Fatalf("issue: %v", err)
	}
	// fake store 与用例共用同一结构体指针，PATCH 会就地改写 x.FeedURL，
	// 所以「旧 feed」必须在改之前取下来，否则这条断言等于在自测新 feed。
	oldFeed := x.FeedURL
	got, err := uc.Patch(ctx, p, x.ID, map[string]string{
		"site_url": "https://example.com", "feed_url": "https://example.com/atom.xml",
	})
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	if got.Challenge != "" || got.ChallengeMethod != "" {
		t.Fatalf("改 feed 后凭证应作废: %+v", got)
	}
	// 只改博客名不影响已放置的凭证。
	if _, err := uc.IssueOwnership(ctx, p, x.ID, MethodRSSChallenge); err != nil {
		t.Fatalf("re-issue: %v", err)
	}
	keep := got.Challenge
	if _, err := uc.Patch(ctx, p, x.ID, map[string]string{"blog_name": "改名了"}); err != nil {
		t.Fatalf("patch name: %v", err)
	}
	if got.Challenge != keep || got.Challenge == "" {
		t.Fatalf("无关字段不应换码: %q vs %q", got.Challenge, keep)
	}
	// 旧 feed 上的验证码不再被采信，需按新 feed 重新命中。
	vv.hitOn[MethodRSSChallenge+"|"+oldFeed] = true
	if _, ok, err := uc.VerifyOwnership(ctx, p, x.ID); err != nil || ok {
		t.Fatalf("旧 feed 命中不应放行进队: ok=%v err=%v", ok, err)
	}
	vv.hitOn[MethodRSSChallenge+"|"+got.FeedURL] = true
	if _, ok, err := uc.VerifyOwnership(ctx, p, x.ID); err != nil || !ok {
		t.Fatalf("新 feed 命中应入队: ok=%v err=%v", ok, err)
	}
}

// 归属验证只能本人操作。
func TestOwnershipForbiddenForOtherUser(t *testing.T) {
	ctx := context.Background()
	st := newFakeSubStore()
	ck := &fakeChecker{res: passedResult()}
	uc, _ := newUC(st, ck, &fakeNotifier{})
	x, _, err := uc.Create(ctx, principal("user-1", "blogger"), validInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	other := principal("user-2", "blogger")
	if _, err := uc.IssueOwnership(ctx, other, x.ID, MethodRSSChallenge); !errors.Is(err, ErrForbidden) {
		t.Fatalf("issue err = %v, want ErrForbidden", err)
	}
	if _, _, err := uc.VerifyOwnership(ctx, other, x.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("verify err = %v, want ErrForbidden", err)
	}
}
