package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"blogroam/core/model"
	"blogroam/core/port"
)

// ---- 领域类型（能力专属，不放 core/model）----

// Principal 是已认证身份的别名（与 core/model.Principal 完全互通），
// 供本包使用方直接引用；放进 request context 后由入口层 ProvidePrincipal 读取。
type Principal = model.Principal

// User 是 users 表在本能力内的视图。
type User struct {
	ID          model.UserID
	DisplayName string
	Email       string
	AvatarURL   string // 外链头像；空串 = 用昵称首字（F-04 v0.9）
	Role        model.Role
	Status      model.AccountStatus
	HasGitHub   bool // 已绑定 GitHub（F-04 v0.2）
	HasEmail    bool // 已绑定邮箱（F-04 v0.2）
	HasPassword bool // 已设置密码（F-04 v0.6）；哈希本身不经本视图流转

	// DeletionScheduledAt 是待执行注销的时间（unix 秒 UTC，F-04 v0.13 冷静期）。
	// 0 表示没有待执行的注销；非零时账号仍 active，只是进入冷静期。
	DeletionScheduledAt int64
}

// Session 是一条待写入的会话记录；ID 由 Store 生成（用例不依赖 idgen）。
// TokenHash 只存哈希，明文只在 cookie 里出现一次（X-04 S-02）。
// Scope 是签发入口（reader / console），与凭证里的 Scope 一致，见 0008。
type Session struct {
	ID        string
	UserID    model.UserID
	TokenHash string
	CreatedAt int64
	ExpiresAt int64
	Scope     model.SessionScope
}

// OAuthState 是 oauth_states 表在本能力内的视图；Verifier 明文，仅此一处。
// Scope 随一次性 state 持久化：回调时从 state 读，客户端不能在回调阶段
// 把 reader 凭证改成 console 凭证（反之亦然）。
type OAuthState struct {
	StateHash  string
	Verifier   string
	RedirectTo string
	CreatedAt  int64
	ExpiresAt  int64
	Scope      model.SessionScope
}

// MagicLink 是 magic_links 表在本能力内的视图。Scope 与 OAuthState 同理，
// 随验证码凭证持久化，验证时不受请求体影响。
type MagicLink struct {
	TokenHash  string
	Email      string
	RedirectTo string
	CreatedAt  int64
	ExpiresAt  int64
	Scope      model.SessionScope
}

// GitHubIdentity 是 GitHub /user 返回的身份（客户端归一化后交给用例）。
type GitHubIdentity struct {
	ID        string // github numeric id（字符串化，入库去空格）
	Login     string // 用作 display_name
	Email     string // 主邮箱（小写归一，可空）
	AvatarURL string // GitHub 头像外链（F-04 v0.9，可空）
}

// ConsumeResult 是一次性凭证条件更新的结果，供用例映射 E-04-xx。
type ConsumeResult int

const (
	ConsumeOK ConsumeResult = iota
	ConsumeNotFound
	ConsumeReplayed // 已消费（重放）
	ConsumeExpired
)

// ---- 错误哨兵（入口层据此映射 E-04-01..E-04-12）----

var (
	ErrInvalidEmail       = errors.New("account: invalid email")        // E-04-05
	ErrOAuthStateInvalid  = errors.New("account: oauth state invalid")  // E-04-01
	ErrOAuthStateReplay   = errors.New("account: oauth state replay")   // E-04-02
	ErrOAuthRejected      = errors.New("account: oauth rejected")       // E-04-03（GitHub 明确拒绝 / code 失效）
	ErrOAuthUnavailable   = errors.New("account: oauth unavailable")    // E-04-04（网络 / 超时 / 限流）
	ErrOAuthNotConfigured = errors.New("account: oauth not configured") // 凭据缺失（/start 明确报错而非 panic）
	ErrMagicTokenReplay   = errors.New("account: magic token replay")   // E-04-08
	ErrMagicTokenExpired  = errors.New("account: magic token expired")  // E-04-09
	ErrMagicTokenInvalid  = errors.New("account: magic token invalid")  // E-04-08（伪造 / 不存在）
	ErrUnauthenticated    = errors.New("account: unauthenticated")      // E-04-10

	// F-04 v0.2 登录态绑定 / P0 身份冲突修复。
	ErrIdentityConflict = errors.New("account: identity conflict") // E-04-16：GitHub 主邮箱已属于另一账号
	ErrBindConflict     = errors.New("account: bind conflict")     // E-04-16：目标身份已被另一账号占用
	ErrBindAlready      = errors.New("account: already bound")     // E-04-17：当前账号已绑定该方式
	ErrBindForbidden    = errors.New("account: bind forbidden")    // E-04-10：未登录 / 会话与凭证不匹配

	// F-04 v0.6 密码登录（2026-11-15 用户裁决：登录不能只靠邮箱收信）。
	// ErrPasswordLogin 对外**不区分**账号不存在 / 未设密码 / 密码错误三种
	// 情形（401 统一文案），并在用例层用一次哑哈希比较抹平时序差，防枚举。
	ErrPasswordLogin = errors.New("account: password login failed")  // E-04-18
	ErrPasswordWeak  = errors.New("account: password weak")          // E-04-19：长度 / 形态不达标
	ErrPasswordWrong = errors.New("account: current password wrong") // E-04-20：改密时旧密码校验失败

	// F-04 v0.7 账号资料：昵称由用户自填（首字即头像），空 / 超长 / 含控制字符拒绝。
	ErrDisplayNameInvalid = errors.New("account: display name invalid") // E-04-21

	// 2026-11-15 前后台入口隔离：账号共用一份数据库，但管理员不能在前台登录、
	// 普通账号不能从后台入口登录。两个错误分开，前台文案不提后台（零提及）。
	ErrReaderScopeForbidden  = errors.New("account: admin cannot sign in from reader entry")      // E-04-22
	ErrConsoleScopeForbidden = errors.New("account: non-admin cannot sign in from console entry") // E-04-23

	// F-04 v0.12 自助注销（2026-11-16 用户裁决：用户要注销就注销，即时生效）。
	// ErrDeleteUnconfirmed 是唯一的请求体防线（confirm != true）；ErrLastAdmin
	// 保护站点后台不被自我锁死：最后一个 active 管理员不能自助注销。
	ErrDeleteUnconfirmed = errors.New("account: delete unconfirmed") // E-04-25
	ErrLastAdmin         = errors.New("account: last active admin")  // E-04-26
)

