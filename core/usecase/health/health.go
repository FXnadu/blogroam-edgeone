// Package health 承载源健康状态机与自动重新发现（F-07 / T-2.12 / T-2.13）。
//
// 边界：本包只依赖 core/port、core/model、core/event 与标准库；
// 外呼探测、解析验证、SSRF 白名单全部由注入的 FeedDiscoverer（rss 适配器）
// 承担，核心不发网络请求（结构 §2 / §5）。
package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"blogroam/core/event"
	"blogroam/core/model"
	"blogroam/core/port"
)

// DefaultFailureThreshold 是连续失败转异常的阈值（需求 F-6.2 = 5 次）。
// Q-04 提出过改 3 次但 v0.2 定稿不采纳；配置键 SOURCE_FAILURE_THRESHOLD。
const DefaultFailureThreshold = 5

// ErrFeedInvalid 表示新 feed 未通过即时验证（F-07 E-07-02/E-07-03）。
var ErrFeedInvalid = errors.New("health: 新 feed 验证未通过，原值保持不变")

// Store 是健康状态机对持久化的窄视图（adapter/outbound/sqlite 结构性满足）。
type Store interface {
	SourceByID(ctx context.Context, id model.SourceID) (*model.Source, bool, error)
	Save(ctx context.Context, s *model.Source) error
	MarkFailure(ctx context.Context, id model.SourceID, reason error) error
	// UpdateFeed 条件更新（WHERE feed_url = oldFeedURL）防丢更新（E-07-08）；
	// 命中时一并清 pending、回 normal、清零计数与旧验证器。
	UpdateFeed(ctx context.Context, id model.SourceID, oldFeedURL, newFeedURL, discoveredFrom string, now int64) (bool, error)
	ClearPendingFeed(ctx context.Context, id model.SourceID) error
	OwnerOf(ctx context.Context, id model.SourceID) (userID string, found bool, err error)
	ListByStatus(ctx context.Context, status model.BlogStatus, limit int) ([]*model.Source, error)
}

// NoticeWriter 只写入队（port.OutboxWriter / notify.UseCase 结构性满足）。
// 通知失败不影响状态流转（E-07-12），故调用方只记日志。
type NoticeWriter interface {
	Enqueue(ctx context.Context, m *model.OutboxMessage) error
}

// FeedDiscoverer 是自动发现与 feed 验证端口（adapter/outbound/rss 实现）。
// Candidates 必须已过 SSRF 白名单且限定同站（Q-11：不猜测新域名）。
type FeedDiscoverer interface {
	Candidates(ctx context.Context, s *model.Source) ([]port.FeedCandidate, error)
	VerifyFeed(ctx context.Context, feedURL string) (bool, error)
}

// UseCase 是健康状态机用例（组合根装配）。
type UseCase struct {
	store     Store
	notices   NoticeWriter
	bus       port.Publisher
	disc      FeedDiscoverer
	threshold int
	clock     port.Clock
}

// New 构造；threshold ≤0 取 5，bus / disc / notices 均可为 nil（按能力降级）。
func New(store Store, notices NoticeWriter, bus port.Publisher, disc FeedDiscoverer, threshold int, clock port.Clock) *UseCase {
	if threshold <= 0 {
		threshold = DefaultFailureThreshold
	}
	return &UseCase{store: store, notices: notices, bus: bus, disc: disc, threshold: threshold, clock: clock}
}

