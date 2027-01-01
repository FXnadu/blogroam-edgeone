// Package submission 承载入驻与审核流：同步自动检查 → 归属验证 → 人工队列 →
// 通过即已认领（F-06 / T-4.1 / T-4.2）。
//
// 边界：本包只依赖 core/port、core/model 与标准库；
// 自动检查外呼、归属校验外呼、持久化、通知全部由注入的窄端口承担，核心不发网络请求。
// 「通过即已认领」由 Store.Approve 的**单事务**（blogs + claims + 状态）
// 保证，避免「收录了博客却没人能管」（F-06 §9 / X-02 §5）。
//
// 归属验证（F-06 v0.5）：自动检查只证明「站点活着、feed 能解析」，不证明申请人
// 拥有该域名，因此自动检查通过后先进 S-06-5 待验证归属，服务端按 challenge 抓取
// 命中才入人工队列；判定口径与 F-05 认领共用同一实现（组合根 verifyOwnershipAt）。
package submission

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"unicode"

	"blogroam/core/model"
	"blogroam/core/port"
)

// Status 是入驻状态机（F-06 §5 落库枚举）。
type Status string

const (
	StatusDraft Status = "draft"
	// StatusPendingOwnership 是「自动检查已通过、归属尚未验证」（F-06 S-06-5）。
	// 该态不进管理员队列，管理员只能看到已验归属的 pending_review。
	StatusPendingOwnership Status = "pending_ownership"
	StatusPendingReview    Status = "pending_review"
	StatusApproved         Status = "approved"
	StatusRejected         Status = "rejected"
)

// 归属验证方式（与 X-02 claims.method 同一枚举，F-06 §7）。
const (
	MethodRSSChallenge = "rss_challenge"
	MethodMetaTag      = "meta_tag"
)

// Submission 是 submissions 表的能力专属模型（结构 §4.1）。
// AutoCheckResult 存 CheckResult 的 JSON；**不存在 tags（文章 tag）字段**——
// 文章 tag 一律由 F-10 从 feed 抓取派生（需求 v0.3 / F-2.5）。
// BlogTags 是**博客自填标签**，与文章 tag 是两套数据（迁移 0016）。
type Submission struct {
	ID              string
	OwnerEmail      string
	BlogName        string
	SiteURL         string
	FeedURL         string // 规范化值（C-11 唯一键）
	IconURL         string // 用户填写的网站头像地址；空 = 抓取时自动发现
	AuthorName      string
	Description     string
	Contact         string
	BlogTags        string // 自填博客标签，规范化后的逗号分隔纯文本
	Status          Status
	AutoCheckResult string // JSON
	RejectReason    string
	ReviewedBy      string
	ReviewedAt      int64
	CreatedAt       int64
	// ---- F-06 v0.5 归属验证（迁移 0018 / X-02 C-19）----
	// ChallengeMethod / Challenge 由申请人发起时签发；Challenge 明文、一次性、
	// 仅本人可见（X-04 S-02 例外扩到 submissions）。OwnershipVerifiedAt > 0 是
	// Approve 的前置条件（E-06-13）。
	ChallengeMethod     string
	Challenge           string
	OwnershipVerifiedAt int64
}

// Classification 是管理员审核时可覆盖的分类值（F-06 §6 / F-08 §6）。
// 指针语义：nil = 不修改；非 nil（含空串）= 覆盖 / 清空。
type Classification struct {
	BlogTags *string
}

// CheckResult 是自动检查三项结果对外/入库的 DTO（F-06 F-5.2）。
// 与 port.FeedCheckResult 对应，但自带 snake_case JSON 标签，供「当场提示」
// 与 auto_check_result 列复用（避免把 Go 字段名直接暴露给前端）。
type CheckResult struct {
	SiteReachable bool   `json:"site_reachable"`
	FeedParseable bool   `json:"feed_parseable"`
	ArticleCount  int    `json:"article_count"`
	Reason        string `json:"reason,omitempty"`
}

// Passed 报告三项是否全通过；口径单源于 port.FeedCheckResult.Passed
// （同字段构造后委托），本方法只做 DTO 适配。
func (c CheckResult) Passed() bool {
	return port.FeedCheckResult{
		SiteReachable: c.SiteReachable, FeedParseable: c.FeedParseable, ArticleCount: c.ArticleCount,
	}.Passed()
}

