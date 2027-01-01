// Package claim 承载认领与复查（F-05 / T-4.3 / T-4.4）。
//
// 边界：本包只依赖 core/port、core/model 与标准库；
// 外呼（服务端抓取校验）、持久化、通知全部由注入的窄端口承担，核心不发
// 网络请求。唯一认领人（F-4.4 / C-09）由 SingleOwnerPolicy 集中判定，最终
// 由 claims 表的 (blog_id) WHERE status='claimed' 部分唯一索引 + 条件更新兜底。
package claim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"blogroam/core/model"
	"blogroam/core/port"
)

// Method 是认领验证方式（X-02 §1.1 CHECK）。
type Method string

const (
	MethodRSSChallenge Method = "rss_challenge"
	MethodMetaTag      Method = "meta_tag"
)

// Status 是认领状态机（F-05 §5 落库枚举）。
type Status string

const (
	StatusPending      Status = "pending"
	StatusClaimed      Status = "claimed"
	StatusManualReview Status = "manual_review"
	StatusRevoked      Status = "revoked"
	StatusRejected     Status = "rejected"
)

// Claim 是 claims 表的能力专属模型（结构 §4.1：就近放在本包）。
// RejectReason 表无此列：F-05 §6 要求「拒绝原因写日志与通知」，故只作
// 内存态用于通知载荷，不落库（禁止新增迁移）。
type Claim struct {
	ID                string
	BlogID            string
	OwnerEmail        string
	Method            Method
	Challenge         string
	Status            Status
	VerifiedAt        int64
	RevokedAt         int64
	LastCheckedAt     int64
	ConsecutiveMisses int
	CreatedAt         int64
	RejectReason      string
}

// MineItem 是「我认领的博客」列表投影：claims JOIN blogs，一次查询带出
// 个人中心需要的展示字段，避免前端按 claim 逐条再查博客。
type MineItem struct {
	ClaimID   string
	BlogID    string
	BlogNo    int64
	Name      string
	SiteURL   string
	FeedURL   string
	IconURL   string
	Status    Status
	ClaimedAt int64
}

// ---- 领域错误（由入口层映射为 E-05xx / E-08xx 与 HTTP 状态）----

var (
	ErrBlogNotFound   = errors.New("claim: 博客不存在或已下架")   // E-05-03
	ErrAlreadyClaimed = errors.New("claim: 该博客已有认领人")    // E-05-02 / C-09
	ErrClaimNotFound  = errors.New("claim: 认领记录不存在")     // E-05-04
	ErrForbidden      = errors.New("claim: 无权操作该认领")     // E-05-04
	ErrInvalidMethod  = errors.New("claim: 验证方式非法")      // E-90xx
	ErrInvalidState   = errors.New("claim: 当前状态不可执行该操作") // E-05-05 / E-05-06
	ErrNeedReason     = errors.New("claim: 拒绝必须填写原因")    // E-05-05
	ErrAlreadyDecided = errors.New("claim: 该认领已处理")      // E-05-05
)

// ---- 依赖端口 ----

