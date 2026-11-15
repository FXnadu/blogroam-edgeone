package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
)

// 用例层单测用内存 fake，零 DB / 零网络（结构 §10.2）。

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

type stateRow struct {
	st       *OAuthState
	consumed bool
}

type magicRow struct {
	ml   *MagicLink
	used bool
}

type sessionRow struct {
	s       *Session
	revoked bool
}

type fakeStore struct {
	mu       sync.Mutex
	seq      int
	states   map[string]*stateRow
	magic    map[string]*magicRow
	sessions map[string]*sessionRow
	users    []*User
	byGH     map[string]*User
	byEmail  map[string]*User
	pwHash   map[string]string // user_id → bcrypt 哈希（F-04 v0.6）
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		states:   map[string]*stateRow{},
		magic:    map[string]*magicRow{},
		sessions: map[string]*sessionRow{},
		byGH:     map[string]*User{},
		byEmail:  map[string]*User{},
		pwHash:   map[string]string{},
	}
}

func (f *fakeStore) nextID() string {
	f.seq++
	return "u" + strconv.Itoa(f.seq)
}

func (f *fakeStore) CreateOAuthState(_ context.Context, s *OAuthState) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *s
	f.states[s.StateHash] = &stateRow{st: &cp}
	return nil
}

func (f *fakeStore) ConsumeOAuthState(_ context.Context, hash string, now int64) (*OAuthState, ConsumeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.states[hash]
	if !ok {
		return nil, ConsumeNotFound, nil
	}
	if row.consumed {
		return nil, ConsumeReplayed, nil
	}
	if row.st.ExpiresAt <= now {
		return nil, ConsumeExpired, nil
	}
	row.consumed = true
	cp := *row.st
	return &cp, ConsumeOK, nil
}

func (f *fakeStore) CreateMagicLink(_ context.Context, m *MagicLink) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *m
	f.magic[m.TokenHash] = &magicRow{ml: &cp}
	return nil
}

func (f *fakeStore) ConsumeMagicLink(_ context.Context, hash string, now int64) (*MagicLink, ConsumeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.magic[hash]
	if !ok {
		return nil, ConsumeNotFound, nil
	}
	if row.used {
		return nil, ConsumeReplayed, nil
	}
	if row.ml.ExpiresAt <= now {
		return nil, ConsumeExpired, nil
	}
	row.used = true
	cp := *row.ml
	return &cp, ConsumeOK, nil
}

// ConsumeMagicLinkByCode 与 sqlite 实现同口径：倒序找派生码匹配的最新凭证。
func (f *fakeStore) ConsumeMagicLinkByCode(_ context.Context, email, code string, now int64) (*MagicLink, ConsumeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var match *magicRow
	var matchAt int64 = -1
	for _, row := range f.magic {
		if row.ml.Email != email || CodeOfTokenHash(row.ml.TokenHash) != code {
			continue
		}
		if row.ml.CreatedAt > matchAt {
			match, matchAt = row, row.ml.CreatedAt
		}
	}
	if match == nil {
		return nil, ConsumeNotFound, nil
	}
	if match.used {
		return nil, ConsumeReplayed, nil
	}
	if match.ml.ExpiresAt <= now {
		return nil, ConsumeExpired, nil
	}
	match.used = true
	cp := *match.ml
	return &cp, ConsumeOK, nil
}

// ConsumeMagicLinkByCode 与真实 Store 同语义：按邮箱 + 派生码匹配未消费凭证，
// 命中后与链接消费共用同一行（用后即焚）。F-04 v0.4 的用例由 account 包维护，
// 这里提供与 ConsumeMagicLink 一致的最小实现，避免 fake 落后于 Store 接口。

func (f *fakeStore) EnsureUserByGitHub(_ context.Context, githubID, displayName, email string, _ int64) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byGH[githubID]; ok {
		cp := *u
		return &cp, nil
	}
	u := &User{
		ID: model.UserID(f.nextID()), DisplayName: displayName, Email: email,
		Role: model.RoleBlogger, Status: model.AccountActive,
		HasGitHub: true, HasEmail: email != "",
	}
	f.users = append(f.users, u)
	f.byGH[githubID] = u
	if email != "" {
		f.byEmail[email] = u
	}
	cp := *u
	return &cp, nil
}