func fromPort(r port.FeedCheckResult) CheckResult {
	return CheckResult{
		SiteReachable: r.SiteReachable,
		FeedParseable: r.FeedParseable,
		ArticleCount:  r.ArticleCount,
		Reason:        r.Reason,
	}
}

// Input 是提交 / 编辑表单字段。
// **没有 tags（文章 tag）**：文章 tag 只由 feed 抓取派生，出现即拒绝（X-01 §2）；
// BlogTags 是博主自填的**博客标签**，二者不得混用。
type Input struct {
	BlogName    string
	SiteURL     string
	FeedURL     string
	IconURL     string
	AuthorName  string
	Description string
	Contact     string
	BlogTags    string
}

// ---- 领域错误（由入口层映射为 E-06xx 与 HTTP 状态）----

var (
	ErrInvalidInput   = errors.New("submission: 必填缺失或字段非法")       // E-06-01
	ErrFeedCheck      = errors.New("submission: 自动检查无法完成")        // E-06-02/03/09
	ErrForbidden      = errors.New("submission: 无权操作该申请")         // E-06-04
	ErrDuplicateFeed  = errors.New("submission: 该 Feed 已在审核或已收录") // E-06-05
	ErrInvalidState   = errors.New("submission: 当前状态不可修改")        // E-06-06
	ErrNeedReason     = errors.New("submission: 拒绝必须填写原因")        // E-06-07
	ErrAlreadyDecided = errors.New("submission: 该申请已处理")          // E-06-07
	ErrNotFound       = errors.New("submission: 申请不存在")           // E-06-07
	// ErrDomainMismatch 是站点与 Feed 不同主域名（F-06 §6 / E-06-12）：
	// 归属验证只认一个域，否则「挂知名站名、指向自己 feed」可绕过验证。
	ErrDomainMismatch = errors.New("submission: 站点与 Feed 地址不属于同一域名")
	// ErrOwnershipUnverified 是未通过归属验证就审核通过（E-06-13）。
	ErrOwnershipUnverified = errors.New("submission: 该申请尚未完成归属验证")
	// ErrOwnershipFetchFailed 是归属校验外呼失败（DNS / 超时 / SSRF 白名单），
	// 与「未命中」区分：不命中保持待验证，失败也保持待验证但告知可重试（E-06-14）。
	ErrOwnershipFetchFailed = errors.New("submission: 归属校验抓取失败")
	// ErrInvalidMethod 是归属验证方式不在枚举内（E-06-01）。
	ErrInvalidMethod = errors.New("submission: 不支持的归属验证方式")
)

// ---- 依赖端口 ----

// FeedChecker 是入驻自动检查端口（F-06 F-5.2 / T-4.1）。生产实现复用
// 组合根唯一 rss.Client（站点可达 / feed 可解析 / 至少 1 篇），单测注入
// fake，不发网络。
type FeedChecker interface {
	Check(ctx context.Context, siteURL, feedURL string) (port.FeedCheckResult, error)
}

// ChallengeVerifier 是归属验证的服务端抓取判定（F-06 §7 / 与 F-05 §6 同口径）。
// 与认领侧的唯一差别：入驻时博客还没收录、没有 source 行可解析，只能按申请里
// 的 site_url / feed_url 直接判定。实现由组合根与 claim 共用同一个 rss.Client。
type ChallengeVerifier interface {
	VerifyOwnership(ctx context.Context, siteURL, feedURL, method, challenge string) (bool, error)
}

