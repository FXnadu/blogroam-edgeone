// Package feed 承载信息流查询：近 30 天、发布时间倒序、只取正常源（F-01）。
// 查询语义（时间窗、按天分组、每页条数收敛）由读 API 层与 repository 落地（T-3.1）；
// 本用例是 HTTP 入口到 ArticleReader 端口之间最薄的一层（结构 §7：feed.New(repo)）。
package feed

import (
	"context"

	"blogroam/core/model"
	"blogroam/core/port"
)

// UseCase 是信息流查询用例。
type UseCase struct {
	reader port.ArticleReader
}

// New 构造用例。
func New(reader port.ArticleReader) *UseCase {
	return &UseCase{reader: reader}
}

// List 返回信息流一页。分组（day_group）、next_cursor 编码属展示层（F-01 §6），
// 由 inbound/http 完成；本层只保证查询参数透传与结果投影。
func (uc *UseCase) List(ctx context.Context, q port.FeedQuery) ([]*model.Article, error) {
	return uc.reader.Feed(ctx, q)
}