// ---- 端口 ----

// Store 是认证持久化的窄视图（adapter/outbound/sqlite 结构性满足）。
// 所有时间由用例传入（unix 秒 UTC），Store 不持有额外时钟。
type Store interface {
	CreateOAuthState(ctx context.Context, s *OAuthState) error
	ConsumeOAuthState(ctx context.Context, stateHash string, now int64) (*OAuthState, ConsumeResult, error)
	CreateMagicLink(ctx context.Context, m *MagicLink) error
	ConsumeMagicLink(ctx context.Context, tokenHash string, now int64) (*MagicLink, ConsumeResult, error)
	// ConsumeMagicLinkByCode 按「邮箱 + 6 位验证码」消费凭证（F-04 v0.4）。
	// code 是明文输入；实现内部逐条比对未消费凭证的派生码（CodeOfTokenHash），
	// 命中后与 ConsumeMagicLink 同样条件更新（用后即焚），链接与验证码同时作废。
	ConsumeMagicLinkByCode(ctx context.Context, email, code string, now int64) (*MagicLink, ConsumeResult, error)
	EnsureUserByGitHub(ctx context.Context, githubID, displayName, email string, now int64) (*User, error)
	EnsureUserByEmail(ctx context.Context, email, displayName string, now int64) (*User, error)
	// BindGitHub / BindEmail 在登录态把第二种身份补到**当前** users 行（F-04 v0.2）。
	// 目标身份被占用返回 ErrBindConflict；当前账号已有该身份返回 ErrBindAlready。
	BindGitHub(ctx context.Context, userID model.UserID, githubID string, now int64) (*User, error)
	BindEmail(ctx context.Context, userID model.UserID, email string, now int64) (*User, error)
	// ChangeEmail 覆盖当前账号的邮箱（F-04 v0.11 换绑）：与 BindEmail 的区别
	// 是允许已有邮箱被替换。目标邮箱被其它账号占用返回 ErrBindConflict，
	// 账号不存在返回 ErrBindForbidden。
	ChangeEmail(ctx context.Context, userID model.UserID, email string, now int64) (*User, error)
	// ---- F-04 v0.6 密码凭证 ----
	// LookupCredentialByEmail 返回邮箱账号与其密码哈希；账号不存在 user 为
	// nil，未设密码哈希为空串。哈希只在本包与 Store 之间流转，绝不入日志。
	LookupCredentialByEmail(ctx context.Context, email string) (*User, string, error)
	// PasswordHashOf 取当前账号的密码哈希（空串 = 未设置；账号不存在返回
	// ErrBindForbidden，与绑定入口同口径）。
	PasswordHashOf(ctx context.Context, userID model.UserID) (string, error)
	// SetPasswordHash 覆盖写入新密码哈希；账号不存在返回 ErrBindForbidden。
	// 不动 last_login_at（设置密码不是登录）。
	SetPasswordHash(ctx context.Context, userID model.UserID, passwordHash string) error
	// TouchLastLogin 只更新 last_login_at（密码登录路径；GitHub / 邮箱登录
	// 在 Ensure 内更新）。账号不存在返回 ErrBindForbidden。
	TouchLastLogin(ctx context.Context, userID model.UserID, now int64) error
	// UpdateDisplayName 覆盖昵称（F-04 v0.7）；账号不存在返回 ErrBindForbidden。
	UpdateDisplayName(ctx context.Context, userID model.UserID, displayName string) error
	// SetAvatarIfEmpty 仅在当前头像为空时写入（F-04 v0.9 GitHub 头像补位，
	// 不覆盖已有地址；v0.10 起不再接受用户手动填写）。账号不存在返回 ErrBindForbidden。
	SetAvatarIfEmpty(ctx context.Context, userID model.UserID, avatarURL string) error
	CreateSession(ctx context.Context, s *Session) error
	PrincipalByToken(ctx context.Context, tokenHash string, now int64) (*Principal, error)
	RevokeSession(ctx context.Context, tokenHash string, now int64) (bool, error)
	// DeleteAccountData 是销户的**关键事务边界**（F-04 v0.12 / UC-04-18）：
	// 单个事务内删除 sessions / magic_links / notifications / notification_outbox、
	// 把未终态 claims 置 revoked 并覆盖 challenge 明文、清 submissions.contact，
	// 最后把 users 行匿名化（status=disabled、role=blogger、清 github_id /
	// password_hash / avatar_url、邮箱改 closed-<id>@example.invalid 占位）。
	// 跨表清理是账号生命周期终点的副作用，口径与 deploy/production/
	// close-account.py 完全一致（运维代删通道），不要单侧改。
	// email 取当前账号邮箱（可空，用于 magic_links / outbox 的收件人匹配）。
	// 账号不存在或已注销返回 ErrBindForbidden；注销最后一个 active
	// 管理员返回 ErrLastAdmin。
	DeleteAccountData(ctx context.Context, userID model.UserID, email string, now int64) error

	// ---- F-04 v0.13 注销冷静期 ----
	// ScheduleAccountDeletion 把 users.deletion_scheduled_at 设为指定时间戳。
	// 账号仍 active，冷静期内可正常使用；到期由 ExecuteScheduledDeletions
	// 调用 DeleteAccountData 真正匿名化。账号不存在返回 ErrBindForbidden。
	ScheduleAccountDeletion(ctx context.Context, userID model.UserID, scheduledAt int64) error
	// CancelAccountDeletion 把 deletion_scheduled_at 置 NULL，取消待执行注销。
	// 账号不存在返回 ErrBindForbidden。
	CancelAccountDeletion(ctx context.Context, userID model.UserID) error
	// ListScheduledDeletionsDue 返回所有 deletion_scheduled_at <= now 且
	// status='active' 的账号（含 id 与 email），供后台循环逐个执行真正注销。
	// email 用于 DeleteAccountData 清理 magic_links / notification_outbox。
	ListScheduledDeletionsDue(ctx context.Context, now int64) ([]*User, error)
}

