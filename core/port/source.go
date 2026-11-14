package port

import (
	"context"
	"time"

	"blogroam/core/model"
)

// IconStore 是博客站点图标的持久化端口（可选能力；sqlite.Repository 实现）。
// 与 SourceRepository 分开，避免健康状态机等用例被迫依赖图标字段。
type IconStore interface {
	SaveIcon(ctx context.Context, id model.SourceID, iconURL string) error
}

// SourceRepository 是抓取调度与源健康状态机的持久化端口
// （ingest / health 用例依赖；结构 §6）。
type SourceRepository interface {
	ListDue(ctx context.Context, now time.Time, limit int) ([]*model.Source, error)
	Save(ctx context.Context, s *model.Source) error
	MarkFailure(ctx context.Context, id model.SourceID, reason error) error
}
