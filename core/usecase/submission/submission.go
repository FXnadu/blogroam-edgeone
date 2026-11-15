// Package submission 承载入驻与审核流：同步自动检查 → 人工队列 → 通过即已认领
// （F-06 / T-4.1 / T-4.2）。
//
// 边界：本包只依赖 core/port、core/model 与标准库；
// 自动检查外呼、持久化、通知全部由注入的窄端口承担，核心不发网络请求。
// 「通过即已认领」由 Store.Approve 的**单事务**（blogs + claims + 状态）
// 保证，避免「收录了博客却没人能管」（F-06 §9 / X-02 §5）。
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
	StatusDraft         Status = "draft"
	StatusPendingReview Status = "pending_review"
	StatusApproved      Status = "approved"
	StatusRejected      Status = "rejected"
)

// Submission 是 submissions 表的能力专属模型（结构 §4.1）。
// AutoCheckResult 存 CheckResult 的 JSON；**不存在 tags（文章 tag）字段**——
// 文章 tag 一律由 F-10 从 feed 抓取派生（需求 v0.3 / F-2.5）。
// BlogType / BlogTags 是**博客自填分类**，与文章 tag 是两套数据（迁移 0010）。
type Submission struct {
	ID              string
	UserID          string
	BlogName        string
	SiteURL         string
	FeedURL         string // 规范化值（C-11 唯一键）
	AuthorName      string
	Description     string
	Contact         string
	BlogType        string // 自填博客类型（自由文本）
	BlogTags        string // 自填博客标签，规范化后的逗号分隔纯文本
	Status          Status
	AutoCheckResult string // JSON
	RejectReason    string
	ReviewedBy      string
	ReviewedAt      int64
	CreatedAt       int64
}