func (f *fakeStore) EnsureUserByEmail(_ context.Context, email, displayName string, _ int64) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byEmail[email]; ok {
		cp := *u
		return &cp, nil
	}
	u := &User{
		ID: model.UserID(f.nextID()), DisplayName: displayName, Email: email,
		Role: model.RoleBlogger, Status: model.AccountActive, HasEmail: true,
	}
	f.users = append(f.users, u)
	f.byEmail[email] = u
	cp := *u
	return &cp, nil
}

// BindGitHub / BindEmail 是 F-04 v0.2 登录态绑定的内存实现，语义与
// adapter/outbound/sqlite 保持一致（占用 / 已绑定 / 账号不存在三态）。
func (f *fakeStore) BindGitHub(_ context.Context, userID model.UserID, githubID string, _ int64) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID != userID {
			continue
		}
		if u.HasGitHub {
			return nil, ErrBindAlready
		}
		if _, ok := f.byGH[githubID]; ok {
			return nil, ErrBindConflict
		}
		u.HasGitHub = true
		f.byGH[githubID] = u
		cp := *u
		return &cp, nil
	}
	return nil, ErrBindForbidden
}

func (f *fakeStore) BindEmail(_ context.Context, userID model.UserID, email string, _ int64) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID != userID {
			continue
		}
		if u.HasEmail {
			return nil, ErrBindAlready
		}
		if _, ok := f.byEmail[email]; ok {
			return nil, ErrBindConflict
		}
		u.Email = email
		u.HasEmail = true
		f.byEmail[email] = u
		cp := *u
		return &cp, nil
	}
	return nil, ErrBindForbidden
}

// ChangeEmail 覆盖已有邮箱（F-04 v0.11 换绑）；语义与 sqlite 实现保持一致。
func (f *fakeStore) ChangeEmail(_ context.Context, userID model.UserID, email string, _ int64) (*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID != userID {
			continue
		}
		if owner, ok := f.byEmail[email]; ok && owner.ID != userID {
			return nil, ErrBindConflict
		}
		delete(f.byEmail, u.Email)
		u.Email, u.HasEmail = email, true
		f.byEmail[email] = u
		cp := *u
		return &cp, nil
	}
	return nil, ErrBindForbidden
}

func (f *fakeStore) CreateSession(_ context.Context, s *Session) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *s
	if cp.ID == "" {
		cp.ID = "s" + f.nextID()
	}
	f.sessions[s.TokenHash] = &sessionRow{s: &cp}
	return nil
}

func (f *fakeStore) PrincipalByToken(_ context.Context, hash string, now int64) (*Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.sessions[hash]
	if !ok || row.revoked || row.s.ExpiresAt <= now {
		return nil, nil
	}
	for _, u := range f.users {
		if u.ID == row.s.UserID {
			return &Principal{
				ID: u.ID, DisplayName: u.DisplayName, Email: u.Email,
				Role: u.Role, Status: u.Status,
				HasGitHub: u.HasGitHub, HasEmail: u.HasEmail,
			}, nil
		}
	}
	return nil, nil
}

func (f *fakeStore) RevokeSession(_ context.Context, hash string, _ int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.sessions[hash]
	if !ok || row.revoked {
		return false, nil
	}
	row.revoked = true
	return true, nil
}

// ---- F-04 v0.6 密码凭证：语义与 adapter/outbound/sqlite 保持一致 ----

func (f *fakeStore) LookupCredentialByEmail(_ context.Context, email string) (*User, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byEmail[email]
	if !ok {
		return nil, "", nil
	}
	cp := *u
	return &cp, f.pwHash[u.ID.String()], nil
}

func (f *fakeStore) PasswordHashOf(_ context.Context, userID model.UserID) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == userID {
			return f.pwHash[userID.String()], nil
		}
	}
	return "", ErrBindForbidden
}

