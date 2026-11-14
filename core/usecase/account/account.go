package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
	Role        model.Role
	Status      model.AccountStatus
}

// Session 是一条待写入的会话记录；ID 由 Store 生成（用例不依赖 idgen）。
// TokenHash 只存哈希，明文只在 cookie 里出现一次（X-04 S-02）。
type Session struct {
	ID        string
	UserID    model.UserID
	TokenHash string
	CreatedAt int64
	ExpiresAt int64
}

// OAuthState 是 oauth_states 表在本能力内的视图；Verifier 明文，仅此一处。
type OAuthState struct {
	StateHash  string
	Verifier   string
	RedirectTo string
	CreatedAt  int64
	ExpiresAt  int64
}

// MagicLink 是 magic_links 表在本能力内的视图。
type MagicLink struct {
	TokenHash  string
	Email      string
	RedirectTo string
	CreatedAt  int64
	ExpiresAt  int64
}

// GitHubIdentity 是 GitHub /user 返回的身份（客户端归一化后交给用例）。
type GitHubIdentity struct {
	ID    string // github numeric id（字符串化，入库去空格）
	Login string // 用作 display_name
	Email string // 主邮箱（小写归一，可空）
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
)

// ---- 端口 ----

// Store 是认证持久化的窄视图（adapter/outbound/sqlite 结构性满足）。
// 所有时间由用例传入（unix 秒 UTC），Store 不持有额外时钟。
type Store interface {
	CreateOAuthState(ctx context.Context, s *OAuthState) error
	ConsumeOAuthState(ctx context.Context, stateHash string, now int64) (*OAuthState, ConsumeResult, error)
	CreateMagicLink(ctx context.Context, m *MagicLink) error
	ConsumeMagicLink(ctx context.Context, tokenHash string, now int64) (*MagicLink, ConsumeResult, error)
	EnsureUserByGitHub(ctx context.Context, githubID, displayName, email string, now int64) (*User, error)
	EnsureUserByEmail(ctx context.Context, email, displayName string, now int64) (*User, error)
	CreateSession(ctx context.Context, s *Session) error
	PrincipalByToken(ctx context.Context, tokenHash string, now int64) (*Principal, error)
	RevokeSession(ctx context.Context, tokenHash string, now int64) (bool, error)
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
)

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
}

// ---- GitHub OAuth ----

// GitHubStart 生成 state + PKCE verifier，持久化 state（只存哈希）并返回授权页地址。
// 凭据缺失时返回 ErrOAuthNotConfigured（明确错误，不 panic）。
func (uc *UseCase) GitHubStart(ctx context.Context, redirectTo string) (string, error) {
	if uc.github == nil || !uc.github.Configured() {
		return "", ErrOAuthNotConfigured
	}
	clean, rejected := sanitizeRedirect(redirectTo)
	if rejected {
		warn(ctx, "auth_redirect_rejected", "redirect_rejected")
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
		RedirectTo: clean,
		CreatedAt:  now,
		ExpiresAt:  now + int64(uc.cfg.OAuthStateTTL.Seconds()),
	}); err != nil {
		return "", fmt.Errorf("account: persist oauth state: %w", err)
	}
	// state 与 challenge 明文只在返回的 URL 里出现一次；state_hash 入库。
	return uc.github.AuthURL(state, pkceChallenge(verifier)), nil
}

// GitHubCallback 校验 state（一次性）→ 换 token → 取身份 → 建/取账号 → 建会话。
// state 校验通过后才向 GitHub 发起 token 交换（UC-04-05）。
func (uc *UseCase) GitHubCallback(ctx context.Context, code, state string) (*LoginResult, error) {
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
	return uc.issueSession(ctx, user, st.RedirectTo)
}

// ---- 邮箱魔法链接 ----

