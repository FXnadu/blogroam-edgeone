package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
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
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		states:   map[string]*stateRow{},
		magic:    map[string]*magicRow{},
		sessions: map[string]*sessionRow{},
		byGH:     map[string]*User{},
		byEmail:  map[string]*User{},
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

func TestMagicLinkTokenReplay(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)

	if err := uc.RequestMagicLink(ctx, "Alice@Example.com", "/blogs"); err != nil {
		t.Fatalf("RequestMagicLink: %v", err)
	}
	token := tokenFromOutbox(t, ob.msgs[0])
	res, err := uc.VerifyMagicLink(ctx, token)
	if err != nil {
		t.Fatalf("first verify: %v", err)
	}
	if res.RedirectTo != "/blogs" || len(store.sessions) != 1 {
		t.Fatalf("bad first verify: %+v", res)
	}
	if _, err := uc.VerifyMagicLink(ctx, token); !errors.Is(err, ErrMagicTokenReplay) {
		t.Fatalf("replayed token: want ErrMagicTokenReplay, got %v", err)
	}
	if len(store.sessions) != 1 {
		t.Fatal("replay must not create a second session")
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
		{"/admin", "/admin", false},
		{"/admin/queues", "/admin/queues", false},
		{"/submit", "/submit", false},
		{"/submit?next=1", "/submit", false},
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
		if tokenFromOutbox(t, m) == "" {
			t.Fatalf("msg[%d] payload missing login link", i)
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

// ---- UC-04-07 注销只影响当前会话 ----

func TestLogoutOnlyRevokesCurrentSession(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)

	_ = uc.RequestMagicLink(ctx, "same@example.com", "/")
	r1, err := uc.VerifyMagicLink(ctx, tokenFromOutbox(t, ob.msgs[0]))
	if err != nil {
		t.Fatal(err)
	}
	_ = uc.RequestMagicLink(ctx, "same@example.com", "/")
	r2, err := uc.VerifyMagicLink(ctx, tokenFromOutbox(t, ob.msgs[1]))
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