func (f *fakeStore) SetPasswordHash(_ context.Context, userID model.UserID, passwordHash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == userID {
			f.pwHash[userID.String()] = passwordHash
			u.HasPassword = passwordHash != ""
			return nil
		}
	}
	return ErrBindForbidden
}

func (f *fakeStore) TouchLastLogin(context.Context, model.UserID, int64) error {
	return nil
}

func (f *fakeStore) SetAvatarIfEmpty(ctx context.Context, userID model.UserID, avatarURL string) error {
	for _, u := range f.users {
		if u.ID == userID {
			if u.AvatarURL == "" {
				u.AvatarURL = avatarURL
			}
			return nil
		}
	}
	return ErrBindForbidden
}

func (f *fakeStore) UpdateDisplayName(_ context.Context, userID model.UserID, displayName string) error {
	for _, u := range f.users {
		if u.ID == userID {
			u.DisplayName = displayName
			return nil
		}
	}
	return ErrBindForbidden
}

// DeleteAccountData 对齐 sqlite.AccountStore.DeleteAccountData 的关键语义：
// 账号不存在 / 非 active → ErrBindForbidden；最后一个 active 管理员 → ErrLastAdmin；
// 否则清会话并把该 users 行匿名化（status=disabled、role=blogger、清身份字段）。
func (f *fakeStore) DeleteAccountData(_ context.Context, userID model.UserID, _ string, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	var target *User
	for _, u := range f.users {
		if u.ID == userID {
			target = u
			break
		}
	}
	if target == nil || target.Status != model.AccountActive {
		return ErrBindForbidden
	}

	// 最后一个 active 管理员保护（E-04-26）。
	if target.Role == model.RoleAdmin {
		admins := 0
		for _, u := range f.users {
			if u.Role == model.RoleAdmin && u.Status == model.AccountActive {
				admins++
			}
		}
		if admins <= 1 {
			return ErrLastAdmin
		}
	}

	// 清全部会话。
	for token, row := range f.sessions {
		if row.s.UserID == userID {
			delete(f.sessions, token)
		}
	}

	// 匿名化 users 行（与 sqlite 实现同口径）。
	target.Status = model.AccountDisabled
	target.Role = model.RoleBlogger
	target.HasGitHub = false
	target.HasEmail = false
	target.HasPassword = false
	target.Email = "closed-" + strings.ToLower(userID.String()) + "@example.invalid"
	target.AvatarURL = ""
	target.DeletionScheduledAt = 0
	return nil
}

// ScheduleAccountDeletion / CancelAccountDeletion / ListScheduledDeletionsDue
// 对齐 sqlite 实现：只操作 active 账号的 deletion_scheduled_at。
func (f *fakeStore) ScheduleAccountDeletion(_ context.Context, userID model.UserID, scheduledAt int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == userID && u.Status == model.AccountActive {
			u.DeletionScheduledAt = scheduledAt
			return nil
		}
	}
	return ErrBindForbidden
}

func (f *fakeStore) CancelAccountDeletion(_ context.Context, userID model.UserID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == userID && u.Status == model.AccountActive {
			u.DeletionScheduledAt = 0
			return nil
		}
	}
	return ErrBindForbidden
}

func (f *fakeStore) ListScheduledDeletionsDue(_ context.Context, now int64) ([]*User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var users []*User
	for _, u := range f.users {
		if u.DeletionScheduledAt > 0 && u.DeletionScheduledAt <= now && u.Status == model.AccountActive {
			users = append(users, &User{ID: u.ID, Email: u.Email})
		}
	}
	return users, nil
}

var _ Store = (*fakeStore)(nil)

type fakeGitHub struct {
	configured    bool
	id            *GitHubIdentity
	err           error
	calls         int
	lastVerifier  string
	lastChallenge string
}

func (f *fakeGitHub) Configured() bool { return f.configured }

func (f *fakeGitHub) AuthURL(state, challenge string) string {
	f.lastChallenge = challenge
	return "https://github.test/authorize?state=" + url.QueryEscape(state) +
		"&code_challenge=" + url.QueryEscape(challenge) + "&code_challenge_method=S256"
}