// Store 是入驻持久化的窄视图（adapter/outbound/sqlite 结构性满足）。
type Store interface {
	Create(ctx context.Context, s *Submission) error
	Get(ctx context.Context, id string) (*Submission, bool, error)
	// Save 全字段 upsert（PATCH / 重提等非关键路径；关键状态迁移用条件更新）。
	Save(ctx context.Context, s *Submission) error
	ListMine(ctx context.Context, ownerEmail, cursor string, limit int) ([]*Submission, error)
	ListQueue(ctx context.Context, cursor string, limit int) ([]*Submission, error)
	// FeedTaken 命中 C-11（submissions 待审）+ C-05（blogs 已收录）读侧。
	// excludeID 用于「重提」时排除自身。
	FeedTaken(ctx context.Context, feedURL, excludeID string) (bool, error)
	// Approve 单事务：条件更新状态 → 写 blogs → 写 claims(claimed) → 提交。
	// false 表示已被决定 / 不存在（幂等，E-06-07）。
	Approve(ctx context.Context, s *Submission, reviewer string, now int64) (bool, error)
	// SetRejected 条件更新 pending_ownership / pending_review → rejected（幂等）。
	SetRejected(ctx context.Context, id, reason, reviewer string, now int64) (bool, error)
	// SetChallenge 条件更新归属凭证（仅 pending_ownership 可写，false = 状态已变）。
	SetChallenge(ctx context.Context, id, method, challenge string) (bool, error)
	// MarkOwnershipVerified 条件更新 pending_ownership → pending_review 并记验证
	// 时间（false = 已被并发验证 / 状态已变，幂等）。
	MarkOwnershipVerified(ctx context.Context, id string, now int64) (bool, error)
}

// NoticeWriter 只写入队（notify.UseCase 结构性满足）；失败只记日志、不拖垮业务。
type NoticeWriter interface {
	Notify(ctx context.Context, kind model.OutboxKind, refID, recipient, payload string, channel model.OutboxChannel) error
}

// UseCase 是入驻用例（组合根装配）。
type UseCase struct {
	store    Store
	checker  FeedChecker
	verifier ChallengeVerifier
	notices  NoticeWriter
	newID    func() string
	clock    port.Clock
}

// New 构造；checker / verifier / notices / newID 为 nil 时按能力降级（单测友好）。
func New(store Store, checker FeedChecker, verifier ChallengeVerifier, notices NoticeWriter, newID func() string, clock port.Clock) *UseCase {
	if newID == nil {
		newID = func() string { return "sub-" + randomHex(12) }
	}
	return &UseCase{store: store, checker: checker, verifier: verifier, notices: notices, newID: newID, clock: clock}
}

// Create 提交入驻（F-06 §5 / §6）：字段校验 → 同步自动检查 → 落草稿，
// 三项全通过才进 S-06-5 待验证归属（**不再直接进人工队列**）；
// 检查失败保持 S-06-1 草稿可编辑。
// 返回 CheckResult 供「当场提示具体原因」（B-06-01 / E-06-02）。
func (uc *UseCase) Create(ctx context.Context, p model.Identity, in Input) (*Submission, *CheckResult, error) {
	if err := validate(in); err != nil {
		return nil, nil, err
	}
	res, err := uc.autoCheck(ctx, in.SiteURL, in.FeedURL)
	if err != nil {
		return nil, nil, err
	}
	feedURL := normalizedFeed(res, in.FeedURL)
	taken, err := uc.store.FeedTaken(ctx, feedURL, "")
	if err != nil {
		return nil, nil, err
	}
	if taken {
		return nil, nil, ErrDuplicateFeed
	}
	cr := fromPort(res)
	now := uc.clock.Now().Unix()
	// validate 已通过，此处 normalize 不会失败；仍保留错误分支防止未来放宽校验。
	blogTags, err := NormalizeBlogTags(in.BlogTags)
	if err != nil {
		return nil, nil, ErrInvalidInput
	}
	s := &Submission{
		ID: uc.newID(), OwnerEmail: p.Email,
		BlogName: strings.TrimSpace(in.BlogName), SiteURL: strings.TrimSpace(in.SiteURL),
		FeedURL: feedURL, IconURL: strings.TrimSpace(in.IconURL), AuthorName: strings.TrimSpace(in.AuthorName),
		Description: strings.TrimSpace(in.Description), Contact: strings.TrimSpace(in.Contact),
		BlogTags: blogTags,
		Status:   StatusDraft, AutoCheckResult: mustJSON(cr), CreatedAt: now,
	}
	if cr.Passed() {
		s.Status = StatusPendingOwnership
	}
	if err := uc.store.Create(ctx, s); err != nil {
		return nil, nil, err
	}
	return s, &cr, nil
}