// GitHubClient 是 GitHub OAuth 外呼的窄视图（adapter/outbound/oauth 结构性满足）。
// Exchange 的失败应用 ErrOAuthRejected / ErrOAuthUnavailable 包装，便于用例
// 区分 E-04-03 与 E-04-04；实现不得记录 token 明文。
type GitHubClient interface {
	Configured() bool
	AuthURL(state, codeChallenge string) string
	Exchange(ctx context.Context, code, verifier string) (*GitHubIdentity, error)
}

// ---- 配置 ----

// Config 是登录链路的运行参数（组合根从 platform/config 装配）。
type Config struct {
	MagicLinkTTL   time.Duration // X-05 MAGIC_LINK_TTL = 15m
	OAuthStateTTL  time.Duration // X-05 OAUTH_STATE_TTL = 10m
	SessionTTLDays int           // X-05 SESSION_TTL_DAYS = 30
	CookieSecure   bool          // X-04 S-03；生产 true，本地 http 可关（COOKIE_SECURE）
	PublicBaseURL  string        // 魔法链接绝对 URL 前缀；空 = 只放相对路径
}

const (
	DefaultMagicLinkTTL   = 15 * time.Minute
	DefaultOAuthStateTTL  = 10 * time.Minute
	DefaultSessionTTLDays = 30
	verifyPath            = "/api/v1/auth/magic-link/verify"
	maxDisplayNameRunes   = 40 // X-01 §3 display_name ≤ 40

	// bindRedirectPrefix 是**服务端内部**绑定意图的编码前缀，写进
	// oauth_states.redirect_to / magic_links.redirect_to（零迁移，见 F-04 §6）。
	// 公开登录入口的 sanitizeRedirect 白名单不含 /account/bind/*，因此外部
	// 无法通过 POST /auth/magic-link 或 GET /auth/github/start 伪造绑定凭证；
	// 只有本包在已认证会话下发起的 Start/Request 才会写入该前缀。
	bindRedirectPrefix = "/account/bind/"
	accountPath        = "/account"
)

// NormalizeScope 把任意输入收敛成合法入口：除 console 外一律 reader。
// 旧会话 / 旧凭证 / 测试里漏填的零值都按 reader 处理——宁可失去后台权限，
// 也不能因为一个空值意外放行管理端。
func NormalizeScope(scope model.SessionScope) model.SessionScope {
	if scope == model.ScopeConsole {
		return model.ScopeConsole
	}
	return model.ScopeReader
}

// bindRedirect 生成只能由服务端写入的绑定凭证落点。
func bindRedirect(kind, userID string) string {
	return bindRedirectPrefix + kind + "/" + userID
}