func (f *fakeGitHub) Exchange(_ context.Context, _ string, verifier string) (*GitHubIdentity, error) {
	f.calls++
	f.lastVerifier = verifier
	if f.err != nil {
		return nil, f.err
	}
	cp := *f.id
	return &cp, nil
}

var _ GitHubClient = (*fakeGitHub)(nil)

type fakeOutbox struct {
	msgs []*model.OutboxMessage
	fail bool
}

func (f *fakeOutbox) Enqueue(_ context.Context, m *model.OutboxMessage) error {
	if f.fail {
		return errors.New("outbox down")
	}
	cp := *m
	f.msgs = append(f.msgs, &cp)
	return nil
}

var _ port.OutboxWriter = (*fakeOutbox)(nil)

// codeFromOutbox 取 payload 里的 6 位验证码（F-04 v0.4）。
func codeFromOutbox(t *testing.T, m *model.OutboxMessage) string {
	t.Helper()
	var p map[string]string
	if err := json.Unmarshal([]byte(m.Payload), &p); err != nil {
		t.Fatal(err)
	}
	return p["code"]
}

// newTestUCAt 返回用指定时钟构造的用例（过期 / TTL 类测试需要推进时间）。
func newTestUCAt(store Store, gh GitHubClient, ob port.OutboxWriter, clk *fakeClock) *UseCase {
	return New(store, gh, ob, clk, Config{
		MagicLinkTTL: 15 * time.Minute, OAuthStateTTL: 10 * time.Minute,
		SessionTTLDays: 30, CookieSecure: false,
	})
}

func newTestUC(store Store, gh GitHubClient, ob port.OutboxWriter) *UseCase {
	clk := &fakeClock{t: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}
	return New(store, gh, ob, clk, Config{
		MagicLinkTTL: 15 * time.Minute, OAuthStateTTL: 10 * time.Minute,
		SessionTTLDays: 30, CookieSecure: false,
	})
}

func stateFromURL(t *testing.T, authURL string) string {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("state")
}

func tokenFromOutbox(t *testing.T, m *model.OutboxMessage) string {
	t.Helper()
	var p map[string]string
	if err := json.Unmarshal([]byte(m.Payload), &p); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(p["link"])
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("token")
}

// ---- UC-04-01 首次 GitHub 登录隐式建账号 + state / token 只存哈希 + PKCE ----

func TestGitHubStartAndCallbackFirstLogin(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	gh := &fakeGitHub{configured: true, id: &GitHubIdentity{
		ID: "12345", Login: "octocat", Email: "Octo@Example.com",
	}}
	uc := newTestUC(store, gh, &fakeOutbox{})

	authURL, err := uc.GitHubStart(ctx, "/dashboard/feed")
	if err != nil {
		t.Fatalf("GitHubStart: %v", err)
	}
	state := stateFromURL(t, authURL)
	if state == "" {
		t.Fatal("missing state in auth URL")
	}
	row, ok := store.states[hashOf(state)]
	if !ok {
		t.Fatal("state not persisted by SHA-256 hash")
	}
	for h := range store.states {
		if h == state {
			t.Fatal("plaintext state must never be persisted")
		}
	}
	u, _ := url.Parse(authURL)
	if pkceChallenge(row.st.Verifier) != u.Query().Get("code_challenge") {
		t.Fatal("PKCE challenge != S256(verifier)")
	}
	if u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("missing S256 challenge method")
	}

	res, err := uc.GitHubCallback(ctx, "code-1", state)
	if err != nil {
		t.Fatalf("GitHubCallback: %v", err)
	}
	if gh.calls != 1 || gh.lastVerifier != row.st.Verifier {
		t.Fatal("PKCE verifier was not replayed to GitHub")
	}
	if len(store.users) != 1 || store.users[0].Role != model.RoleBlogger {
		t.Fatalf("first login must create one blogger: %+v", store.users)
	}
	if store.users[0].Email != "octo@example.com" {
		t.Fatalf("email not normalized: %q", store.users[0].Email)
	}
	if len(store.sessions) != 1 {
		t.Fatal("session not created")
	}
	if _, ok := store.sessions[hashOf(res.Token)]; !ok {
		t.Fatal("session token must be stored as hash only")
	}
	if res.Token == "" || res.RedirectTo != "/dashboard/feed" {
		t.Fatalf("bad LoginResult: %+v", res)
	}
	p, err := uc.Me(ctx, res.Token)
	if err != nil || p.ID != store.users[0].ID {
		t.Fatalf("Me after login: %v / %+v", err, p)
	}
}