// Patch 编辑草稿 / 待验证归属 / 被拒申请（F-06 §6 / E-06-04 / E-06-06）。
// fields 只含允许的表单键（**不含文章 tag**，但含博客自填分类）；
// 不含 feed_url 时复用原值。改动 site_url / feed_url 会使归属验证作废。
func (uc *UseCase) Patch(ctx context.Context, p model.Identity, id string, fields map[string]string) (*Submission, error) {
	s, err := uc.ownedEditable(ctx, p, id)
	if err != nil {
		return nil, err
	}
	in := Input{
		BlogName: s.BlogName, SiteURL: s.SiteURL, FeedURL: s.FeedURL, IconURL: s.IconURL,
		AuthorName: s.AuthorName, Description: s.Description, Contact: s.Contact,
		BlogTags: s.BlogTags,
	}
	for k, v := range fields {
		switch k {
		case "blog_name":
			in.BlogName = v
		case "site_url":
			in.SiteURL = v
		case "feed_url":
			in.FeedURL = v
		case "icon_url":
			in.IconURL = v
		case "author_name":
			in.AuthorName = v
		case "description":
			in.Description = v
		case "contact":
			in.Contact = v
		case "blog_tags":
			in.BlogTags = v
		}
	}
	if err := validate(in); err != nil {
		return nil, err
	}
	blogTags, err := NormalizeBlogTags(in.BlogTags)
	if err != nil {
		return nil, ErrInvalidInput
	}
	prevSite, prevFeed := s.SiteURL, s.FeedURL
	s.BlogName = strings.TrimSpace(in.BlogName)
	s.SiteURL = strings.TrimSpace(in.SiteURL)
	s.FeedURL = strings.TrimSpace(in.FeedURL)
	s.IconURL = strings.TrimSpace(in.IconURL)
	s.AuthorName = strings.TrimSpace(in.AuthorName)
	s.Description = strings.TrimSpace(in.Description)
	s.Contact = strings.TrimSpace(in.Contact)
	s.BlogTags = blogTags
	// 改过站点 / Feed 就等于换了待证对象：凭证与既有验证结果一并作废，
	// 否则「在 A 域验过、再 PATCH 成 B 域」可以白拿 verified 状态（E-06-13 的旁路）。
	if s.SiteURL != prevSite || s.FeedURL != prevFeed {
		s.ChallengeMethod, s.Challenge, s.OwnershipVerifiedAt = "", "", 0
	}
	if err := uc.store.Save(ctx, s); err != nil {
		return nil, err
	}
	return s, nil
}

// Resubmit 修改后重提（F-06 §6 / E-06-06）：重跑自动检查 → 通过回到 S-06-5
// 待验证归属。重提一律作废既有凭证，归属必须按当前的 site / feed 重新验一次。
func (uc *UseCase) Resubmit(ctx context.Context, p model.Identity, id string) (*Submission, *CheckResult, error) {
	s, err := uc.ownedEditable(ctx, p, id)
	if err != nil {
		return nil, nil, err
	}
	res, err := uc.autoCheck(ctx, s.SiteURL, s.FeedURL)
	if err != nil {
		return nil, nil, err
	}
	feedURL := normalizedFeed(res, s.FeedURL)
	taken, err := uc.store.FeedTaken(ctx, feedURL, s.ID)
	if err != nil {
		return nil, nil, err
	}
	if taken {
		return nil, nil, ErrDuplicateFeed
	}
	cr := fromPort(res)
	s.FeedURL = feedURL
	s.AutoCheckResult = mustJSON(cr)
	s.RejectReason = ""
	s.ChallengeMethod, s.Challenge, s.OwnershipVerifiedAt = "", "", 0
	s.Status = StatusDraft
	if cr.Passed() {
		s.Status = StatusPendingOwnership
	}
	if err := uc.store.Save(ctx, s); err != nil {
		return nil, nil, err
	}
	return s, &cr, nil
}

// ListMine 我的申请（F-06 §6）。
func (uc *UseCase) ListMine(ctx context.Context, p model.Identity, cursor string, limit int) ([]*Submission, error) {
	return uc.store.ListMine(ctx, p.Email, cursor, limit)
}

