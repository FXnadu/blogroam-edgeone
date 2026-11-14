package search

import (
	"context"

	"blogroam/core/model"
	"blogroam/core/port"
)

// Package search 承载标题搜索与 tag 精确筛选（F-02 / T-3.3，B 实现）。
//
// 边界与口径：
//   - 标题子串匹配（LIKE 前导通配符用不上索引，选型 2.7），性能靠
//     近 1 年时间裁剪（since 恒参与、客户端不可覆盖）+ 结果上限 +
//     关键词最短长度 + 接口限流（X-01 §3）；
//   - tag 原样精确匹配，不归一（F-2.5）；
//   - LIKE 通配符转义与参数化在 repository 侧落地（E-02-03）；
//   - total_capped 由 Store 的探测方法提供（F-02 §6：不返回精确总数）。

// Store 是本用例的持久化契约（adapter/outbound/sqlite 的 Repository
// 结构性实现：Search 即 port.ArticleReader.Search，SearchResultCapped
// 是本用例追加的探测方法——§4.1「查询契约随用例」）。
type Store interface {
	Search(ctx context.Context, q port.SearchQuery) ([]*model.Article, error)
	// SearchResultCapped 报告结果集是否触及上限（total_capped）。
	SearchResultCapped(ctx context.Context, q port.SearchQuery) (bool, error)
}

// UseCase 是搜索用例（组合根装配：search.New(repo)）。
type UseCase struct {
	store Store
}

// New 构造用例。
func New(store Store) *UseCase {
	return &UseCase{store: store}
}

// Result 是一次搜索的完整结果（items + 是否触及上限）。
type Result struct {
	Articles []*model.Article
	Capped   bool
}

// Search 执行一次查询：q 已由入口层 trim 与校验长度（X-01 §3：2–50）。
func (uc *UseCase) Search(ctx context.Context, q port.SearchQuery) (*Result, error) {
	items, err := uc.store.Search(ctx, q)
	if err != nil {
		return nil, err
	}
	capped, err := uc.store.SearchResultCapped(ctx, q)
	if err != nil {
		return nil, err
	}
	return &Result{Articles: items, Capped: capped}, nil
}