// ---- UC-04-05 state 一次性 + 伪造 state 不向 GitHub 发起交换 ----

func TestOAuthStateIsOneTimeAndNoExchangeOnMismatch(t *testing.T) {
	ctx := context.Background()
	gh := &fakeGitHub{configured: true, id: &GitHubIdentity{ID: "1", Login: "a"}}
	uc := newTestUC(newFakeStore(), gh, &fakeOutbox{})

	authURL, _ := uc.GitHubStart(ctx, "/")
	state := stateFromURL(t, authURL)
	if _, err := uc.GitHubCallback(ctx, "c", state); err != nil {
		t.Fatalf("first callback: %v", err)
	}
	calls := gh.calls
	if _, err := uc.GitHubCallback(ctx, "c", state); !errors.Is(err, ErrOAuthStateReplay) {
		t.Fatalf("replayed state: want ErrOAuthStateReplay, got %v", err)
	}
	if _, err := uc.GitHubCallback(ctx, "c", "forged-state"); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("forged state: want ErrOAuthStateInvalid, got %v", err)
	}
	if gh.calls != calls {
		t.Fatal("replay / mismatch must not trigger a GitHub token exchange")
	}
}

// ---- UC-04-03 token 重放：条件更新只命中一次 ----

func TestMagicCodeReplay(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)

	if err := uc.RequestMagicLink(ctx, "Alice@Example.com", "/blogs"); err != nil {
		t.Fatalf("RequestMagicLink: %v", err)
	}
	code := codeFromOutbox(t, ob.msgs[0])
	res, err := uc.VerifyMagicCodeFor(ctx, "alice@example.com", code, "")
	if err != nil {
		t.Fatalf("first verify: %v", err)
	}
	if res.RedirectTo != "/blogs" || len(store.sessions) != 1 {
		t.Fatalf("bad first verify: %+v", res)
	}
	if _, err := uc.VerifyMagicCodeFor(ctx, "alice@example.com", code, ""); !errors.Is(err, ErrMagicTokenReplay) {
		t.Fatalf("replayed code: want ErrMagicTokenReplay, got %v", err)
	}
	if len(store.sessions) != 1 {
		t.Fatal("replay must not create a second session")
	}
}

// ---- UC-04-03b 链接入口拒绝登录凭证（F-04 v0.5：链接登录已移除）----

func TestLinkEntryRejectsLoginCredential(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	clk := &fakeClock{t: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}
	uc := newTestUCAt(store, nil, &fakeOutbox{}, clk)

	// 登录邮件不再含链接（payload 只有 code），token 明文无从获得；
	// 直接向 fakeStore 种一条已知 token 的登录凭证，等价于旧邮件残留或伪造。
	token, tokenHash, err := newSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := clk.t.Unix()
	store.magic[tokenHash] = &magicRow{ml: &MagicLink{
		TokenHash: tokenHash, Email: "carol@example.com", RedirectTo: "/",
		CreatedAt: now, ExpiresAt: now + 900,
	}}
	if _, err := uc.VerifyMagicLink(ctx, token); !errors.Is(err, ErrMagicTokenInvalid) {
		t.Fatalf("link entry with login credential: want ErrMagicTokenInvalid, got %v", err)
	}
	if len(store.sessions) != 0 {
		t.Fatal("rejected link entry must not create a session")
	}
	// 凭证已消费作废：对应的派生验证码同样不可再用（重放口径）。
	if _, err := uc.VerifyMagicCodeFor(ctx, "carol@example.com", CodeOfTokenHash(tokenHash), ""); !errors.Is(err, ErrMagicTokenReplay) {
		t.Fatalf("code after rejected link: want ErrMagicTokenReplay, got %v", err)
	}
}

