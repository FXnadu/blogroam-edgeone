package port

import (
	"context"

	"blogroam/core/model"
)

// OwnershipPolicy 是归属与权限的集中判定端口（结构 §3 / §6）。
// v1 由 SingleOwnerPolicy 实现强制「同一博客仅一个认领人」（F-4.4）；
// 未来放开多人协作只替换实现，不动 usecase 与 schema 主流程。
// 判定不散落在 handler；唯一性最终由 C-09 部分唯一索引兜底。
type OwnershipPolicy interface {
	CanClaim(ctx context.Context, blogID string, p *model.Principal) (bool, error)
}
