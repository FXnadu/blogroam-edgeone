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

// SessionScope 标记会话是**从哪个登录入口签发**的（2026-11-15 前后台入口隔离）。
// 账号表、会话表、认证端点仍然只有一套，共用同一个数据库；scope 只区分入口，
// 不另建账号体系：
//
//	ScopeReader  面向读者的前台 /login 签发；管理员账号不能取到这种会话。
//	ScopeConsole 管理后台 /admin/login 签发；非管理员账号不能取到这种会话。
//
// 所有 /api/v1/admin/* 端点同时要求 role=admin 与 ScopeConsole，因此读者入口
// 签发的会话即使 role 是 admin 也拿不到后台数据。
type SessionScope string

const (
	ScopeReader  SessionScope = "reader"
	ScopeConsole SessionScope = "console"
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

	// Scope 是该会话的签发入口（reader / console）。零值不是合法值：由
	// account.NormalizeScope 统一收敛为 ScopeReader，避免构造 Principal 时
	// 漏填而意外获得后台权限。管理端在 role=admin 之外还要校验它。
	Scope SessionScope

	// AvatarURL 是账号头像的外链地址（F-04 v0.9）。只存用户自己填写或 GitHub
	// 返回的图片 URL，本站不存图片文件；空串表示没有头像，前端回落昵称首字。
	// 新增字段不参与鉴权判定。
	AvatarURL string

	// HasGitHub / HasEmail 标记该账号已绑定的登录方式（F-04 v0.2 登录态绑定）。
	// 由 IdentityProvider 从 users 行读出；零值 false 表示未绑定，供账号页
	// 决定是否展示「绑定 GitHub / 绑定邮箱」入口。新增字段不参与鉴权判定。
	HasGitHub bool
	HasEmail  bool

	// HasPassword 标记该账号已设置密码（F-04 v0.6 密码登录）。密码不是账号
	// 身份、不参与唯一性判定，只是已绑定邮箱账号的附加登录凭证；零值 false
	// 表示未设置，供账号页决定展示「设置 / 修改密码」入口。
	HasPassword bool

	// DeletionScheduledAt 是待执行注销的时间（unix 秒 UTC，F-04 v0.13 冷静期）。
	// 0 表示没有待执行的注销；非零时账号仍 active，只是进入冷静期，到期由后台
	// 循环真正匿名化。该字段不参与鉴权，仅供账号页展示状态与取消入口。
	DeletionScheduledAt int64
}