// ---- UC-04-06 redirect_to 白名单（拒绝绝对 URL / //，非法回落 /）----

func TestSanitizeRedirectWhitelist(t *testing.T) {
	cases := []struct {
		in       string
		want     string
		rejected bool
	}{
		{"", "/", false},
		{"/", "/", false},
		{"/blogs", "/blogs", false},
		{"/blogs/B1", "/blogs/B1", false},
		{"/dashboard", "/dashboard", false},
		{"/dashboard/feed", "/dashboard/feed", false},
		// 2026-11-15 入口隔离：reader 白名单不再接受后台路径，
		// 后台入口由 sanitizeRedirectFor(console) 单独放行。
		{"/admin", "/", true},
		{"/admin/queues", "/", true},
		{"/submit", "/submit", false},
		{"/submit?next=1", "/submit", false},
		{"/following", "/following", false}, // F-13 关注页
		{"/blocks", "/blocks", false},       // F-14 隐藏清单页
		{"/blocksfoo", "/", true},
		{"/blocks/evil", "/", true}, // 精确路径，不接受子路径
		{"/followingfoo", "/", true},
		{"/submitfoo", "/", true},
		{"https://evil.example", "/", true},
		{"http://evil.example/x", "/", true},
		{"//evil.example/x", "/", true},
		{"/\\evil.example", "/", true},
		{"/settings", "/", true},
		{"/adminfoo", "/", true},
		{"relative/path", "/", true},
		{"/dashboard?next=//evil.example", "/dashboard", false}, // query 被丢弃
	}
	for _, c := range cases {
		got, rejected := sanitizeRedirect(c.in)
		if got != c.want || rejected != c.rejected {
			t.Errorf("sanitizeRedirect(%q) = (%q, %v), want (%q, %v)",
				c.in, got, rejected, c.want, c.rejected)
		}
	}
}

// ---- UC-04-04 防枚举 + E-04-07 发信失败不阻塞申请 ----

func TestMagicLinkAntiEnumerationAndOutboxFailure(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	// 预置一个「已存在」账号，另一个邮箱不存在。
	if _, err := store.EnsureUserByEmail(ctx, "known@example.com", "known", 0); err != nil {
		t.Fatal(err)
	}

	if err := uc.RequestMagicLink(ctx, "Known@Example.com", "/"); err != nil {
		t.Fatalf("existing email: %v", err)
	}
	if err := uc.RequestMagicLink(ctx, "unknown@example.com", "/"); err != nil {
		t.Fatalf("unknown email: %v", err)
	}
	if len(ob.msgs) != 2 {
		t.Fatalf("want 2 outbox records regardless of account existence, got %d", len(ob.msgs))
	}
	for i, m := range ob.msgs {
		if m.Kind != model.OutboxKindMagicLink || m.Channel != model.OutboxChannelEmail {
			t.Fatalf("msg[%d] kind/channel = %s/%s", i, m.Kind, m.Channel)
		}
		if codeFromOutbox(t, m) == "" {
			t.Fatalf("msg[%d] payload missing login code", i)
		}
		var p map[string]string
		if err := json.Unmarshal([]byte(m.Payload), &p); err != nil {
			t.Fatal(err)
		}
		if p["link"] != "" {
			t.Fatalf("msg[%d] login payload must not contain link (F-04 v0.5)", i)
		}
	}
	if ob.msgs[0].Recipient != "email:known@example.com" ||
		ob.msgs[1].Recipient != "email:unknown@example.com" {
		t.Fatalf("recipients not normalized: %q / %q", ob.msgs[0].Recipient, ob.msgs[1].Recipient)
	}
	if ob.msgs[0].RefID == ob.msgs[1].RefID || ob.msgs[0].RefID == "" {
		t.Fatal("each link needs a distinct ref_id (outbox idempotency key)")
	}
	if err := uc.RequestMagicLink(ctx, "not-an-email", "/"); !errors.Is(err, ErrInvalidEmail) {
		t.Fatalf("invalid email: want ErrInvalidEmail, got %v", err)
	}

	// E-04-07 / UC-04-08：outbox 写入失败仍返回成功，无任何 5xx。
	uc2 := newTestUC(newFakeStore(), nil, &fakeOutbox{fail: true})
	if err := uc2.RequestMagicLink(ctx, "x@example.com", "/"); err != nil {
		t.Fatalf("outbox failure must not block the request: %v", err)
	}
}

