package model

// Role 是 users.role 枚举（X-02 C-02）。管理员后台复用同一套账号与 role 标记，
// 不另建账号体系（F-7.4 / 需求第 8 节第 4 项）。
type Role string

const (
	RoleBlogger Role = "blogger"
	RoleAdmin   Role = "admin"
)

// AccountStatus 是 users.status 枚举（X-02 C-02）。
type AccountStatus string

const (
	AccountActive   AccountStatus = "active"
	AccountDisabled AccountStatus = "disabled"
)

// Principal 是已认证身份（account 登录、claim 归属、submission 提交者、admin role 共用，§4.1）。
// v1 读者匿名：Principal 只出现在需要登录的路径。
// Email 仅用于登录与通知，不对外展示、不进日志明文（需求 4.5 / X-03 §5）。
type Principal struct {
	ID          UserID
	DisplayName string
	Email       string // 小写归一；可空（纯 GitHub 账号）
	Role        Role
	Status      AccountStatus

	// HasGitHub / HasEmail 标记该账号已绑定的登录方式（F-04 v0.2 登录态绑定）。
	// 由 IdentityProvider 从 users 行读出；零值 false 表示未绑定，供账号页
	// 决定是否展示「绑定 GitHub / 绑定邮箱」入口。新增字段不参与鉴权判定。
	HasGitHub bool
	HasEmail  bool
}