// Store 是认领持久化的窄视图（adapter/outbound/sqlite 结构性满足）。
type Store interface {
	Create(ctx context.Context, c *Claim) error
	Get(ctx context.Context, id string) (*Claim, bool, error)
	// BlogInfo 返回目标博客是否存在、是否 offline（E-05-03）。
	BlogInfo(ctx context.Context, blogID string) (exists, offline bool, err error)
	// ActiveClaim 返回该博客当前 claimed 记录（SingleOwnerPolicy 读侧）。
	ActiveClaim(ctx context.Context, blogID string) (*Claim, bool, error)
	// MarkClaimed 条件更新：仅当 status ∈ {pending, manual_review} 且该博客
	// 还没有 claimed 记录时置 claimed（C-09 部分唯一索引兜底，只消费一次）。
	MarkClaimed(ctx context.Context, id, blogID string, now int64) (bool, error)
	// RecordMiss 累计一次未命中；达阈值转 manual_review，返回最新状态。
	RecordMiss(ctx context.Context, id string, threshold int, now int64) (Status, error)
	// SetRejected 条件更新 pending/manual_review → rejected（幂等）。
	// 无时间参数：claims 无 rejected_at 列，rejected 不写时间戳。
	SetRejected(ctx context.Context, id string) (bool, error)
	// SetRevoked 条件更新 claimed → revoked（T-4.4 复查连续缺失，保留记录）。
	SetRevoked(ctx context.Context, id string, now int64) (bool, error)
	// Abandon 条件更新 pending/manual_review → rejected（本人，幂等，同不写时间戳）。
	Abandon(ctx context.Context, id, ownerEmail string) (bool, error)
	// ListQueue 人工兜底队列（manual_review 优先，其次 pending），游标分页。
	ListQueue(ctx context.Context, cursor string, limit int) ([]*Claim, error)
	// ListMine 返回本人已认领的博客（status='claimed'），按认领时间倒序、
	// 复合游标 (claimed_at, claim_id) 分页（个人中心「我的博客」）。
	ListMine(ctx context.Context, ownerEmail, cursor string, limit int) ([]*MineItem, error)
}

// ChallengeVerifier 由服务端按 blogID 抓取 feed / 首页并判定 challenge
// 是否出现（F-05 §4 / T-4.3；**不接受客户端声明已验证**）。生产实现复用
// 组合根唯一 rss.Client 并按 blogID 从源仓储解析 feed/site URL；单测注入
// fake，不发网络。
type ChallengeVerifier interface {
	VerifyChallenge(ctx context.Context, blogID, method, challenge string) (bool, error)
}

// NoticeWriter 只写入队（notify.UseCase 结构性满足）；失败只记日志、不拖垮业务。
// 不叫 Notifier：port.Notifier 指发信传输，本接口只入队（同角色名对齐 health 包）。
type NoticeWriter interface {
	Notify(ctx context.Context, kind model.OutboxKind, refID, recipient, payload string, channel model.OutboxChannel) error
}

// SingleOwnerPolicy 实现 port.OwnershipPolicy：唯一认领人集中判定
// （F-05 §9，结构 §3/§6）。最终一致性由 C-09 + Store.MarkClaimed 原子兜底。
type SingleOwnerPolicy struct{ claims Store }

var _ port.OwnershipPolicy = SingleOwnerPolicy{}

func (p SingleOwnerPolicy) CanClaim(ctx context.Context, blogID string) (bool, error) {
	_, found, err := p.claims.ActiveClaim(ctx, blogID)
	return !found, err
}

// CanOperateBlog 集中判定「认领人本人 / 管理员」可否操作某博客
// （F-07 §5 / port/claim.go「判定不散落在 handler」）。规则：未认领的
// 博客只有管理员能操作；已认领的博客认领人与管理员能操作。纯函数，
// 查库与错误映射留在入口层，本函数只做授权口径，供 handler 复用。
func CanOperateBlog(claimed bool, owner string, p model.Identity) bool {
	if p.IsAdmin {
		return true
	}
	return p.Email != "" && claimed && owner == p.Email
}

// NewChallenge 生成一次性随机验证码（C-10：crypto/rand，解除后重新生成）。
// 格式与入驻归属验证共用 model 的单一定义，避免两条链路各自漂移。
func NewChallenge() string { return model.NewChallengeToken() }

// UseCase 是认领用例（组合根装配）。
type UseCase struct {
	store     Store
	verifier  ChallengeVerifier
	notices   NoticeWriter
	policy    SingleOwnerPolicy
	newID     func() string
	clock     port.Clock
	missLimit int // 连续未命中转 manual_review 的阈值（X-05 CLAIM_MISS_THRESHOLD，默认 3）
}