// ListQueue 人工审核队列（管理端 GET /admin/queues?type=submission）。
func (uc *UseCase) ListQueue(ctx context.Context, cursor string, limit int) ([]*Submission, error) {
	return uc.store.ListQueue(ctx, cursor, limit)
}

// Get 查看申请（本人 / 管理员），供 GET /submissions/{id} 使用。
func (uc *UseCase) Get(ctx context.Context, p model.Identity, id string) (*Submission, error) {
	s, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	if s.OwnerEmail != p.Email && !p.IsAdmin {
		return nil, ErrForbidden
	}
	return s, nil
}

// Decide 管理员审核决定（F-06 §6 / F-08 §6）。不覆盖分类时走此简版，
// 保持既有调用方与单测签名不变。
func (uc *UseCase) Decide(ctx context.Context, id, reviewer string, approve bool, reason string) (*Submission, error) {
	return uc.DecideWithClassification(ctx, id, reviewer, approve, reason, nil)
}

// DecideWithClassification 支持管理员在审核时修正博客自填分类（F-08 §6）：
// 拒绝必须填原因；通过由单事务写 blogs + claims(claimed)，重复决定幂等返回
// ErrAlreadyDecided。分类覆盖先写回 submissions 再走状态机，确保 Approve
// 单事务写入 blogs 时用的是管理员确认后的值（F-06 §9 / X-02 §5）。
func (uc *UseCase) DecideWithClassification(ctx context.Context, id, reviewer string, approve bool, reason string, c *Classification) (*Submission, error) {
	s, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	// 只允许作用于「待验证归属 / 待审」：approved / rejected / draft 一律按已处理返回。
	if s.Status != StatusPendingOwnership && s.Status != StatusPendingReview {
		return nil, ErrAlreadyDecided
	}
	// 归属未验证的申请进不了人工队列（ListQueue 只取 pending_review），这里再兜
	// 一道：管理员直接命中 ID 也不能跳过验证收录别人的博客（E-06-13）。
	if approve && s.OwnershipVerifiedAt == 0 {
		return nil, ErrOwnershipUnverified
	}
	// 通过只认待审：pending_ownership 还没验完归属，不能通过。
	// 拒绝对 pending_ownership 同样有效——垃圾申请没必要等申请人先放验证码。
	if approve && s.Status != StatusPendingReview {
		return nil, ErrAlreadyDecided
	}
	if !approve && reason == "" {
		return nil, ErrNeedReason
	}
	if c != nil && c.BlogTags != nil {
		ntags, err := NormalizeBlogTags(*c.BlogTags)
		if err != nil {
			return nil, ErrInvalidInput
		}
		s.BlogTags = ntags
		if err := uc.store.Save(ctx, s); err != nil {
			return nil, err
		}
	}
	now := uc.clock.Now().Unix()
	if approve {
		ok, err := uc.store.Approve(ctx, s, reviewer, now)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrAlreadyDecided
		}
		s.Status = StatusApproved
	} else {
		ok, err := uc.store.SetRejected(ctx, id, reason, reviewer, now)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrAlreadyDecided
		}
		s.Status = StatusRejected
		s.RejectReason = reason
	}
	s.ReviewedBy, s.ReviewedAt = reviewer, now
	uc.notify(ctx, s, approve, reason)
	return s, nil
}

// ---- 内部 ----

func (uc *UseCase) ownedEditable(ctx context.Context, p model.Identity, id string) (*Submission, error) {
	s, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	if s.OwnerEmail != p.Email {
		return nil, ErrForbidden
	}
	if s.Status != StatusDraft && s.Status != StatusPendingOwnership && s.Status != StatusRejected {
		return nil, ErrInvalidState
	}
	return s, nil
}