// OnFailure 由 crawlround 按轮调用（一次失败记一次，不按重试次数计）。
// 达阈值 → abnormal（暂停抓取：ListDue 只取 normal；首页查询也过滤）→
// 发布事件 → 通知 → 尝试自动重新发现（T-2.13）。
func (uc *UseCase) OnFailure(ctx context.Context, s *model.Source, reason string) error {
	if reason == "" {
		reason = "source_failed"
	}
	if err := uc.store.MarkFailure(ctx, s.ID, errors.New(reason)); err != nil {
		return err
	}
	cur, found, err := uc.store.SourceByID(ctx, s.ID)
	if err != nil || !found {
		return err
	}
	if cur.Status != model.BlogStatusNormal || cur.ConsecutiveFailures < uc.threshold {
		return nil
	}
	cur.Status = model.BlogStatusAbnormal
	cur.LastFailureReason = reason
	slog.WarnContext(ctx, "source_became_abnormal", "feature", "F-07",
		"source_id", cur.ID.String(), "consecutive_failures", cur.ConsecutiveFailures, "reason", reason)
	if err := uc.store.Save(ctx, cur); err != nil {
		return err
	}
	if uc.bus != nil {
		_ = uc.bus.Publish(ctx, event.SourceBecameUnhealthy{
			SourceID: cur.ID.String(), ConsecutiveFailures: cur.ConsecutiveFailures,
		})
	}
	uc.enqueue(ctx, model.OutboxKindSourceUnhealthy, cur, reason)
	if uc.disc != nil {
		if _, err := uc.Discover(ctx, cur); err != nil {
			slog.WarnContext(ctx, "source_discovery_failed", "feature", "F-07",
				"source_id", cur.ID.String(), "error", err.Error())
		}
	}
	return nil
}

// OnSuccess 由 crawlround 在成功或 304 后调用：清零计数（E-07-10），
// 若源此前是 abnormal 则恢复 normal 并发恢复通知（E-07-09）。
func (uc *UseCase) OnSuccess(ctx context.Context, s *model.Source) error {
	cur, found, err := uc.store.SourceByID(ctx, s.ID)
	if err != nil {
		return err
	}
	if !found {
		return uc.store.Save(ctx, s)
	}
	wasAbnormal := cur.Status == model.BlogStatusAbnormal
	cur.LastSuccessAt, cur.LastCheckedAt = s.LastSuccessAt, s.LastCheckedAt
	cur.ConsecutiveFailures = 0
	cur.LastFailureReason = ""
	if wasAbnormal {
		cur.Status = model.BlogStatusNormal
	}
	if err := uc.store.Save(ctx, cur); err != nil {
		return err
	}
	if wasAbnormal {
		if uc.bus != nil {
			_ = uc.bus.Publish(ctx, event.SourceRecovered{SourceID: cur.ID.String(), DiscoveredFrom: "manual"})
		}
		uc.enqueue(ctx, model.OutboxKindSourceRecovered, cur, "")
	}
	return nil
}

// Discover 按 homepage_link 优先、common_path 兜底的顺序找候选；
// 命中第一个能解析出至少 1 篇的地址才写 feed_url（E-07-05）。
// 失败保持 abnormal 并清 pending（E-07-06：不猜测新域名）。
func (uc *UseCase) Discover(ctx context.Context, s *model.Source) (bool, error) {
	if uc.disc == nil {
		return false, nil
	}
	candidates, err := uc.disc.Candidates(ctx, s)
	if err != nil {
		_ = uc.store.ClearPendingFeed(ctx, s.ID)
		return false, err
	}
	for _, c := range candidates {
		ok, verr := uc.disc.VerifyFeed(ctx, c.URL)
		if verr != nil || !ok {
			continue
		}
		changed, uerr := uc.store.UpdateFeed(ctx, s.ID, s.FeedURL, c.URL, c.From, uc.clock.Now().Unix())
		if uerr != nil {
			return false, uerr
		}
		if !changed {
			return false, nil // 并发改 feed：以新验证值为准，不覆盖（E-07-08）
		}
		cur, _, _ := uc.store.SourceByID(ctx, s.ID)
		slog.InfoContext(ctx, "source_rediscovered", "feature", "F-07",
			"source_id", s.ID.String(), "discovered_from", c.From)
		if uc.bus != nil {
			_ = uc.bus.Publish(ctx, event.SourceRecovered{SourceID: s.ID.String(), DiscoveredFrom: c.From})
		}
		if cur != nil {
			uc.enqueue(ctx, model.OutboxKindSourceRecovered, cur, "")
		}
		return true, nil
	}
	_ = uc.store.ClearPendingFeed(ctx, s.ID)
	return false, nil
}

