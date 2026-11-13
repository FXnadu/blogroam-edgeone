package port

import (
	"context"

	"blogroam/core/model"
)

// IdentityProvider 是身份端口：业务不直接读 sessions 表（结构 §3）。
// v1 匿名可读；未来读者也要账号时只换实现，用例不动。
type IdentityProvider interface {
	Authenticate(ctx context.Context, token string) (*model.Principal, error)
}
