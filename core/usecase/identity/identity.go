package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
)

var (
	// ErrEmailInvalid 表示邮箱格式不合法（E-04-05）。
	ErrEmailInvalid = errors.New("identity: 邮箱格式不合法")
	// ErrPurposeInvalid 表示用途不在三类登记用途内。
	ErrPurposeInvalid = errors.New("identity: 未知令牌用途")
	// ErrNotAllowed 表示 purpose=admin 但邮箱不在白名单（对外与成功一致，
	// 由入口层统一响应，防止枚举管理员邮箱）。
	ErrNotAllowed = errors.New("identity: 邮箱不在管理员白名单")
	// ErrNeedBlogID 表示 edit_blog 令牌未绑定博客。
	ErrNeedBlogID = errors.New("identity: edit_blog 令牌必须绑定 blog_id")
	// ErrTokenInvalid 表示令牌不存在 / 已用 / 已过期 / 用途不符，
	// 对外统一一个错误码，不给探测线索。
	ErrTokenInvalid = errors.New("identity: 令牌已失效")
	// ErrNotConfigured 表示 store / notices 未装配（装配缺陷，不静默丢弃）。
	ErrNotConfigured = errors.New("identity: 未装配令牌仓储或通知端口")
)

const defaultTTL = 15 * time.Minute

// UseCase 是邮箱令牌用例（组合根装配：identity.New(...)）。
type UseCase struct {
	store   port.EmailTokenStore
	notices port.NoticeWriter
	admins  map[string]struct{}
	ttl     time.Duration
	baseURL string // PUBLIC_BASE_URL，用于拼邮件里的链接
	clock   port.Clock
	newID   func() string
}

// New 构造。adminEmails 会被小写归一；ttl<=0 回落 15 分钟。
func New(store port.EmailTokenStore, notices port.NoticeWriter, adminEmails []string,
	ttl time.Duration, baseURL string, clock port.Clock) *UseCase {
	if ttl <= 0 {
		ttl = defaultTTL
	}
	admins := make(map[string]struct{}, len(adminEmails))
	for _, e := range adminEmails {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" {
			admins[e] = struct{}{}
		}
	}
	return &UseCase{
		store: store, notices: notices, admins: admins, ttl: ttl,
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		clock:   clock,
		newID:   func() string { return "et-" + strings.TrimPrefix(model.NewChallengeToken(), model.ChallengeTokenPrefix) },
	}
}

// IsAdminEmail 报告邮箱是否在管理员白名单（小写归一后比较）。
func (uc *UseCase) IsAdminEmail(email string) bool {
	_, ok := uc.admins[strings.ToLower(strings.TrimSpace(email))]
	return ok
}

// TTL 返回令牌有效期（发信文案与签发同源）。
func (uc *UseCase) TTL() time.Duration { return uc.ttl }

// Issue 只签发一枚令牌并返回明文（不写信）。用于「链式续期」：每次写操作
// 烧掉旧令牌后立刻签一枚新的，由入口层放进响应头，前端下次带上；
// 这样既守住用后即焚，又不必让博主每改一个字段都重收一封邮件。
func (uc *UseCase) Issue(ctx context.Context, rawEmail string, purpose model.TokenPurpose,
	blogID, redirectTo string) (string, *model.EmailToken, error) {
	if uc.store == nil {
		return "", nil, ErrNotConfigured
	}
	email := strings.ToLower(strings.TrimSpace(rawEmail))
	if !model.ValidEmail(email) {
		return "", nil, ErrEmailInvalid
	}
	if !model.ValidPurpose(purpose) {
		return "", nil, ErrPurposeInvalid
	}
	if purpose == model.PurposeAdmin && !uc.IsAdminEmail(email) {
		return "", nil, ErrNotAllowed
	}
	if purpose == model.PurposeEditBlog && strings.TrimSpace(blogID) == "" {
		return "", nil, ErrNeedBlogID
	}
	if purpose != model.PurposeEditBlog {
		blogID = ""
	}
	if redirectTo == "" || !strings.HasPrefix(redirectTo, "/") {
		redirectTo = "/"
	}
	plain := model.NewChallengeToken()
	now := uc.now()
	t := &model.EmailToken{
		ID: uc.newID(), TokenHash: HashToken(plain), Email: email,
		Purpose: purpose, BlogID: blogID, RedirectTo: redirectTo,
		CreatedAt: now, ExpiresAt: now + int64(uc.ttl/time.Second),
	}
	if err := uc.store.Issue(ctx, t); err != nil {
		return "", nil, fmt.Errorf("identity: issue token: %w", err)
	}
	return plain, t, nil
}