// Retry 是管理员 / CLI 手动重试：当前 feed 可解析就恢复，否则走自动发现。
func (uc *UseCase) Retry(ctx context.Context, id model.SourceID) (model.BlogStatus, error) {
	cur, found, err := uc.store.SourceByID(ctx, id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("health: 源 %s 不存在（E-07-07）", id)
	}
	ok := false
	if uc.disc != nil {
		ok, err = uc.disc.VerifyFeed(ctx, cur.FeedURL)
		if err != nil {
			ok = false
		}
	}
	if ok {
		cur.Status = model.BlogStatusNormal
		cur.ConsecutiveFailures = 0
		cur.LastFailureReason = ""
		cur.LastSuccessAt = uc.clock.Now().Unix()
		if err := uc.store.Save(ctx, cur); err != nil {
			return "", err
		}
		uc.enqueue(ctx, model.OutboxKindSourceRecovered, cur, "")
		return cur.Status, nil
	}
	if recovered, _ := uc.Discover(ctx, cur); recovered {
		return model.BlogStatusNormal, nil
	}
	return model.BlogStatusAbnormal, nil
}

// Offline 下架：只标状态，不物理删博客或文章（E-07-07 / F-03）。
func (uc *UseCase) Offline(ctx context.Context, id model.SourceID) error {
	cur, found, err := uc.store.SourceByID(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("health: 源 %s 不存在（E-07-07）", id)
	}
	cur.Status = model.BlogStatusOffline
	return uc.store.Save(ctx, cur)
}

// ChangeFeed 是 feed 自改：先即时验证，通过才条件更新（T-4.5）。
// 失败一律返回 ErrFeedInvalid，原 feed_url 与状态不变。
func (uc *UseCase) ChangeFeed(ctx context.Context, id model.SourceID, newFeedURL, discoveredFrom string) (model.BlogStatus, error) {
	cur, found, err := uc.store.SourceByID(ctx, id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("health: 源 %s 不存在（E-07-07）", id)
	}
	if uc.disc == nil {
		return "", ErrFeedInvalid
	}
	ok, verr := uc.disc.VerifyFeed(ctx, newFeedURL)
	if verr != nil || !ok {
		_ = uc.store.ClearPendingFeed(ctx, id)
		return "", ErrFeedInvalid
	}
	changed, err := uc.store.UpdateFeed(ctx, id, cur.FeedURL, newFeedURL, discoveredFrom, uc.clock.Now().Unix())
	if err != nil {
		return "", err
	}
	if !changed {
		return "", fmt.Errorf("health: feed 已被并发修改，请重试（E-07-08）")
	}
	return model.BlogStatusNormal, nil
}

// ListAbnormal 返回异常源（后台 / CLI 的 list-abnormal）。
func (uc *UseCase) ListAbnormal(ctx context.Context, limit int) ([]*model.Source, error) {
	return uc.store.ListByStatus(ctx, model.BlogStatusAbnormal, limit)
}

func (uc *UseCase) enqueue(ctx context.Context, kind model.OutboxKind, s *model.Source, reason string) {
	if uc.notices == nil {
		return
	}
	owner, found, err := uc.store.OwnerOf(ctx, s.ID)
	if err != nil || !found {
		return // 未认领源没有可通知的博主（F-11：站内提示只对已登录用户）
	}
	payload, _ := json.Marshal(map[string]any{
		"source_id": s.ID.String(), "blog_name": s.Name,
		"feed_url": s.FeedURL, "reason": reason,
	})
	if err := uc.notices.Enqueue(ctx, &model.OutboxMessage{
		Kind: kind, RefID: s.ID.String(), Recipient: "user:" + owner,
		Payload: string(payload), Channel: model.OutboxChannelBoth,
	}); err != nil {
		slog.WarnContext(ctx, "source_notice_enqueue_failed", "feature", "F-11",
			"source_id", s.ID.String(), "error", err.Error())
	}
}