// ---- F-04 v0.4 邮箱验证码登录 ----

func TestVerifyMagicCodeLogin(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)

	if err := uc.RequestMagicLink(ctx, "coder@example.com", "/blogs"); err != nil {
		t.Fatal(err)
	}
	code := codeFromOutbox(t, ob.msgs[0])
	if len(code) != 6 {
		t.Fatalf("code = %q, want 6 digits", code)
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			t.Fatalf("code = %q, want digits only", code)
		}
	}

	// 大小写归一：申请时用 CodeR@Example.com，验证时输小写也命中同一凭证。
	res, err := uc.VerifyMagicCodeFor(ctx, "coder@example.com", code, "")
	if err != nil {
		t.Fatalf("VerifyMagicCodeFor: %v", err)
	}
	if res.Principal == nil || res.Principal.Email != "coder@example.com" {
		t.Fatalf("principal = %+v", res.Principal)
	}
	if res.RedirectTo != "/blogs" {
		t.Fatalf("redirect_to = %q, want /blogs", res.RedirectTo)
	}
	if res.BindOnly {
		t.Fatal("normal login must not be BindOnly")
	}

	// 用后即焚：同一验证码重放 → E-04-08。
	if _, err := uc.VerifyMagicCodeFor(ctx, "coder@example.com", code, ""); !errors.Is(err, ErrMagicTokenReplay) {
		t.Fatalf("code replay: want ErrMagicTokenReplay, got %v", err)
	}
}

func TestVerifyMagicCodeNegative(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)

	_ = uc.RequestMagicLink(ctx, "alice@example.com", "/")
	code := codeFromOutbox(t, ob.msgs[0])

	// 错码（同邮箱有凭证，但码不匹配）→ E-04-08 口径。
	wrong := "000000"
	if wrong == code {
		wrong = "000001"
	}
	if _, err := uc.VerifyMagicCodeFor(ctx, "alice@example.com", wrong, ""); !errors.Is(err, ErrMagicTokenInvalid) {
		t.Fatalf("wrong code: want ErrMagicTokenInvalid, got %v", err)
	}
	// 无凭证邮箱 → 同一 E-04-08 口径，不区分「邮箱无凭证」与「码错」。
	if _, err := uc.VerifyMagicCodeFor(ctx, "bob@example.com", code, ""); !errors.Is(err, ErrMagicTokenInvalid) {
		t.Fatalf("no credential: want ErrMagicTokenInvalid, got %v", err)
	}
	// 邮箱格式非法 → E-04-05。
	if _, err := uc.VerifyMagicCodeFor(ctx, "not-an-email", code, ""); !errors.Is(err, ErrInvalidEmail) {
		t.Fatalf("bad email: want ErrInvalidEmail, got %v", err)
	}
	// 码格式非法（非 6 位数字）→ E-04-08 口径，不做二次尝试计数。
	for _, bad := range []string{"", "12345", "1234567", "12345a", "12 456"} {
		if _, err := uc.VerifyMagicCodeFor(ctx, "alice@example.com", bad, ""); !errors.Is(err, ErrMagicTokenInvalid) {
			t.Fatalf("bad code %q: want ErrMagicTokenInvalid, got %v", bad, err)
		}
	}
}

func TestVerifyMagicCodeExpired(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	ob := &fakeOutbox{}
	clk := &fakeClock{t: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}
	uc := newTestUCAt(store, nil, ob, clk)

	_ = uc.RequestMagicLink(ctx, "slow@example.com", "/")
	code := codeFromOutbox(t, ob.msgs[0])

	// 15 分钟 TTL 之外 → E-04-09。
	clk.t = clk.t.Add(16 * time.Minute)
	if _, err := uc.VerifyMagicCodeFor(ctx, "slow@example.com", code, ""); !errors.Is(err, ErrMagicTokenExpired) {
		t.Fatalf("expired code: want ErrMagicTokenExpired, got %v", err)
	}
}