// New 构造；verifier / notices / newID 为 nil 时按能力降级（单测友好）。
func New(store Store, verifier ChallengeVerifier, notices NoticeWriter, newID func() string, clock port.Clock) *UseCase {
	if newID == nil {
		newID = func() string { return "claim-" + NewChallenge() }
	}
	return &UseCase{
		store: store, verifier: verifier, notices: notices,
		policy: SingleOwnerPolicy{claims: store}, newID: newID,
		clock: clock, missLimit: 3,
	}
}

// Create 发起认领（F-05 B-05-01 / S-05-1）：生成 challenge，写 pending。
// 前置：目标博客存在且非 offline、且无有效认领（SingleOwnerPolicy / C-09）。
func (uc *UseCase) Create(ctx context.Context, p model.Identity, blogID string, m Method) (*Claim, error) {
	if m != MethodRSSChallenge && m != MethodMetaTag {
		return nil, ErrInvalidMethod
	}
	exists, offline, err := uc.store.BlogInfo(ctx, blogID)
	if err != nil {
		return nil, err
	}
	if !exists || offline {
		return nil, ErrBlogNotFound
	}
	ok, err := uc.policy.CanClaim(ctx, blogID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrAlreadyClaimed
	}
	now := uc.clock.Now().Unix()
	c := &Claim{
		ID: uc.newID(), BlogID: blogID, OwnerEmail: p.Email,
		Method: m, Challenge: NewChallenge(), Status: StatusPending,
		LastCheckedAt: now, CreatedAt: now,
	}
	if err := uc.store.Create(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}

// Get 查看认领（F-05 §6）：本人或管理员。
func (uc *UseCase) Get(ctx context.Context, p model.Identity, id string) (*Claim, error) {
	c, err := uc.owned(ctx, p, id)
	return c, err
}

// owned 取认领并校验归属（本人 / 管理员），供 Get / Verify / Abandon 复用。
func (uc *UseCase) owned(ctx context.Context, p model.Identity, id string) (*Claim, error) {
	c, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrClaimNotFound
	}
	if c.OwnerEmail != p.Email && !p.IsAdmin {
		return nil, ErrForbidden
	}
	return c, nil
}

// Verify 是服务端抓取结果判定（T-4.3）：由服务端现场按 blogID 抓取
// feed / 首页，命中 challenge 才置 claimed；**请求不携带任何「已验证」
// 声明**（F-05 §6）。未命中累计 misses，达阈值转 manual_review（S-05-4）。
func (uc *UseCase) Verify(ctx context.Context, p model.Identity, id string) (*Claim, error) {
	c, err := uc.owned(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if c.Status != StatusPending && c.Status != StatusManualReview {
		return nil, ErrInvalidState
	}
	if uc.verifier == nil {
		return nil, fmt.Errorf("claim: 未装配 ChallengeVerifier")
	}
	hit, err := uc.verifier.VerifyChallenge(ctx, c.BlogID, string(c.Method), c.Challenge)
	if err != nil {
		// 抓取失败不判命中，也不改状态（E-05-06：保持待验证，不拖垮业务）。
		slog.WarnContext(ctx, "claim_verify_fetch_failed", "feature", "F-05",
			"claim_id", c.ID, "error", err.Error())
		return c, nil
	}
	now := uc.clock.Now().Unix()
	if hit {
		changed, err := uc.store.MarkClaimed(ctx, c.ID, c.BlogID, now)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, ErrAlreadyClaimed // 并发：另一个认领先命中（C-09）
		}
		c.Status = StatusClaimed
		c.VerifiedAt = now
		uc.notify(ctx, c, true, "")
		return c, nil
	}
	status, err := uc.store.RecordMiss(ctx, c.ID, uc.missLimit, now)
	if err != nil {
		return nil, err
	}
	c.Status = status
	c.ConsecutiveMisses++
	c.LastCheckedAt = now
	return c, nil
}