// parseBindRedirect 解析服务端生成的绑定凭证；格式不符一律视为普通登录凭证。
func parseBindRedirect(raw string) (kind, userID string, ok bool) {
	if !strings.HasPrefix(raw, bindRedirectPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(raw, bindRedirectPrefix)
	i := strings.IndexByte(rest, '/')
	if i <= 0 {
		return "", "", false
	}
	kind, userID = rest[:i], rest[i+1:]
	if (kind != "github" && kind != "email" && kind != "email_change") || !validUserID(userID) {
		return "", "", false
	}
	return kind, userID, true
}

// validUserID 约束服务端写入的 user_id 片段：只允许字母数字与 - / _。
// 生产 ID 是 ULID，但运维导入或未来换 ID 方案也可能带连字符；这里不硬编码
// ULID 字符集，只排除路径分隔符、控制字符与超长串（user_id 仅用于与当前
// 会话 ID 做字符串比较，不拼进 SQL）。
func validUserID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') ||
			(r >= 'a' && r <= 'z') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// bindIntent 区分「普通凭证 / 合法绑定凭证 / 畸形绑定凭证」三态。
// 畸形凭证必须**明确拒绝**，绝不能静默降级为普通登录——否则会意外给
// 当前访问者签发一个会话（安全边界失效）。
func bindIntent(raw string) (kind, userID string, isBind, valid bool) {
	if !strings.HasPrefix(raw, bindRedirectPrefix) {
		return "", "", false, true
	}
	kind, userID, ok := parseBindRedirect(raw)
	return kind, userID, true, ok
}

// bindSuccessPath 是绑定成功后的站内落点（服务端常量拼接，不经公开白名单）。
func bindSuccessPath(kind string) string {
	return accountPath + "?bind=" + kind + "&ok=1"
}

// ---- 用例 ----

// UseCase 是登录 / 会话用例（组合根装配）。
type UseCase struct {
	store  Store
	github GitHubClient
	outbox port.OutboxWriter
	clock  port.Clock
	cfg    Config
}

// New 构造 account.UseCase；缺省 TTL / 天数取 X-05 默认值。
func New(store Store, github GitHubClient, outbox port.OutboxWriter, clock port.Clock, cfg Config) *UseCase {
	if cfg.MagicLinkTTL <= 0 {
		cfg.MagicLinkTTL = DefaultMagicLinkTTL
	}
	if cfg.OAuthStateTTL <= 0 {
		cfg.OAuthStateTTL = DefaultOAuthStateTTL
	}
	if cfg.SessionTTLDays <= 0 {
		cfg.SessionTTLDays = DefaultSessionTTLDays
	}
	cfg.PublicBaseURL = strings.TrimRight(cfg.PublicBaseURL, "/")
	return &UseCase{store: store, github: github, outbox: outbox, clock: clock, cfg: cfg}
}

// CookieSecure 供 HTTP 入口层设置 session cookie 的 Secure 属性
// （Deps 只暴露用例一个字段，避免为单属性再加注入项）。
func (uc *UseCase) CookieSecure() bool { return uc.cfg.CookieSecure }

// SessionMaxAge 返回 cookie Max-Age（秒）。
func (uc *UseCase) SessionMaxAge() int { return uc.cfg.SessionTTLDays * 24 * 3600 }

// LoginResult 是一次成功登录的出参；Token 是 session 明文，仅在此处出现一次，
// 由入口层写入 cookie 后立即丢弃，不进日志、不入库明文。
type LoginResult struct {
	Token      string
	ExpiresAt  int64
	RedirectTo string
	Principal  *Principal

	// BindOnly=true 表示这次是一次**绑定**而非登录：不建会话、不下发 cookie，
	// 入口层只需按 RedirectTo 重定向（F-04 v0.2）。BoundKind 为 github / email。
	BindOnly  bool
	BoundKind string
}

// ---- GitHub OAuth ----

// GitHubStart 是读者入口的便捷包装（scope=reader）；后台入口用 GitHubStartFor。
// 凭据缺失时返回 ErrOAuthNotConfigured（明确错误，不 panic）。
func (uc *UseCase) GitHubStart(ctx context.Context, redirectTo string) (string, error) {
	return uc.GitHubStartFor(ctx, redirectTo, model.ScopeReader)
}

// GitHubStartFor 按入口净化落点，并把 scope 写进一次性 state。scope 只在
// 发起授权时由服务端决定；回调阶段从 state 读回，客户端无法改写入口。
func (uc *UseCase) GitHubStartFor(ctx context.Context, redirectTo string, scope model.SessionScope) (string, error) {
	scope = NormalizeScope(scope)
	clean, rejected := sanitizeRedirectFor(redirectTo, scope)
	if rejected {
		warn(ctx, "auth_redirect_rejected", "redirect_rejected")
	}
	return uc.startOAuth(ctx, clean, scope)
}

// startOAuth 是 GitHub 授权起点的公共尾部：生成 state + PKCE verifier →
// 持久化 state（只存哈希）→ 返回授权页地址。redirectTo 必须已由调用方
// 净化（公开入口）或由服务端构造（绑定入口），本函数不再做白名单判定。
func (uc *UseCase) startOAuth(ctx context.Context, redirectTo string, scope model.SessionScope) (string, error) {
	if uc.github == nil || !uc.github.Configured() {
		return "", ErrOAuthNotConfigured
	}
	state, stateHash, err := newSecret()
	if err != nil {
		return "", err
	}
	verifier, _, err := newSecret()
	if err != nil {
		return "", err
	}
	now := uc.clock.Now().Unix()
	if err := uc.store.CreateOAuthState(ctx, &OAuthState{
		StateHash:  stateHash,
		Verifier:   verifier,
		RedirectTo: redirectTo,
		CreatedAt:  now,
		ExpiresAt:  now + int64(uc.cfg.OAuthStateTTL.Seconds()),
		Scope:      NormalizeScope(scope),
	}); err != nil {
		return "", fmt.Errorf("account: persist oauth state: %w", err)
	}
	// state 与 challenge 明文只在返回的 URL 里出现一次；state_hash 入库。
	return uc.github.AuthURL(state, pkceChallenge(verifier)), nil
}

// GitHubCallback 是普通登录入口（无登录态上下文）；保留原签名供既有调用方与
// 单测使用。带绑定意图的 state 在无 actor 时一律被拒绝，见 GitHubCallbackFor。
func (uc *UseCase) GitHubCallback(ctx context.Context, code, state string) (*LoginResult, error) {
	return uc.GitHubCallbackFor(ctx, code, state, "")
}

// GitHubCallbackFor 校验 state（一次性）→ 换 token → 取身份 → 建/取账号 → 建会话。
// state 校验通过后才向 GitHub 发起 token 交换（UC-04-05）。
// actorID 是当前会话的 user_id（空 = 未登录）：仅当 state 带服务端绑定意图时
// 用于比对，普通登录流程不受影响（F-04 v0.2）。
func (uc *UseCase) GitHubCallbackFor(ctx context.Context, code, state, actorID string) (*LoginResult, error) {
	if code == "" || state == "" {
		warn(ctx, "auth_oauth_state_mismatch", "oauth_state_mismatch")
		return nil, ErrOAuthStateInvalid
	}
	now := uc.clock.Now().Unix()
	st, res, err := uc.store.ConsumeOAuthState(ctx, hashOf(state), now)
	if err != nil {
		return nil, fmt.Errorf("account: consume oauth state: %w", err)
	}
	switch res {
	case ConsumeReplayed:
		warn(ctx, "auth_oauth_state_replay", "oauth_state_replay")
		return nil, ErrOAuthStateReplay
	case ConsumeExpired:
		warn(ctx, "auth_oauth_state_expired", "oauth_state_expired")
		return nil, ErrOAuthStateInvalid
	case ConsumeNotFound:
		warn(ctx, "auth_oauth_state_mismatch", "oauth_state_mismatch")
		return nil, ErrOAuthStateInvalid
	}
	if st == nil {
		return nil, ErrOAuthStateInvalid
	}
	// 服务端生成的绑定意图：走绑定分支，不建会话、不下发 cookie。
	// 带前缀但格式不合法 → 明确拒绝，绝不降级成普通登录。
	if kind, targetUser, isBind, valid := bindIntent(st.RedirectTo); isBind {
		if !valid {
			warn(ctx, "auth_bind_credential_invalid", "bind_credential_invalid")
			return nil, ErrBindForbidden
		}
		return uc.completeGitHubBind(ctx, code, st, actorID, kind, targetUser)
	}
	if uc.github == nil || !uc.github.Configured() {
		return nil, ErrOAuthNotConfigured
	}
	id, err := uc.github.Exchange(ctx, code, st.Verifier)
	if err != nil {
		if errors.Is(err, ErrOAuthRejected) {
			warn(ctx, "auth_oauth_rejected", "oauth_rejected")
			return nil, ErrOAuthRejected
		}
		slog.ErrorContext(ctx, "auth_oauth_unavailable", "feature", "F-04", "auth", "oauth_unavailable")
		return nil, ErrOAuthUnavailable
	}
	ghID := strings.TrimSpace(id.ID)
	if ghID == "" {
		return nil, ErrOAuthRejected
	}
	user, err := uc.store.EnsureUserByGitHub(ctx, ghID, clampName(id.Login), normalizeEmail(id.Email), now)
	if err != nil {
		return nil, fmt.Errorf("account: ensure github user: %w", err)
	}
	// F-04 v0.9：空头像账号用 GitHub 头像补默认值；用户填过的地址不覆盖。
	uc.adoptGitHubAvatar(ctx, user, id.AvatarURL)
	return uc.issueSession(ctx, user, st.RedirectTo, st.Scope)
}

// ---- 邮箱魔法链接 ----

// RequestMagicLink 校验邮箱 → 写 magic_links → 入 outbox → 立即返回。
// 无论邮箱是否已有账号都返回同样的结果（防枚举，E-04-06）；outbox 写失败
// 不阻塞申请（E-04-07 / UC-04-08），仅记日志且日志不含邮箱明文。
func (uc *UseCase) RequestMagicLink(ctx context.Context, rawEmail, redirectTo string) error {
	return uc.RequestMagicLinkFor(ctx, rawEmail, redirectTo, model.ScopeReader)
}

// RequestMagicLinkFor 与 GitHubStartFor 同理：scope 写进一次性凭证，验证
// 验证码时从凭证读回，请求体无法把 reader 凭证升级成 console 凭证。
func (uc *UseCase) RequestMagicLinkFor(ctx context.Context, rawEmail, redirectTo string, scope model.SessionScope) error {
	email := normalizeEmail(rawEmail)
	if !validEmail(email) {
		return ErrInvalidEmail
	}
	scope = NormalizeScope(scope)
	clean, rejected := sanitizeRedirectFor(redirectTo, scope)
	if rejected {
		warn(ctx, "auth_redirect_rejected", "redirect_rejected")
	}
	return uc.issueMagicLink(ctx, email, clean, scope)
}

// RequestEmailBind 在**已登录**会话下申请把邮箱绑定为第二种登录方式。
// redirect_to 由服务端写入绑定意图前缀，不经公开白名单（F-04 v0.2）；
// 验证链接时 VerifyMagicLinkFor 会要求同一个会话在场，防止账号接管。
func (uc *UseCase) RequestEmailBind(ctx context.Context, actorID, rawEmail string) error {
	if actorID == "" {
		return ErrBindForbidden
	}
	email := normalizeEmail(rawEmail)
	if !validEmail(email) {
		return ErrInvalidEmail
	}
	return uc.issueMagicLink(ctx, email, bindRedirect("email", actorID), model.ScopeReader)
}

// issueMagicLink 是申请魔法链接的公共尾部：写 magic_links（只存哈希）→ 入 outbox。
// redirectTo 必须已由调用方净化或由服务端构造，本函数不再做白名单判定。
// 绑定凭证不签发会话，scope 固定 reader（仅作完整记录）。
func (uc *UseCase) issueMagicLink(ctx context.Context, email, redirectTo string, scope model.SessionScope) error {
	token, tokenHash, err := newSecret()
	if err != nil {
		return err
	}
	now := uc.clock.Now().Unix()
	expires := now + int64(uc.cfg.MagicLinkTTL.Seconds())
	if err := uc.store.CreateMagicLink(ctx, &MagicLink{
		TokenHash:  tokenHash,
		Email:      email,
		RedirectTo: redirectTo,
		CreatedAt:  now,
		ExpiresAt:  expires,
		Scope:      NormalizeScope(scope),
	}); err != nil {
		return fmt.Errorf("account: persist magic link: %w", err)
	}
	uc.enqueueMagicLink(ctx, tokenHash, token, email, redirectTo)
	return nil
}

// enqueueMagicLink 写一条 kind=magic_link 的 outbox 记录。payload 按**凭证用途**
// 分流（F-04 v0.5）：登录凭证只含 code（验证码登录是唯一邮箱登录方式，邮件
// 不再出现链接）；绑定凭证只含 link（绑定意图必须点链接确认，且要求与申请时
// 相同的登录会话在场）。link 是 X-02「payload 不含 token 明文」的唯一登记
// 例外（F-11 §3）——否则绑定邮件无法投递。code 由 token_hash 派生，不另存库。
// RefID 用 tokenHash 保证同一邮箱重复申请各自成条（F-04 §5：不撤销旧 token、多凭证并存）。
func (uc *UseCase) enqueueMagicLink(ctx context.Context, tokenHash, token, email, redirectTo string) {
	if uc.outbox == nil {
		return
	}
	var payload []byte
	var err error
	if _, _, isBind, _ := bindIntent(redirectTo); isBind {
		payload, err = json.Marshal(map[string]string{
			"link":        uc.cfg.PublicBaseURL + verifyPath + "?token=" + url.QueryEscape(token),
			"redirect_to": redirectTo,
		})
	} else {
		payload, err = json.Marshal(map[string]string{
			"code":        CodeOfTokenHash(tokenHash),
			"redirect_to": redirectTo,
		})
	}
	if err != nil {
		// map[string]string 的 Marshal 不会失败；保留兜底避免污染登录主链路。
		warn(ctx, "auth_magic_link_payload_failed", "magic_link_payload_failed")
		return
	}
	msg := &model.OutboxMessage{
		Kind:      model.OutboxKindMagicLink,
		RefID:     tokenHash,
		Recipient: "email:" + email,
		Payload:   string(payload),
		Channel:   model.OutboxChannelEmail,
	}
	// 只记 outbox_id，不记 email / token / payload（X-04 S-07）。
	if err := uc.outbox.Enqueue(ctx, msg); err != nil {
		slog.ErrorContext(ctx, "auth_magic_link_outbox_failed", "feature", "F-04",
			"auth", "magic_link_outbox_failed", "outbox_id", msg.ID)
	}
}

// VerifyMagicLink 是链接入口的便捷包装；v0.5 起仅绑定凭证有效（见 VerifyMagicLinkFor）。
func (uc *UseCase) VerifyMagicLink(ctx context.Context, token string) (*LoginResult, error) {
	return uc.VerifyMagicLinkFor(ctx, token, "")
}

// VerifyMagicLinkFor 条件消费 token（用后即焚）→ 识别绑定意图。v0.5 起**仅接受
// 带绑定意图的凭证**（GitHub 账号绑定邮箱的确认动作）：链接登录已移除，普通
// 登录凭证命中本入口一律拒绝并消费作废（token 明文不再出现在登录邮件中，
// 该路径只可能来自旧邮件残留或伪造）。actorID 是当前会话的 user_id
// （空 = 未登录），绑定凭证要求它与凭证目标一致，防账号接管。
func (uc *UseCase) VerifyMagicLinkFor(ctx context.Context, token, actorID string) (*LoginResult, error) {
	if token == "" {
		return nil, ErrMagicTokenInvalid
	}
	now := uc.clock.Now().Unix()
	ml, res, err := uc.store.ConsumeMagicLink(ctx, hashOf(token), now)
	if err != nil {
		return nil, fmt.Errorf("account: consume magic link: %w", err)
	}
	switch res {
	case ConsumeReplayed:
		warn(ctx, "auth_token_replay", "token_replay")
		return nil, ErrMagicTokenReplay
	case ConsumeExpired:
		slog.InfoContext(ctx, "auth_token_expired", "feature", "F-04", "auth", "token_expired")
		return nil, ErrMagicTokenExpired
	case ConsumeNotFound:
		warn(ctx, "auth_token_invalid", "token_invalid")
		return nil, ErrMagicTokenInvalid
	}
	if ml == nil {
		return nil, ErrMagicTokenInvalid
	}
	if _, _, isBind, _ := bindIntent(ml.RedirectTo); !isBind {
		warn(ctx, "auth_link_login_disabled", "link_login_disabled")
		return nil, ErrMagicTokenInvalid
	}
	return uc.finishMagicLink(ctx, ml, actorID, now)
}

// VerifyMagicCodeFor 是验证码登录入口（F-04 v0.4）：按「邮箱 + 6 位验证码」
// 消费凭证。语义与 VerifyMagicLinkFor 完全一致——同一条 magic_links 记录、
// 同一 TTL、用后即焚（验证码用掉后链接同样作废，反之亦然）；错误口径也一致
// （码错 / 无凭证 → E-04-08、过期 → E-04-09），只是多了邮箱格式前置校验。
func (uc *UseCase) VerifyMagicCodeFor(ctx context.Context, rawEmail, code, actorID string) (*LoginResult, error) {
	email := normalizeEmail(rawEmail)
	if !validEmail(email) {
		return nil, ErrInvalidEmail
	}
	if !validCode(code) {
		return nil, ErrMagicTokenInvalid
	}
	now := uc.clock.Now().Unix()
	ml, res, err := uc.store.ConsumeMagicLinkByCode(ctx, email, code, now)
	if err != nil {
		return nil, fmt.Errorf("account: consume magic code: %w", err)
	}
	switch res {
	case ConsumeReplayed:
		warn(ctx, "auth_token_replay", "token_replay")
		return nil, ErrMagicTokenReplay
	case ConsumeExpired:
		slog.InfoContext(ctx, "auth_token_expired", "feature", "F-04", "auth", "token_expired")
		return nil, ErrMagicTokenExpired
	case ConsumeNotFound:
		warn(ctx, "auth_token_invalid", "token_invalid")
		return nil, ErrMagicTokenInvalid
	}
	if ml == nil {
		return nil, ErrMagicTokenInvalid
	}
	return uc.finishMagicLink(ctx, ml, actorID, now)
}

// finishMagicLink 是凭证消费成功后的公共尾部：绑定意图分流 → 建/取账号 → 建会话。
func (uc *UseCase) finishMagicLink(ctx context.Context, ml *MagicLink, actorID string, now int64) (*LoginResult, error) {
	// 服务端生成的绑定意图：走绑定分支，不建会话、不下发 cookie。
	// 带前缀但格式不合法 → 明确拒绝，绝不降级成普通登录。
	if kind, targetUser, isBind, valid := bindIntent(ml.RedirectTo); isBind {
		if !valid {
			warn(ctx, "auth_bind_credential_invalid", "bind_credential_invalid")
			return nil, ErrBindForbidden
		}
		return uc.completeEmailBind(ctx, ml, actorID, kind, targetUser, now)
	}
	user, err := uc.store.EnsureUserByEmail(ctx, ml.Email, displayNameFromEmail(ml.Email), now)
	if err != nil {
		return nil, fmt.Errorf("account: ensure email user: %w", err)
	}
	return uc.issueSession(ctx, user, ml.RedirectTo, ml.Scope)
}

// CodeOfTokenHash 由 token_hash 派生 6 位数字验证码（F-04 v0.4）：取
// SHA-256(token_hash) 前 4 字节大端 uint32 mod 10^6，十进制左侧补零。
// 派生自哈希而非明文 token，因此库中无需新增列（零迁移）；生成时算出放进
// outbox payload，校验时由 Store 实现对同邮箱未消费凭证逐条重派生比对。
// 熵为 10^6，配合 X-01 §3 严格限流（10 次/分）与 15 分钟 TTL，在线爆破
// 在窗口内至多约 150 次尝试，不可行。
func CodeOfTokenHash(tokenHash string) string {
	sum := sha256.Sum256([]byte(tokenHash))
	v := binary.BigEndian.Uint32(sum[:4]) % 1_000_000
	return fmt.Sprintf("%06d", v)
}

// validCode 只接受恰好 6 位数字（ASCII），其余形态一律 E-04-08 口径拒绝。
func validCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// ---- 会话 ----

// Me 校验 session cookie 中的明文 token，返回当前身份；失效返回 ErrUnauthenticated。
func (uc *UseCase) Me(ctx context.Context, token string) (*Principal, error) {
	if token == "" {
		return nil, ErrUnauthenticated
	}
	p, err := uc.store.PrincipalByToken(ctx, hashOf(token), uc.clock.Now().Unix())
	if err != nil {
		return nil, fmt.Errorf("account: principal by token: %w", err)
	}
	if p == nil || p.Status != model.AccountActive {
		slog.InfoContext(ctx, "auth_session_invalid", "feature", "F-04", "auth", "session_invalid")
		return nil, ErrUnauthenticated
	}
	return p, nil
}

// Logout 只 revoke 当前会话（UC-04-07）；未登录返回 ErrUnauthenticated。
func (uc *UseCase) Logout(ctx context.Context, token string) error {
	if token == "" {
		return ErrUnauthenticated
	}
	ok, err := uc.store.RevokeSession(ctx, hashOf(token), uc.clock.Now().Unix())
	if err != nil {
		return fmt.Errorf("account: revoke session: %w", err)
	}
	if !ok {
		slog.InfoContext(ctx, "auth_session_invalid", "feature", "F-04", "auth", "session_invalid")
		return ErrUnauthenticated
	}
	return nil
}

// DeleteAccount 自助注销当前账号（F-04 v0.12 / UC-04-18）：confirm 显式为
// true 才执行，注销即时生效、不可恢复。当前会话随全部会话一起删除，调用方
// 随后必须清 cookie。最后再删（Logout 之后用户就查不到会话了），中间不发送
// 任何通知——收件箱与 outbox 行本身就是被清理的数据。
func (uc *UseCase) DeleteAccount(ctx context.Context, userID, email string, confirm bool) error {
	if !confirm {
		return ErrDeleteUnconfirmed
	}
	if userID == "" {
		return ErrBindForbidden
	}
	if err := uc.store.DeleteAccountData(ctx, model.UserID(userID), email, uc.clock.Now().Unix()); err != nil {
		return err
	}
	// 只记事件本身，不记邮箱 / 昵称（X-04 S-07；用户已被匿名化）。
	slog.InfoContext(ctx, "account_deleted", "feature", "F-04", "auth", "account_deleted")
	return nil
}

// UpdateDisplayName 修改当前账号昵称（F-04 v0.7）。昵称首字就是页面头像，
// 因此只做最小收敛：去首尾空白、1..40 字符、拒绝控制字符；不校验重名。
func (uc *UseCase) UpdateDisplayName(ctx context.Context, userID, raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || utf8.RuneCountInString(name) > maxDisplayNameRunes {
		return "", ErrDisplayNameInvalid
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", ErrDisplayNameInvalid
		}
	}
	if err := uc.store.UpdateDisplayName(ctx, model.UserID(userID), name); err != nil {
		return "", fmt.Errorf("account: update display name: %w", err)
	}
	return name, nil
}