// IssueOwnership 发起归属验证（F-06 §7 / S-06-5 内动作）：为申请签发一次性
// challenge，交给申请人放到自己的站点上。
//   - 同方式重复发起返回既有凭证（幂等，前端刷新不换码）；
//   - 换方式发起则轮换凭证（旧码立即失效，避免两种方式各留一个活口）。
//
// 只有 pending_ownership 可发起；已入队 / 已决定的申请一律 E-06-06。
func (uc *UseCase) IssueOwnership(ctx context.Context, p model.Identity, id, method string) (*Submission, error) {
	if method != MethodRSSChallenge && method != MethodMetaTag {
		return nil, ErrInvalidMethod
	}
	s, err := uc.ownedViewable(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if s.Status != StatusPendingOwnership {
		return nil, ErrInvalidState
	}
	if s.Challenge != "" && s.ChallengeMethod == method {
		return s, nil
	}
	token := model.NewChallengeToken()
	changed, err := uc.store.SetChallenge(ctx, s.ID, method, token)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, ErrInvalidState // 并发：状态已被其它动作推进
	}
	s.ChallengeMethod, s.Challenge = method, token
	slog.InfoContext(ctx, "submission_ownership_challenged", "feature", "F-06",
		"submission_id", s.ID, "method", method)
	return s, nil
}

// VerifyOwnership 是服务端抓取判定（F-06 §7）：现场按申请的 site_url / feed_url
// 抓取并比对 challenge，**请求不携带任何「已验证」声明**（与 F-05 同口径）。
// 命中才 pending_ownership → pending_review；未命中保持待验证、可反复重试。
// 第二个返回值是本次是否命中；抓取失败返回 ErrOwnershipFetchFailed（不判命中）。
func (uc *UseCase) VerifyOwnership(ctx context.Context, p model.Identity, id string) (*Submission, bool, error) {
	s, err := uc.ownedViewable(ctx, p, id)
	if err != nil {
		return nil, false, err
	}
	if s.Status != StatusPendingOwnership {
		return nil, false, ErrInvalidState
	}
	if s.Challenge == "" {
		return nil, false, ErrInvalidState // 还没发起验证就来校验
	}
	if uc.verifier == nil {
		return nil, false, ErrOwnershipFetchFailed
	}
	hit, err := uc.verifier.VerifyOwnership(ctx, s.SiteURL, s.FeedURL, s.ChallengeMethod, s.Challenge)
	if err != nil {
		slog.WarnContext(ctx, "submission_ownership_fetch_failed", "feature", "F-06",
			"submission_id", s.ID, "error", err.Error())
		return s, false, ErrOwnershipFetchFailed
	}
	if !hit {
		slog.InfoContext(ctx, "submission_ownership_miss", "feature", "F-06",
			"submission_id", s.ID, "method", s.ChallengeMethod)
		return s, false, nil
	}
	now := uc.clock.Now().Unix()
	changed, err := uc.store.MarkOwnershipVerified(ctx, s.ID, now)
	if err != nil {
		return nil, false, err
	}
	if !changed {
		return nil, false, ErrInvalidState // 并发：已被另一次校验推进过
	}
	s.Status, s.OwnershipVerifiedAt = StatusPendingReview, now
	slog.InfoContext(ctx, "submission_ownership_verified", "feature", "F-06",
		"submission_id", s.ID, "method", s.ChallengeMethod)
	return s, true, nil
}

// ownedViewable 取申请并校验可见性（本人 / 管理员），供归属验证两个动作复用。
func (uc *UseCase) ownedViewable(ctx context.Context, p model.Identity, id string) (*Submission, error) {
	s, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	if s.OwnerEmail != p.Email && !p.IsAdmin {
		return nil, ErrForbidden
	}
	return s, nil
}

// autoCheck 同步跑三项检查；checker 缺失时按「不可完成」降级（单测友好）。
func (uc *UseCase) autoCheck(ctx context.Context, siteURL, feedURL string) (port.FeedCheckResult, error) {
	if uc.checker == nil {
		return port.FeedCheckResult{}, ErrFeedCheck
	}
	res, err := uc.checker.Check(ctx, siteURL, feedURL)
	if err != nil {
		return port.FeedCheckResult{}, ErrFeedCheck
	}
	return res, nil
}

// normalizedFeed 取检查器给出的规范化 feed URL，缺省回落原值。
func normalizedFeed(r port.FeedCheckResult, fallback string) string {
	if strings.TrimSpace(r.NormalizedFeed) != "" {
		return r.NormalizedFeed
	}
	return strings.TrimSpace(fallback)
}

