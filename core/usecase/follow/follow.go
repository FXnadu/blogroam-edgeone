// Package follow 承载「用户关注博客（发布源）」与关注动态查询（F-13）。
//
// 关键领域决策：关注目标是 blogs 行，不是 users 行。
//   - 本站的文章归属发布源 blogs（articles.blog_id），不是账号 users；
//   - 大量优质博客由人工策展、尚未被认领，甚至博主没有本站账号；
//   - 认领关系会因复查解除 / 转让而变化，但「这个博客」不变。
//
// 因此以 blog_id 为关注目标，可在未认领、认领人变更、博主无账号时保持一致行为；
// 「博主」在产品文案里指发布源，而不是账号。
//
// 本包只依赖 core/model；持久化由 adapter/outbound/sqlite 结构性实现 Store。
package follow

import (
	"context"
	"errors"

	"blogroam/core/model"
)

// DefaultMaxFollowing 是单用户关注上限（X-05：FOLLOW_MAX_COUNT）。
// 目的是给小内存单机一个确定的容量上界，并防止脚本无限灌关系行。
const DefaultMaxFollowing = 200

var (
	// ErrBlogNotFound 表示关注目标不存在（入口层映射 E-03-01 → 404）。
	ErrBlogNotFound = errors.New("follow: 博客不存在")
	// ErrBlogOffline 表示目标博客已下架，不允许新增关注（E-13-02 → 409）。
	// 已存在的关注关系在博客下架后保留，取消关注不受此限制。
	ErrBlogOffline = errors.New("follow: 博客已下架")
	// ErrLimitReached 表示关注数已达上限（E-13-01 → 409）。
	ErrLimitReached = errors.New("follow: 关注数量已达上限")
)

// Status 是「当前用户与某个博客」的关注状态投影（详情页按钮 / 写操作响应）。
type Status struct {
	BlogID        model.BlogID
	Following     bool
	FollowerCount int
	// Changed 仅写操作使用：true 表示本次真的插入 / 删除了关系行。
	// 重复关注 / 重复取消为 false，供入口层避免把幂等请求记成「新建」。
	Changed bool
}

// LatestArticle 是关注列表里每个博客的「最新一篇」摘要（F-13 §4）。
// 只用于列表预览，不替代关注更新流里的完整卡片。
type LatestArticle struct {
	ID          model.ArticleID
	Title       string
	URL         string
	PublishedAt int64
}

// FollowedBlog 是关注列表的一条：博客资料 + 关注时间 + 最新文章。
type FollowedBlog struct {
	Blog          model.Blog
	FollowedAt    int64
	LatestArticle *LatestArticle // 空 = 该博客暂无可展示文章（含已下架）
}

// PageQuery 是关注列表 / 关注更新流的分页参数（cursor 不透明，X-01 §1）。
type PageQuery struct {
	Cursor string
	Limit  int
	// BlogID 非空时更新流只返回该博客的文章（关注页按博主筛选）；空值表示全部。
	BlogID model.BlogID
}

// Store 是本用例的持久化契约（*sqlite.Repository 结构性实现）。
type Store interface {
	// BlogStatus 查博客是否存在及其状态；found=false 表示不存在。
	BlogStatus(ctx context.Context, id model.BlogID) (model.BlogStatus, bool, error)
	IsFollowing(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error)
	CountFollowing(ctx context.Context, userID model.UserID) (int, error)
	// Follow 幂等写入关注关系；返回是否由本次调用新插入。
	Follow(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error)
	// Unfollow 幂等删除关注关系；返回是否由本次调用删除。
	Unfollow(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error)
	FollowerCount(ctx context.Context, blogID model.BlogID) (int, error)
	// ListFollowing 返回关注列表一页（按关注时间倒序）。
	ListFollowing(ctx context.Context, userID model.UserID, q PageQuery) ([]*FollowedBlog, error)
	// FollowingArticles 返回关注更新流一页（按发布时间倒序，排除已下架源与
	// 归档博客——迁移 0014 的「不进入信息流」同样约束关注流）。
	FollowingArticles(ctx context.Context, userID model.UserID, q PageQuery) ([]*model.Article, error)
}

// Config 是用例配置；MaxFollowing ≤0 时取 DefaultMaxFollowing。
type Config struct {
	MaxFollowing int
}

// UseCase 是关注用例（组合根装配：follow.New(repo, follow.Config{...})）。
type UseCase struct {
	store Store
	max   int
}