// adoptGitHubAvatar 用 GitHub 返回的头像给空头像账号补默认值（F-04 v0.9）。
// 用户自己填过的地址优先，任何失败都只记日志、不影响登录主链路。
func (uc *UseCase) adoptGitHubAvatar(ctx context.Context, user *User, raw string) {
	if user == nil || user.AvatarURL != "" {
		return
	}
	avatar, ok := normalizeAvatarURL(raw)
	if !ok {
		return
	}
	if err := uc.store.SetAvatarIfEmpty(ctx, user.ID, avatar); err != nil {
		slog.WarnContext(ctx, "auth_avatar_adopt_failed", "feature", "F-04",
			"auth", "avatar_adopt_failed", "user_id", user.ID.String())
		return
	}
	user.AvatarURL = avatar
}

// maxAvatarURLLen 是头像外链的长度上限；超长地址在展示端也没有意义。
const maxAvatarURLLen = 500

// normalizeAvatarURL 校验并归一化头像外链：只放行 http(s) 绝对地址，
// 拒绝控制字符、空白、引号与尖括号（避免落库后在 HTML 属性位构成注入），
// 以及 data: / javascript: 等伪协议。空串表示清除头像。
func normalizeAvatarURL(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	if len(s) > maxAvatarURLLen || strings.ContainsAny(s, "\"'<>`\\ \r\n\t") {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	return s, true
}

// ---- 内部 ----

// issueSession 生成 session token（明文只返回一次）、写库（只存哈希）并组装结果。
// scope 来自服务端签发凭证时记录的入口，不接受客户端在最后一步覆盖。
//
// 入口隔离（2026-11-15）：管理员账号（role=admin）只能拿 console 会话，
// 普通账号只能拿 reader 会话。会话写库时带上 scope，管理端 requireAdmin
// 会同时校验 role 与 scope——这是服务端权限边界，不是前端隐藏按钮。
func (uc *UseCase) issueSession(ctx context.Context, user *User, redirectTo string, scope model.SessionScope) (*LoginResult, error) {
	if user == nil || user.Status != model.AccountActive {
		return nil, ErrUnauthenticated
	}
	scope = NormalizeScope(scope)
	if scope == model.ScopeConsole && user.Role != model.RoleAdmin {
		warn(ctx, "auth_scope_rejected", "console_requires_admin")
		return nil, ErrConsoleScopeForbidden
	}
	if scope == model.ScopeReader && user.Role == model.RoleAdmin {
		warn(ctx, "auth_scope_rejected", "reader_rejects_admin")
		return nil, ErrReaderScopeForbidden
	}
	clean, rejected := sanitizeRedirectFor(redirectTo, scope)
	if rejected {
		warn(ctx, "auth_redirect_rejected", "redirect_rejected")
	}
	token, tokenHash, err := newSecret()
	if err != nil {
		return nil, err
	}
	now := uc.clock.Now().Unix()
	expires := now + int64(uc.cfg.SessionTTLDays)*24*3600
	if err := uc.store.CreateSession(ctx, &Session{
		UserID:    user.ID,
		TokenHash: tokenHash,
		CreatedAt: now,
		ExpiresAt: expires,
		Scope:     scope,
	}); err != nil {
		return nil, fmt.Errorf("account: create session: %w", err)
	}
	slog.InfoContext(ctx, "auth_login_succeeded", "feature", "F-04", "auth", "login",
		"user_id", user.ID.String(), "role", string(user.Role), "scope", string(scope))
	return &LoginResult{
		Token:      token,
		ExpiresAt:  expires,
		RedirectTo: clean,
		Principal: &Principal{
			ID: user.ID, DisplayName: user.DisplayName, Email: user.Email,
			AvatarURL: user.AvatarURL,
			Role:      user.Role, Status: user.Status, Scope: scope,
			HasGitHub: user.HasGitHub, HasEmail: user.HasEmail,
			HasPassword: user.HasPassword,
		},
	}, nil
}

// newSecret 生成 32 字节 base64url 随机串与其 SHA-256 十六进制小写哈希（X-04 S-02）。
func newSecret() (plain, hash string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("account: crypto/rand: %w", err)
	}
	plain = base64.RawURLEncoding.EncodeToString(b[:])
	return plain, hashOf(plain), nil
}