// Classification 是管理员审核时可覆盖的分类值（F-06 §6 / F-08 §6）。
// 指针语义：nil = 不修改；非 nil（含空串）= 覆盖 / 清空。
type Classification struct {
	BlogType *string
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
// BlogType / BlogTags 是博主自填的**博客分类**，二者不得混用。
type Input struct {
	BlogName    string
	SiteURL     string
	FeedURL     string
	AuthorName  string
	Description string
	Contact     string
	BlogType    string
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
)

// ---- 依赖端口 ----

// FeedChecker 是入驻自动检查端口（F-06 F-5.2 / T-4.1）。生产实现复用
// 组合根唯一 rss.Client（站点可达 / feed 可解析 / 至少 1 篇），单测注入
// fake，不发网络。
type FeedChecker interface {
	Check(ctx context.Context, siteURL, feedURL string) (port.FeedCheckResult, error)
}

// Store 是入驻持久化的窄视图（adapter/outbound/sqlite 结构性满足）。
type Store interface {
	Create(ctx context.Context, s *Submission) error
	Get(ctx context.Context, id string) (*Submission, bool, error)
	// Save 全字段 upsert（PATCH / 重提等非关键路径；关键状态迁移用条件更新）。
	Save(ctx context.Context, s *Submission) error
	ListMine(ctx context.Context, userID, cursor string, limit int) ([]*Submission, error)
	ListQueue(ctx context.Context, cursor string, limit int) ([]*Submission, error)
	// FeedTaken 命中 C-11（submissions 待审）+ C-05（blogs 已收录）读侧。
	// excludeID 用于「重提」时排除自身。
	FeedTaken(ctx context.Context, feedURL, excludeID string) (bool, error)
	// Approve 单事务：条件更新状态 → 写 blogs → 写 claims(claimed) → 提交。
	// false 表示已被决定 / 不存在（幂等，E-06-07）。
	Approve(ctx context.Context, s *Submission, reviewer string, now int64) (bool, error)
	// SetRejected 条件更新 pending_review → rejected（幂等）。
	SetRejected(ctx context.Context, id, reason, reviewer string, now int64) (bool, error)
}

// Notifier 只写入队（notify.UseCase 结构性满足）；失败只记日志、不拖垮业务。
type Notifier interface {
	Notify(ctx context.Context, kind model.OutboxKind, refID, recipient, payload string, channel model.OutboxChannel) error
}

// UseCase 是入驻用例（组合根装配）。
type UseCase struct {
	store   Store
	checker FeedChecker
	notices Notifier
	newID   func() string
	clock   port.Clock
}

// New 构造；checker / notices / newID 为 nil 时按能力降级（单测友好）。
func New(store Store, checker FeedChecker, notices Notifier, newID func() string, clock port.Clock) *UseCase {
	if newID == nil {
		newID = func() string { return "sub-" + randomHex(12) }
	}
	return &UseCase{store: store, checker: checker, notices: notices, newID: newID, clock: clock}
}

// Create 提交入驻（F-06 §5 / §6）：字段校验 → 同步自动检查 → 落草稿，
// 三项全通过才入人工队列（S-06-2）；失败保持 S-06-1 草稿可编辑。
// 返回 CheckResult 供「当场提示具体原因」（B-06-01 / E-06-02）。
func (uc *UseCase) Create(ctx context.Context, p *model.Principal, in Input) (*Submission, *CheckResult, error) {
	if err := validate(in); err != nil {
		return nil, nil, ErrInvalidInput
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
	blogType, blogTags, err := NormalizeClassification(in.BlogType, in.BlogTags)
	if err != nil {
		return nil, nil, ErrInvalidInput
	}
	s := &Submission{
		ID: uc.newID(), UserID: p.ID.String(),
		BlogName: strings.TrimSpace(in.BlogName), SiteURL: strings.TrimSpace(in.SiteURL),
		FeedURL: feedURL, AuthorName: strings.TrimSpace(in.AuthorName),
		Description: strings.TrimSpace(in.Description), Contact: strings.TrimSpace(in.Contact),
		BlogType: blogType, BlogTags: blogTags,
		Status: StatusDraft, AutoCheckResult: mustJSON(cr), CreatedAt: now,
	}
	if cr.Passed() {
		s.Status = StatusPendingReview
	}
	if err := uc.store.Create(ctx, s); err != nil {
		return nil, nil, err
	}
	return s, &cr, nil
}

// Patch 编辑草稿 / 被拒申请（F-06 §6 / E-06-04 / E-06-06）。
// fields 只含允许的表单键（**不含文章 tag**，但含博客自填分类）；
// 不含 feed_url 时复用原值。
func (uc *UseCase) Patch(ctx context.Context, p *model.Principal, id string, fields map[string]string) (*Submission, error) {
	s, err := uc.ownedEditable(ctx, p, id)
	if err != nil {
		return nil, err
	}
	in := Input{
		BlogName: s.BlogName, SiteURL: s.SiteURL, FeedURL: s.FeedURL,
		AuthorName: s.AuthorName, Description: s.Description, Contact: s.Contact,
		BlogType: s.BlogType, BlogTags: s.BlogTags,
	}
	for k, v := range fields {
		switch k {
		case "blog_name":
			in.BlogName = v
		case "site_url":
			in.SiteURL = v
		case "feed_url":
			in.FeedURL = v
		case "author_name":
			in.AuthorName = v
		case "description":
			in.Description = v
		case "contact":
			in.Contact = v
		case "blog_type":
			in.BlogType = v
		case "blog_tags":
			in.BlogTags = v
		}
	}
	if err := validate(in); err != nil {
		return nil, ErrInvalidInput
	}
	blogType, blogTags, err := NormalizeClassification(in.BlogType, in.BlogTags)
	if err != nil {
		return nil, ErrInvalidInput
	}
	s.BlogName = strings.TrimSpace(in.BlogName)
	s.SiteURL = strings.TrimSpace(in.SiteURL)
	s.FeedURL = strings.TrimSpace(in.FeedURL)
	s.AuthorName = strings.TrimSpace(in.AuthorName)
	s.Description = strings.TrimSpace(in.Description)
	s.Contact = strings.TrimSpace(in.Contact)
	s.BlogType, s.BlogTags = blogType, blogTags
	if err := uc.store.Save(ctx, s); err != nil {
		return nil, err
	}
	return s, nil
}

// Resubmit 修改后重提（F-06 §6 / E-06-06）：重跑自动检查 → 通过回到 S-06-2。
func (uc *UseCase) Resubmit(ctx context.Context, p *model.Principal, id string) (*Submission, *CheckResult, error) {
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
	s.Status = StatusDraft
	if cr.Passed() {
		s.Status = StatusPendingReview
	}
	if err := uc.store.Save(ctx, s); err != nil {
		return nil, nil, err
	}
	return s, &cr, nil
}

// ListMine 我的申请（F-06 §6）。
func (uc *UseCase) ListMine(ctx context.Context, p *model.Principal, cursor string, limit int) ([]*Submission, error) {
	return uc.store.ListMine(ctx, p.ID.String(), cursor, limit)
}

// ListQueue 人工审核队列（管理端 GET /admin/queues?type=submission）。
func (uc *UseCase) ListQueue(ctx context.Context, cursor string, limit int) ([]*Submission, error) {
	return uc.store.ListQueue(ctx, cursor, limit)
}

// Get 查看申请（本人 / 管理员），供 GET /submissions/{id} 使用。
func (uc *UseCase) Get(ctx context.Context, p *model.Principal, id string) (*Submission, error) {
	s, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	if s.UserID != p.ID.String() && p.Role != model.RoleAdmin {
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
	if s.Status != StatusPendingReview {
		return nil, ErrAlreadyDecided
	}
	if !approve && reason == "" {
		return nil, ErrNeedReason
	}
	if c != nil && (c.BlogType != nil || c.BlogTags != nil) {
		t, tags := s.BlogType, s.BlogTags
		if c.BlogType != nil {
			t = *c.BlogType
		}
		if c.BlogTags != nil {
			tags = *c.BlogTags
		}
		nt, ntags, err := NormalizeClassification(t, tags)
		if err != nil {
			return nil, ErrInvalidInput
		}
		s.BlogType, s.BlogTags = nt, ntags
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

func (uc *UseCase) ownedEditable(ctx context.Context, p *model.Principal, id string) (*Submission, error) {
	s, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotFound
	}
	if s.UserID != p.ID.String() {
		return nil, ErrForbidden
	}
	if s.Status != StatusDraft && s.Status != StatusRejected {
		return nil, ErrInvalidState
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

// 博客自填分类的长度 / 个数上限（X-01 §2；自由文本，不做同义归一）。
const (
	MaxBlogTypeRunes = 40
	MaxBlogTagRunes  = 20
	MaxBlogTags      = 5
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

// NormalizeClassification 是博客自填分类的唯一规范化入口，供入驻 POST/PATCH、
// 管理员审核覆盖、后台加源与资料编辑共用，避免多处口径漂移。
func NormalizeClassification(blogType, blogTags string) (string, string, error) {
	t := strings.TrimSpace(blogType)
	if len([]rune(t)) > MaxBlogTypeRunes || strings.ContainsAny(t, "\r\n") {
		return "", "", ErrInvalidInput
	}
	tags, err := NormalizeBlogTags(blogTags)
	if err != nil {
		return "", "", err
	}
	return t, tags, nil
}

func validate(in Input) error {
	if s := strings.TrimSpace(in.BlogName); s == "" || len([]rune(s)) > 100 {
		return ErrInvalidInput
	}
	if !validHTTPURL(in.SiteURL) || !validHTTPURL(in.FeedURL) {
		return ErrInvalidInput
	}
	if len([]rune(in.AuthorName)) > 100 || len([]rune(in.Description)) > 500 ||
		len([]rune(in.Contact)) > 200 {
		return ErrInvalidInput
	}
	if _, _, err := NormalizeClassification(in.BlogType, in.BlogTags); err != nil {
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
		model.UserRecipient(model.UserID(s.UserID)), string(payload), model.OutboxChannelBoth); err != nil {
		slog.WarnContext(ctx, "submission_notice_enqueue_failed", "feature", "F-11",
			"submission_id", s.ID, "error", err.Error())
	}
}