// RequestMagicLink 校验邮箱 → 写 magic_links → 入 outbox → 立即返回。
// 无论邮箱是否已有账号都返回同样的结果（防枚举，E-04-06）；outbox 写失败
// 不阻塞申请（E-04-07 / UC-04-08），仅记日志且日志不含邮箱明文。
func (uc *UseCase) RequestMagicLink(ctx context.Context, rawEmail, redirectTo string) error {
	email := normalizeEmail(rawEmail)
	if !validEmail(email) {
		return ErrInvalidEmail
	}
	clean, rejected := sanitizeRedirect(redirectTo)
	if rejected {
		warn(ctx, "auth_redirect_rejected", "redirect_rejected")
	}
	token, tokenHash, err := newSecret()
	if err != nil {
		return err
	}
	now := uc.clock.Now().Unix()
	expires := now + int64(uc.cfg.MagicLinkTTL.Seconds())
	if err := uc.store.CreateMagicLink(ctx, &MagicLink{
		TokenHash:  tokenHash,
		Email:      email,
		RedirectTo: clean,
		CreatedAt:  now,
		ExpiresAt:  expires,
	}); err != nil {
		return fmt.Errorf("account: persist magic link: %w", err)
	}
	uc.enqueueMagicLink(ctx, tokenHash, token, email, clean)
	return nil
}

// enqueueMagicLink 写一条 kind=magic_link 的 outbox 记录。payload 必须含登录
// 链接（F-04 §4 / UC-04-02「从 outbox 取出邮件链接」），这是 X-02 通用
// 「payload 不含 token 明文」的例外——否则邮件无法投递。RefID 用 tokenHash
// 保证同一邮箱重复申请各自成条（F-04 §5：不撤销旧 token、多链接并存）。
func (uc *UseCase) enqueueMagicLink(ctx context.Context, tokenHash, token, email, redirectTo string) {
	if uc.outbox == nil {
		return
	}
	link := uc.cfg.PublicBaseURL + verifyPath + "?token=" + url.QueryEscape(token)
	payload, err := json.Marshal(map[string]string{
		"link":        link,
		"redirect_to": redirectTo,
	})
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

// VerifyMagicLink 条件消费 token（用后即焚）→ 建/取账号 → 建会话。
func (uc *UseCase) VerifyMagicLink(ctx context.Context, token string) (*LoginResult, error) {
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
	user, err := uc.store.EnsureUserByEmail(ctx, ml.Email, displayNameFromEmail(ml.Email), now)
	if err != nil {
		return nil, fmt.Errorf("account: ensure email user: %w", err)
	}
	return uc.issueSession(ctx, user, ml.RedirectTo)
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

// ---- 内部 ----

// issueSession 生成 session token（明文只返回一次）、写库（只存哈希）并组装结果。
func (uc *UseCase) issueSession(ctx context.Context, user *User, redirectTo string) (*LoginResult, error) {
	if user == nil || user.Status != model.AccountActive {
		return nil, ErrUnauthenticated
	}
	clean, rejected := sanitizeRedirect(redirectTo)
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
	}); err != nil {
		return nil, fmt.Errorf("account: create session: %w", err)
	}
	slog.InfoContext(ctx, "auth_login_succeeded", "feature", "F-04", "auth", "login",
		"user_id", user.ID.String(), "role", string(user.Role))
	return &LoginResult{
		Token:      token,
		ExpiresAt:  expires,
		RedirectTo: clean,
		Principal: &Principal{
			ID: user.ID, DisplayName: user.DisplayName, Email: user.Email,
			Role: user.Role, Status: user.Status,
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

// sanitizeRedirect 只接受站内相对路径白名单；非法一律回落 "/"（E-04-12）。
// 拒绝绝对 URL、`//`、反斜杠与控制字符；返回清洗后的 path（丢弃 query/fragment）。
func sanitizeRedirect(raw string) (clean string, rejected bool) {
	const fallback = "/"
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
	allowed := path == "/" ||
		path == "/blogs" || strings.HasPrefix(path, "/blogs/") ||
		path == "/dashboard" || strings.HasPrefix(path, "/dashboard/") ||
		path == "/admin" || strings.HasPrefix(path, "/admin/")
	if !allowed {
		return fallback, true
	}
	return path, false
}

// warn 记一条 F-04 结构化告警；auth 标签供 X-03 排障，绝不含邮箱 / token 明文。
func warn(ctx context.Context, event, tag string) {
	slog.WarnContext(ctx, event, "feature", "F-04", "auth", tag)
}
