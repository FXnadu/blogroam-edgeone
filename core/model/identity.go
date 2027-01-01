package model

// Identity 是去账号后的调用方身份（v0.3）：无账号、无 session、无 role。
// Email 小写归一，是认领/入驻归属的唯一凭据；IsAdmin 由入口层依据
// ADMIN_EMAILS 白名单 + purpose=admin 一次性令牌判定后传入。
// 它取代原 Principal（账号体系），字段仅保留鉴权真正需要的两项。
type Identity struct {
	Email   string
	IsAdmin bool
}

// TokenPurpose 是邮箱一次性令牌的用途（v0.3）。三类严格隔离，不可串用：
// 服务端按 purpose 校验，防止「编辑链接」被拿去换后台凭证。
type TokenPurpose string

const (
	PurposeVerifyEmail TokenPurpose = "verify_email" // 入驻 / 认领发起时验证邮箱
	PurposeEditBlog    TokenPurpose = "edit_blog"    // 已认领博主改 feed / 资料（绑定 blog_id）
	PurposeAdmin       TokenPurpose = "admin"        // 进后台（仅 ADMIN_EMAILS 白名单）
)

// ValidPurpose 报告该值是否为已登记的用途。
func ValidPurpose(p TokenPurpose) bool {
	switch p {
	case PurposeVerifyEmail, PurposeEditBlog, PurposeAdmin:
		return true
	}
	return false
}

// EmailToken 是 email_tokens 表在 core 与 port 之间的只读投影。
// TokenHash 是 SHA-256 十六进制；明文只在邮件链接里出现一次，不落库、不进日志。
type EmailToken struct {
	ID         string
	TokenHash  string
	Email      string
	Purpose    TokenPurpose
	BlogID     string
	RedirectTo string
	CreatedAt  int64
	ExpiresAt  int64
}