// 博客自填标签的长度 / 个数上限（X-01 §2；自由文本，不做同义归一）。
const (
	MaxBlogTagRunes = 40
	MaxBlogTags     = 6
)

// BlogTagsOf 把规范化后的逗号分隔串还原为标签数组（供 API 投影使用）。
func BlogTagsOf(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	return strings.Split(raw, ",")
}

// NormalizeBlogTags 把自由输入规范成逗号分隔纯文本：
// 按半/全角逗号、顿号、分号与空白切分 → 去空 → 保序去重 → 个数与长度上限。
// 不做小写化、不做同义归一（与 F-2.5「原样、精确匹配」同精神）。
func NormalizeBlogTags(raw string) (string, error) {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '，', '、', ';', '；':
			return true
		}
		return unicode.IsSpace(r)
	})
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t == "" {
			continue
		}
		if len([]rune(t)) > MaxBlogTagRunes {
			return "", ErrInvalidInput
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
		if len(out) > MaxBlogTags {
			return "", ErrInvalidInput
		}
	}
	return strings.Join(out, ","), nil
}

func validate(in Input) error {
	if s := strings.TrimSpace(in.BlogName); s == "" || len([]rune(s)) > 100 {
		return ErrInvalidInput
	}
	if !validHTTPURL(in.SiteURL) || !validHTTPURL(in.FeedURL) {
		return ErrInvalidInput
	}
	// 归属验证只认一个域：站点与 Feed 必须同主域名，否则「挂知名站名、
	// feed 指向自己域名」的申请能在验证后把内容源换成别人的（E-06-12）。
	if !sameRegistrableDomain(in.SiteURL, in.FeedURL) {
		return ErrDomainMismatch
	}
	if iconURL := strings.TrimSpace(in.IconURL); iconURL != "" &&
		(len([]rune(iconURL)) > 500 || !validHTTPURL(iconURL)) {
		return ErrInvalidInput
	}
	if len([]rune(in.AuthorName)) > 100 || len([]rune(in.Description)) > 500 ||
		len([]rune(in.Contact)) > 200 {
		return ErrInvalidInput
	}
	if _, err := NormalizeBlogTags(in.BlogTags); err != nil {
		return err
	}
	return nil
}

// validHTTPURL 只做格式校验（绝对 http(s)）；SSRF 白名单由 FeedChecker
// 一侧的 rss.Client 负责（F-06 §6「不得单独实现一份」）。
func validHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// sameRegistrableDomain 判定两个 URL 是否同一主域名：主机名相同或互为子域。
// 按点边界比较，所以 example.com 与 notexample.com 判为不同域；无公共后缀表，
// 换取的是「零依赖 + 判定可预期」，跨域一律由申请人改成同域 feed 或走 F-05 认领。
func sameRegistrableDomain(a, b string) bool {
	ua, err := url.Parse(strings.TrimSpace(a))
	if err != nil {
		return false
	}
	ub, err := url.Parse(strings.TrimSpace(b))
	if err != nil {
		return false
	}
	h1, h2 := strings.ToLower(ua.Hostname()), strings.ToLower(ub.Hostname())
	if h1 == "" || h2 == "" {
		return false
	}
	return h1 == h2 || strings.HasSuffix(h1, "."+h2) || strings.HasSuffix(h2, "."+h1)
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// randomHex 仅用于默认 ID 生成（真实组合根注入 idgen）。
func randomHex(n int) string {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		panic("submission: crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b)[:n]
}

func (uc *UseCase) notify(ctx context.Context, s *Submission, approve bool, reason string) {
	if uc.notices == nil {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"submission_id": s.ID, "blog_name": s.BlogName,
		"status": string(s.Status), "approve": approve, "reason": reason,
	})
	if err := uc.notices.Notify(ctx, model.OutboxKindSubmissionResult, s.ID,
		model.EmailRecipient(s.OwnerEmail), string(payload), model.OutboxChannelBoth); err != nil {
		slog.WarnContext(ctx, "submission_notice_enqueue_failed", "feature", "F-11",
			"submission_id", s.ID, "error", err.Error())
	}
}