// hashOf 是一次性凭证 / session token 的统一入库形态：SHA-256 十六进制小写。
func hashOf(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// pkceChallenge 按 S256 由 verifier 派生 challenge（verifier 明文存 oauth_states）。
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func normalizeEmail(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// validEmail 用 net/mail 做格式校验并拒绝「显示名 <addr>」形态；
// 要求域名含点，避免把明显非邮箱的字符串当成合法申请。
func validEmail(email string) bool {
	if email == "" || len(email) > 254 || strings.ContainsAny(email, "\r\n") {
		return false
	}
	a, err := mail.ParseAddress(email)
	if err != nil || a.Address != email || a.Name != "" {
		return false
	}
	i := strings.LastIndexByte(email, '@')
	return i > 0 && strings.Contains(email[i+1:], ".")
}

func displayNameFromEmail(email string) string {
	local := email
	if i := strings.IndexByte(email, '@'); i > 0 {
		local = email[:i]
	}
	return clampName(local)
}

// clampName 收敛到 X-01 §3 的 display_name ≤ 40 字符。
func clampName(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxDisplayNameRunes {
		s = string([]rune(s)[:maxDisplayNameRunes])
	}
	if s == "" {
		return "博主"
	}
	return s
}

// sanitizeRedirect 是读者入口的白名单（scope=reader）；保留单参数签名，
// 供既有调用方与单测使用。后台入口走 sanitizeRedirectFor。
func sanitizeRedirect(raw string) (clean string, rejected bool) {
	return sanitizeRedirectFor(raw, model.ScopeReader)
}

// sanitizeRedirectFor 按入口分化站内相对路径白名单（E-04-12）：
//   - reader  只回落到前台路径，/admin* 一律拒绝（前台不再有通往后台的落点）；
//   - console 只允许 /admin 与 /admin/login，其余一律回落 /admin。
//
// 拒绝绝对 URL、`//`、反斜杠与控制字符；返回清洗后的 path（丢弃 query/fragment）。
// 绑定意图前缀是服务端内部编码，公开入口（含 %2F 之类编码形态）一律拒绝：
// 否则攻击者可伪造「把攻击者邮箱绑定到受害者账号」的一次性凭证（账号接管）。
func sanitizeRedirectFor(raw string, scope model.SessionScope) (clean string, rejected bool) {
	fallback := "/"
	if scope == model.ScopeConsole {
		fallback = "/admin"
	}
	if raw == "" {
		return fallback, false
	}
	if strings.HasPrefix(raw, "//") || strings.ContainsAny(raw, "\\\r\n\t") {
		return fallback, true
	}
	if !strings.HasPrefix(raw, "/") {
		return fallback, true
	}
	u, err := url.Parse(raw)
	if err != nil || u.IsAbs() || u.Scheme != "" || u.Host != "" {
		return fallback, true
	}
	path := u.Path
	if path == "" {
		path = "/"
	}
	if strings.HasPrefix(path, bindRedirectPrefix) {
		return fallback, true
	}
	var allowed bool
	if scope == model.ScopeConsole {
		allowed = path == "/admin" || path == "/admin/login"
	} else {
		allowed = path == "/" ||
			path == accountPath || // F-04 v0.2 账号页（精确路径；/account/* 不接受）
			path == "/following" || // F-13 关注页（精确路径）
			path == "/blocks" || // F-14 隐藏清单页（精确路径）
			path == "/blogs" || strings.HasPrefix(path, "/blogs/") ||
			path == "/dashboard" || strings.HasPrefix(path, "/dashboard/") ||
			path == "/submit" || strings.HasPrefix(path, "/submit/")
	}
	if !allowed {
		return fallback, true
	}
	return path, false
}

// warn 记一条 F-04 结构化告警；auth 标签供 X-03 排障，绝不含邮箱 / token 明文。
func warn(ctx context.Context, event, tag string) {
	slog.WarnContext(ctx, event, "feature", "F-04", "auth", tag)
}