// New 构造用例。
func New(store Store, cfg Config) *UseCase {
	max := cfg.MaxFollowing
	if max <= 0 {
		max = DefaultMaxFollowing
	}
	return &UseCase{store: store, max: max}
}

// Follow 关注一个博客（幂等）。已关注时直接返回当前状态，不重复写入；
// 只有「新增关注」才校验下架与上限。
func (uc *UseCase) Follow(ctx context.Context, userID model.UserID, blogID model.BlogID) (Status, error) {
	status, found, err := uc.store.BlogStatus(ctx, blogID)
	if err != nil {
		return Status{}, err
	}
	if !found {
		return Status{}, ErrBlogNotFound
	}

	following, err := uc.store.IsFollowing(ctx, userID, blogID)
	if err != nil {
		return Status{}, err
	}
	if following {
		// 幂等：重复关注（含博客下架后重复点击）不报错，也不占新额度。
		count, err := uc.store.FollowerCount(ctx, blogID)
		if err != nil {
			return Status{}, err
		}
		return Status{BlogID: blogID, Following: true, FollowerCount: count}, nil
	}

	if status == model.BlogStatusOffline {
		return Status{}, ErrBlogOffline
	}
	n, err := uc.store.CountFollowing(ctx, userID)
	if err != nil {
		return Status{}, err
	}
	if n >= uc.max {
		return Status{}, ErrLimitReached
	}
	inserted, err := uc.store.Follow(ctx, userID, blogID)
	if err != nil {
		return Status{}, err
	}
	count, err := uc.store.FollowerCount(ctx, blogID)
	if err != nil {
		return Status{}, err
	}
	return Status{BlogID: blogID, Following: true, FollowerCount: count, Changed: inserted}, nil
}

// Unfollow 取消关注（幂等）。即使博客已下架也允许清理关注关系；
// 目标博客不存在时返回 ErrBlogNotFound（避免对错误 URL 静默成功）。
func (uc *UseCase) Unfollow(ctx context.Context, userID model.UserID, blogID model.BlogID) (Status, error) {
	_, found, err := uc.store.BlogStatus(ctx, blogID)
	if err != nil {
		return Status{}, err
	}
	if !found {
		return Status{}, ErrBlogNotFound
	}
	removed, err := uc.store.Unfollow(ctx, userID, blogID)
	if err != nil {
		return Status{}, err
	}
	count, err := uc.store.FollowerCount(ctx, blogID)
	if err != nil {
		return Status{}, err
	}
	return Status{BlogID: blogID, Following: false, FollowerCount: count, Changed: removed}, nil
}

// Status 返回当前用户对某博客的关注状态；博客不存在返回 ErrBlogNotFound。
func (uc *UseCase) Status(ctx context.Context, userID model.UserID, blogID model.BlogID) (Status, error) {
	_, found, err := uc.store.BlogStatus(ctx, blogID)
	if err != nil {
		return Status{}, err
	}
	if !found {
		return Status{}, ErrBlogNotFound
	}
	following, err := uc.store.IsFollowing(ctx, userID, blogID)
	if err != nil {
		return Status{}, err
	}
	count, err := uc.store.FollowerCount(ctx, blogID)
	if err != nil {
		return Status{}, err
	}
	return Status{BlogID: blogID, Following: following, FollowerCount: count}, nil
}

// List 返回关注列表一页与关注总数。offline 博客保留在列表里（便于用户知道
// 它已下架并取消关注），但不展示最新文章。
func (uc *UseCase) List(ctx context.Context, userID model.UserID, q PageQuery) ([]*FollowedBlog, int, error) {
	items, err := uc.store.ListFollowing(ctx, userID, q)
	if err != nil {
		return nil, 0, err
	}
	for _, it := range items {
		if it.Blog.Status == model.BlogStatusOffline {
			it.LatestArticle = nil
		}
	}
	total, err := uc.store.CountFollowing(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// Updates 返回关注更新流一页：被关注博客的文章，按发布时间倒序。
// 口径见 F-13 §4 / §8：不设 30 天窗口（F-01 的窗口不适用于用户主动关注），
// 排除 offline 源，abnormal 源的历史文章保留（短暂抓取失败不清空用户已关注内容）。
func (uc *UseCase) Updates(ctx context.Context, userID model.UserID, q PageQuery) ([]*model.Article, error) {
	return uc.store.FollowingArticles(ctx, userID, q)
}
