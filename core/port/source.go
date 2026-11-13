package port

import (
	"context"
	"time"

	"blogroam/core/model"
)

// SourceRepository 是抓取调度与源健康状态机的持久化端口
// （ingest / health 用例依赖；结构 §6）。
type SourceRepository interface {
	ListDue(ctx context.Context, now time.Time, limit int) ([]*model.Source, error)
	Save(ctx context.Context, s *model.Source) error
	MarkFailure(ctx context.Context, id model.SourceID, reason error) error
}