// Decide 管理员人工兜底（F-8.3 / S-05-4 → S-05-3 / S-05-6）：
// 拒绝必须填原因；重复决定幂等返回 ErrAlreadyDecided。
func (uc *UseCase) Decide(ctx context.Context, id string, approve bool, reason string) (*Claim, error) {
	c, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrClaimNotFound
	}
	if c.Status != StatusPending && c.Status != StatusManualReview {
		return nil, ErrAlreadyDecided
	}
	if !approve && reason == "" {
		return nil, ErrNeedReason
	}
	now := uc.clock.Now().Unix()
	if approve {
		_, claimed, err := uc.store.ActiveClaim(ctx, c.BlogID)
		if err != nil {
			return nil, err
		}
		if claimed {
			return nil, ErrAlreadyClaimed
		}
		changed, err := uc.store.MarkClaimed(ctx, c.ID, c.BlogID, now)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, ErrAlreadyClaimed
		}
		c.Status = StatusClaimed
		c.VerifiedAt = now
	} else {
		changed, err := uc.store.SetRejected(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, ErrAlreadyDecided
		}
		c.Status = StatusRejected
		c.RejectReason = reason
	}
	uc.notify(ctx, c, approve, reason)
	return c, nil
}

// Abandon 用户放弃（S-05-6，幂等）。
func (uc *UseCase) Abandon(ctx context.Context, p model.Identity, id string) (*Claim, error) {
	c, err := uc.owned(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if c.Status != StatusPending && c.Status != StatusManualReview {
		return nil, ErrInvalidState
	}
	changed, err := uc.store.Abandon(ctx, c.ID, c.OwnerEmail)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, ErrInvalidState
	}
	c.Status = StatusRejected
	return c, nil
}

// Revoke 定期复查连续缺失 → 解除认领 + 通知（T-4.4 / E-05-09）。
// 保留记录、写 revoked_at、不物理删；由后台复查任务调用，无对外端点。
func (uc *UseCase) Revoke(ctx context.Context, id string, reason string) (*Claim, error) {
	c, found, err := uc.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrClaimNotFound
	}
	if c.Status != StatusClaimed {
		return nil, ErrInvalidState
	}
	now := uc.clock.Now().Unix()
	changed, err := uc.store.SetRevoked(ctx, c.ID, now)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, ErrInvalidState
	}
	c.Status = StatusRevoked
	c.RevokedAt = now
	c.RejectReason = reason
	uc.notify(ctx, c, false, reason)
	return c, nil
}

// ListQueue 人工兜底队列（管理端 GET /admin/queues?type=claim）。
func (uc *UseCase) ListQueue(ctx context.Context, cursor string, limit int) ([]*Claim, error) {
	return uc.store.ListQueue(ctx, cursor, limit)
}

// ListMine 列出本人已认领的博客（个人中心「我的博客」）。
func (uc *UseCase) ListMine(ctx context.Context, p model.Identity, cursor string, limit int) ([]*MineItem, error) {
	return uc.store.ListMine(ctx, p.Email, cursor, limit)
}

// notify 写认领结果通知（F-11 / T-4.6）：channel=both、收件人 user:<id>、
// 幂等键 (claim_result, claim_id, recipient)。失败只记日志不拖垮业务
// （E-05-12 / E-11-01）。
func (uc *UseCase) notify(ctx context.Context, c *Claim, approve bool, reason string) {
	if uc.notices == nil {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"claim_id": c.ID, "blog_id": c.BlogID, "status": string(c.Status),
		"approve": approve, "reason": reason,
	})
	if err := uc.notices.Notify(ctx, model.OutboxKindClaimResult, c.ID,
		model.EmailRecipient(c.OwnerEmail), string(payload), model.OutboxChannelBoth); err != nil {
		slog.WarnContext(ctx, "claim_notice_enqueue_failed", "feature", "F-11",
			"claim_id", c.ID, "error", err.Error())
	}
}
