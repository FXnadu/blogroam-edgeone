package claim

// review.go 实现 T-4.4「认领定期复查」：对已认领博客周期性重验验证码，
// 连续缺失达阈值（X-05 CLAIM_MISS_THRESHOLD，默认 3）即解除认领并通知。
//
// 与 T-4.3 验证阶段的 RecordMiss 分开：那条路径只处理 pending /
// manual_review；本复查器只处理 claimed，避免把「验证阶段的计数」与
// 「已认领后的连续缺失」混成一件事。
//
// 调度由组合根承担（core 不引入定时器 / 后台 goroutine）；外呼依旧通过
// 注入的 ChallengeVerifier（复用全站唯一 rss.Client），核心不发网络请求。

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"blogroam/core/model"
	"blogroam/core/port"
)

// DefaultReviewMissThreshold 与 X-05 的 CLAIM_MISS_THRESHOLD 一致。
const DefaultReviewMissThreshold = 3

// ReviewStore 是复查器对持久化的窄视图（sqlite.ClaimStore 结构性满足）。
type ReviewStore interface {
	ListClaimed(ctx context.Context, limit int) ([]*Claim, error)
	// RecordReviewMiss 对 claimed 记录累加一次缺失；达到阈值返回 true。
	RecordReviewMiss(ctx context.Context, id string, threshold int, now int64) (bool, error)
	// ClearReviewMisses 验证码仍在时清零计数（E-05-10：连续缺失才解除）。
	ClearReviewMisses(ctx context.Context, id string, now int64) error
	Get(ctx context.Context, id string) (*Claim, bool, error)
	SetRevoked(ctx context.Context, id string, now int64) (bool, error)
}

// Reviewer 是可被定时器调用的复查器（组合根装配）。
type Reviewer struct {
	store     ReviewStore
	verifier  ChallengeVerifier
	notices   NoticeWriter
	clock     port.Clock
	missLimit int
}

// NewReviewer 构造；verifier / notices 为 nil 时按能力降级（单测友好）。
func NewReviewer(store ReviewStore, verifier ChallengeVerifier, notices NoticeWriter, clock port.Clock) *Reviewer {
	return &Reviewer{
		store: store, verifier: verifier, notices: notices,
		clock: clock, missLimit: DefaultReviewMissThreshold,
	}
}

// WithMissLimit 覆盖连续缺失阈值（X-05 CLAIM_MISS_THRESHOLD 接入点）。
func (r *Reviewer) WithMissLimit(n int) *Reviewer {
	if n > 0 {
		r.missLimit = n
	}
	return r
}

// Review 复查至多 limit 条已认领记录，返回检查数与解除数。
// 单条的网络故障只记日志、不计缺失（临时故障不应误解除认领，E-05-09）。
func (r *Reviewer) Review(ctx context.Context, limit int) (checked, revoked int, err error) {
	if r.store == nil {
		return 0, 0, fmt.Errorf("claim: 复查器未装配 Store")
	}
	if r.verifier == nil {
		return 0, 0, fmt.Errorf("claim: 复查器未装配 ChallengeVerifier")
	}
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	list, err := r.store.ListClaimed(ctx, limit)
	if err != nil {
		return 0, 0, fmt.Errorf("claim: 读取已认领列表: %w", err)
	}
	for _, c := range list {
		if c == nil || c.Status != StatusClaimed {
			continue
		}
		found, verr := r.verifier.VerifyChallenge(ctx, c.BlogID, string(c.Method), c.Challenge)
		if verr != nil {
			slog.WarnContext(ctx, "claim_review_fetch_failed", "feature", "F-05",
				"claim_id", c.ID, "blog_id", c.BlogID, "error", verr.Error())
			continue
		}
		checked++
		now := r.clock.Now().Unix()
		if found {
			if e := r.store.ClearReviewMisses(ctx, c.ID, now); e != nil {
				slog.WarnContext(ctx, "claim_review_clear_failed", "feature", "F-05",
					"claim_id", c.ID, "error", e.Error())
			}
			continue
		}
		hit, e := r.store.RecordReviewMiss(ctx, c.ID, r.missLimit, now)
		if e != nil {
			slog.WarnContext(ctx, "claim_review_miss_failed", "feature", "F-05",
				"claim_id", c.ID, "error", e.Error())
			continue
		}
		if !hit {
			continue
		}
		changed, e := r.store.SetRevoked(ctx, c.ID, now)
		if e != nil || !changed {
			if e != nil {
				slog.WarnContext(ctx, "claim_review_revoke_failed", "feature", "F-05",
					"claim_id", c.ID, "error", e.Error())
			}
			continue
		}
		revoked++
		r.notifyRevoked(ctx, c)
		slog.InfoContext(ctx, "claim_revoked_by_review", "feature", "F-05",
			"claim_id", c.ID, "blog_id", c.BlogID, "consecutive_misses", r.missLimit)
	}
	return checked, revoked, nil
}

// notifyRevoked 与认领结果通知同口径（T-4.6）：幂等写 outbox + 站内提示，
// 失败只记日志不拖垮复查。
func (r *Reviewer) notifyRevoked(ctx context.Context, c *Claim) {
	if r.notices == nil {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"claim_id": c.ID, "blog_id": c.BlogID, "status": string(StatusRevoked),
		"approve": false, "reason": "challenge_missing",
	})
	if err := r.notices.Notify(ctx, model.OutboxKindClaimResult, c.ID,
		model.EmailRecipient(c.OwnerEmail), string(payload), model.OutboxChannelBoth); err != nil {
		slog.WarnContext(ctx, "claim_review_notice_failed", "feature", "F-11",
			"claim_id", c.ID, "error", err.Error())
	}
}