// Request 申请一枚一次性令牌并发出含链接的邮件。
// 对任意邮箱一律由入口层返回同一响应，防止枚举；错误只记日志。
func (uc *UseCase) Request(ctx context.Context, rawEmail string, purpose model.TokenPurpose,
	blogID, redirectTo string) error {
	if uc.notices == nil {
		return ErrNotConfigured
	}
	plain, t, err := uc.Issue(ctx, rawEmail, purpose, blogID, redirectTo)
	if err != nil {
		return err
	}

	// 邮件链接先落到前端页面，由页面调用 /api/v1/edit/{token} 兑换凭证并存入
	// localStorage，随后从 URL 清掉明文 token（防历史记录 / Referer 泄露）。
	link := uc.baseURL + "/submit?token=" + plain
	if purpose == model.PurposeAdmin {
		link = uc.baseURL + "/admin?token=" + plain
	}
	payload, err := json.Marshal(map[string]any{
		"link":        link,
		"purpose":     string(purpose),
		"redirect_to": redirectTo,
		"created_at":  t.CreatedAt,
	})
	if err != nil {
		return fmt.Errorf("identity: marshal payload: %w", err)
	}
	kind := model.OutboxKindEmailVerify
	if purpose == model.PurposeEditBlog {
		kind = model.OutboxKindEditLink
	}
	// refID 用令牌 ID（不含明文），与 recipient 组成幂等键（C-13）。
	if err := uc.notices.Notify(ctx, kind, t.ID, model.EmailRecipient(t.Email),
		string(payload), model.OutboxChannelEmail); err != nil {
		return fmt.Errorf("identity: enqueue mail: %w", err)
	}
	return nil
}

// Consume 校验并用后即焚，返回调用方身份、令牌实际用途与绑定的 blog_id。
// want 传空表示「不预设用途」（入口层用它一次读出用途后再判定是否允许），
// 非空则必须与签发时一致——这是三类用途不可串用的服务端边界。
func (uc *UseCase) Consume(ctx context.Context, plain string, want model.TokenPurpose) (model.Identity, model.TokenPurpose, string, error) {
	if uc.store == nil {
		return model.Identity{}, "", "", ErrNotConfigured
	}
	if want != "" && !model.ValidPurpose(want) {
		return model.Identity{}, "", "", ErrPurposeInvalid
	}
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return model.Identity{}, "", "", ErrTokenInvalid
	}
	t, err := uc.store.Consume(ctx, HashToken(plain), want, uc.now())
	if err != nil {
		if errors.Is(err, port.ErrTokenNotFound) || errors.Is(err, port.ErrTokenPurposeMismatch) {
			return model.Identity{}, "", "", ErrTokenInvalid
		}
		return model.Identity{}, "", "", fmt.Errorf("identity: consume token: %w", err)
	}
	return model.Identity{
		Email:   t.Email,
		IsAdmin: t.Purpose == model.PurposeAdmin && uc.IsAdminEmail(t.Email),
	}, t.Purpose, t.BlogID, nil
}

// PurgeExpired 供后台清理循环调用（取代原 runAuthPurgeLoop）。
func (uc *UseCase) PurgeExpired(ctx context.Context) (int64, error) {
	if uc.store == nil {
		return 0, ErrNotConfigured
	}
	return uc.store.PurgeExpired(ctx, uc.now())
}

// HashToken 是令牌哈希的唯一口径（SHA-256 十六进制）。
// 明文只在邮件链接里出现一次，库里与日志里只有哈希。
func HashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func (uc *UseCase) now() int64 {
	if uc.clock == nil {
		return time.Now().Unix()
	}
	return uc.clock.Now().Unix()
}