func TestCodeOfTokenHashDeterministic(t *testing.T) {
	a, b := CodeOfTokenHash("abc"), CodeOfTokenHash("abc")
	if a != b {
		t.Fatalf("derivation not deterministic: %q vs %q", a, b)
	}
	if len(a) != 6 {
		t.Fatalf("len = %d, want 6", len(a))
	}
	if a == CodeOfTokenHash("abd") {
		t.Fatal("distinct hashes must not always collide (sanity)")
	}
}

// ---- UC-04-07 注销只影响当前会话 ----

func TestLogoutOnlyRevokesCurrentSession(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)

	_ = uc.RequestMagicLink(ctx, "same@example.com", "/")
	r1, err := uc.VerifyMagicCodeFor(ctx, "same@example.com", codeFromOutbox(t, ob.msgs[0]), "")
	if err != nil {
		t.Fatal(err)
	}
	_ = uc.RequestMagicLink(ctx, "same@example.com", "/")
	r2, err := uc.VerifyMagicCodeFor(ctx, "same@example.com", codeFromOutbox(t, ob.msgs[1]), "")
	if err != nil {
		t.Fatal(err)
	}
	if r1.Principal.ID != r2.Principal.ID {
		t.Fatal("same email should resolve to one account")
	}
	if len(store.sessions) != 2 {
		t.Fatalf("want 2 sessions, got %d", len(store.sessions))
	}
	if err := uc.Logout(ctx, r1.Token); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if _, err := uc.Me(ctx, r1.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("revoked session: want ErrUnauthenticated, got %v", err)
	}
	if _, err := uc.Me(ctx, r2.Token); err != nil {
		t.Fatalf("other session must survive logout: %v", err)
	}
	if err := uc.Logout(ctx, ""); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("logout without cookie: want ErrUnauthenticated, got %v", err)
	}
}

// ---- 凭据缺失：/start 返回明确错误而非 panic ----

func TestGitHubStartRequiresConfiguredClient(t *testing.T) {
	uc := newTestUC(newFakeStore(), &fakeGitHub{configured: false}, &fakeOutbox{})
	if _, err := uc.GitHubStart(context.Background(), "/"); !errors.Is(err, ErrOAuthNotConfigured) {
		t.Fatalf("want ErrOAuthNotConfigured, got %v", err)
	}
	uc2 := newTestUC(newFakeStore(), nil, &fakeOutbox{})
	if _, err := uc2.GitHubStart(context.Background(), "/"); !errors.Is(err, ErrOAuthNotConfigured) {
		t.Fatalf("nil client must not panic: got %v", err)
	}
}

// F-04 v0.9 头像外链消毒：只放行 http(s)，空串表示清除；伪协议、相对地址、
// 含空白 / 引号 / 尖括号的注入形态与超长地址一律拒绝。
func TestNormalizeAvatarURL(t *testing.T) {
	long := "https://example.com/"
	for i := 0; i < 500; i++ {
		long += "a"
	}
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "", true},
		{"   ", "", true},
		{" https://avatars.githubusercontent.com/u/1?v=4 ", "https://avatars.githubusercontent.com/u/1?v=4", true},
		{"http://example.com/a.png", "http://example.com/a.png", true},
		{"javascript:alert(1)", "", false},
		{"data:image/png;base64,AAAA", "", false},
		{"example.com/a.png", "", false},
		{"https://exa mple.com/a.png", "", false},
		{`https://example.com/"><script>`, "", false},
		{long, "", false},
	}
	for _, c := range cases {
		got, ok := normalizeAvatarURL(c.in)
		if ok != c.ok || got != c.want {
			t.Fatalf("normalizeAvatarURL(%q) = %q / %v, want %q / %v", c.in, got, ok, c.want, c.ok)
		}
	}
}
