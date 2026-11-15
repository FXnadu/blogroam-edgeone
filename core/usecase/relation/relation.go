// Package relation 承载「用户 ↔ 发布源」的三态关系（F-14 / X-02 C-16）。
//
// 领域决策：关注、中性、隐藏不是两张名单，而是同一对 (user_id, blog_id)
// 关系的三个互斥取值：
//
//	中性   = 无行
//	关注   = state='following'
//	隐藏   = state='blocked'
//
// 任意两态可以 UPSERT 直接跳转，DELETE 即回中性；因此不存在「既关注又隐藏」
// 这种需要跨表事务才能排除的非法状态。粒度恒为 blog_id（发布源），不是账号、
// 也不是 articles.author 那个可空自由文本（F-13 §4.1 / F-14 §1）。
//
// 本包只依赖 core/model；持久化由 adapter/outbound/sqlite 结构性实现 Store。
// follow.UseCase 的写操作与隐藏写操作在仓储层都走同一对
// SetState / ClearState，保证状态机只有一个落点。
package relation

import (
	"context"
	"errors"

	"blogroam/core/model"
)

// State 是 (user_id, blog_id) 关系的取值。
type State string

const (
	// StateNeutral 表示无关系行（不落库，只作为响应 / 判定值）。
	StateNeutral   State = "neutral"
	StateFollowing State = "following"
	StateBlocked   State = "blocked"
)

// DefaultMaxBlocked 是单用户隐藏上限（X-05：BLOCK_MAX_COUNT）。
// 与 follow.DefaultMaxFollowing 各自独立计数。
const DefaultMaxBlocked = 200

var (
	// ErrBlogNotFound 表示目标博客不存在（入口层映射 E-03-01 → 404）。
	ErrBlogNotFound = errors.New("relation: 博客不存在")
	// ErrBlogOffline 表示目标已下架，禁止**新增**隐藏（E-14-02 → 409）。
	// 已存在的隐藏关系在下架期间保留，取消隐藏不受此限制。
	ErrBlogOffline = errors.New("relation: 博客已下架")
	// ErrLimitReached 表示隐藏数已达上限（E-14-01 → 409）。
	ErrLimitReached = errors.New("relation: 隐藏数量已达上限")
)

// BlockedBlog 是隐藏清单的一条；清单只显示博客名与时间，不显示文章。
type BlockedBlog struct {
	BlogID    model.BlogID
	No        int64 // 对外公开编号（迁移 0009）；0 = 未分配
	Name      string
	ChangedAt int64 // state_changed_at，unix 秒（X-02 §1.2）
}

// Result 是写操作结果；Changed 供入口层决定是否记日志。
type Result struct {
	BlogID  model.BlogID
	State   State
	Changed bool
}

// Store 是三态关系的持久化契约（*sqlite.Repository 结构性实现）。
// SetState / ClearState 是唯一的写入口：任意两态 UPSERT 直达、按状态精确删除。
type Store interface {
	// BlogStatus 查博客是否存在及其状态；found=false 表示不存在。
	BlogStatus(ctx context.Context, id model.BlogID) (model.BlogStatus, bool, error)
	// StateOf 返回当前关系状态；无行时返回 StateNeutral。
	StateOf(ctx context.Context, userID model.UserID, blogID model.BlogID) (State, error)
	// CountState 返回某用户处于指定状态的关系数（两个上限各自独立计数）。
	CountState(ctx context.Context, userID model.UserID, state State) (int, error)
	// SetState 幂等 UPSERT：已处于该状态时不刷新时间、返回 false；
	// 处于另一状态时覆盖 state 与 state_changed_at、返回 true；
	// created_at（关系首次建立）始终保留。
	SetState(ctx context.Context, userID model.UserID, blogID model.BlogID, state State) (bool, error)
	// ClearState 只删除指定状态的行，绝不误删另一状态（取关不能清掉隐藏）。
	ClearState(ctx context.Context, userID model.UserID, blogID model.BlogID, state State) (bool, error)
	// ListBlocked 返回当前用户全部隐藏项，按 state_changed_at 倒序、blog_id 倒序。
	// 不分页（X-01 §1.1：/blocks 是唯一不分页的列表端点），offline 博客保留以便撤销。
	ListBlocked(ctx context.Context, userID model.UserID) ([]*BlockedBlog, error)
}

// Config 是用例配置；MaxBlocked ≤0 时取 DefaultMaxBlocked。
type Config struct {
	MaxBlocked int
}

// UseCase 是隐藏用例（组合根装配：relation.New(repo, relation.Config{...})）。
type UseCase struct {
	store Store
	max   int
}

// New 构造用例。
func New(store Store, cfg Config) *UseCase {
	max := cfg.MaxBlocked
	if max <= 0 {
		max = DefaultMaxBlocked
	}
	return &UseCase{store: store, max: max}
}

// Block 隐藏一个博客（幂等）。已隐藏时直接返回当前状态，不重复写入、
// 也不占新额度；只有「新增隐藏」才校验下架与上限。
// 若当前为 following，SetState 直接覆盖为 blocked，关注自动解除、无需先取关。
func (uc *UseCase) Block(ctx context.Context, userID model.UserID, blogID model.BlogID) (Result, error) {
	status, found, err := uc.store.BlogStatus(ctx, blogID)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, ErrBlogNotFound
	}
	current, err := uc.store.StateOf(ctx, userID, blogID)
	if err != nil {
		return Result{}, err
	}
	if current == StateBlocked {
		return Result{BlogID: blogID, State: StateBlocked}, nil
	}
	if status == model.BlogStatusOffline {
		return Result{}, ErrBlogOffline
	}
	n, err := uc.store.CountState(ctx, userID, StateBlocked)
	if err != nil {
		return Result{}, err
	}
	if n >= uc.max {
		return Result{}, ErrLimitReached
	}
	changed, err := uc.store.SetState(ctx, userID, blogID, StateBlocked)
	if err != nil {
		return Result{}, err
	}
	return Result{BlogID: blogID, State: StateBlocked, Changed: changed}, nil
}

// Unblock 取消隐藏（幂等）。即使博客已下架也允许清理关系；
// 目标不存在时返回 ErrBlogNotFound（与 F-13 §6.3 一致，不对错误 URL 静默成功）。
// 只删 state='blocked' 的行，因此不会清掉同一个关系上的 following。
func (uc *UseCase) Unblock(ctx context.Context, userID model.UserID, blogID model.BlogID) (Result, error) {
	_, found, err := uc.store.BlogStatus(ctx, blogID)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{}, ErrBlogNotFound
	}
	changed, err := uc.store.ClearState(ctx, userID, blogID, StateBlocked)
	if err != nil {
		return Result{}, err
	}
	// 响应回实际状态：正常路径 blocked → neutral；若当前本就不是 blocked
	// （例如已被 /following 覆盖为 following），ClearState 按状态精确删除、
	// 不误删另一状态，此时不能谎报 neutral。契约里的 {state:"neutral"}
	// 描述的是主路径，异常路径返回真实值更符合三态模型。
	current, err := uc.store.StateOf(ctx, userID, blogID)
	if err != nil {
		return Result{}, err
	}
	return Result{BlogID: blogID, State: current, Changed: changed}, nil
}

// List 返回隐藏清单与总数；不分页，总数即 len(items)。
func (uc *UseCase) List(ctx context.Context, userID model.UserID) ([]*BlockedBlog, int, error) {
	items, err := uc.store.ListBlocked(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	return items, len(items), nil
}
