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

// ChallengeReader 读取某条博客在认领链路上用过的验证码（F-05 / F-10）。
// 抓取侧用它把「为验证归属而发的文章」挡在正文流之外：这类标题会一直留在
// feed 里（认领后定期复查要求验证信息不删），若照常入库就会永久占住首页。
//
// 返回该 blog 的全部历史值，不按 status 收窄：凭证一次性、不挪作他用（C-10），
// 终态记录里的值同样只可能出现在验证文章里。
type ChallengeReader interface {
	ListChallenges(ctx context.Context, blogID string) ([]string, error)
}
