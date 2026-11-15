package account

import (
	"context"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// F-04 v0.2 登录态手动绑定：用例层单测（零 DB / 零网络）。
// 重点验证「公开入口不能伪造绑定凭证」「会话不匹配一律拒绝」「绑定不建会话」。

func bindContext() context.Context { return context.Background() }

// seedGitHubOnlyUser 预置一个纯 GitHub 账号（无邮箱），返回其 user_id。
func seedGitHubOnlyUser(t *testing.T, store *fakeStore, ghID string) string {
	t.Helper()
	u, err := store.EnsureUserByGitHub(bindContext(), ghID, "gh-only", "", 0)
	if err != nil {
		t.Fatalf("seed github user: %v", err)
	}
	return u.ID.String()
}

func TestPublicEntrypointsRejectBindPrefix(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	gh := &fakeGitHub{configured: true, id: &GitHubIdentity{ID: "GH1", Login: "someone"}}
	uc := newTestUC(store, gh, ob)

	// 攻击者试图让公开的魔法链接申请写进绑定意图（账号接管前置条件）。
	if err := uc.RequestMagicLink(ctx, "attacker@example.com",
		"/account/bind/email/01VICTIM0000000000000000000"); err != nil {
		t.Fatalf("RequestMagicLink: %v", err)
	}
	// URL 编码形态同样必须被拒绝。
	if err := uc.RequestMagicLink(ctx, "attacker2@example.com",
		"/account%2Fbind%2Femail%2F01VICTIM0000000000000000000"); err != nil {
		t.Fatalf("RequestMagicLink encoded: %v", err)
	}
	for i := range store.magic {
		if strings.HasPrefix(store.magic[i].ml.RedirectTo, bindRedirectPrefix) {
			t.Fatalf("公开入口写入了绑定意图：%q", store.magic[i].ml.RedirectTo)
		}
		if store.magic[i].ml.RedirectTo != "/" {
			t.Fatalf("非法 redirect_to 未回落 /：%q", store.magic[i].ml.RedirectTo)
		}
	}

	if _, err := uc.GitHubStart(ctx, "/account/bind/github/01VICTIM0000000000000000000"); err != nil {
		t.Fatalf("GitHubStart: %v", err)
	}
	for hash := range store.states {
		if strings.HasPrefix(store.states[hash].st.RedirectTo, bindRedirectPrefix) {
			t.Fatalf("公开 OAuth 入口写入了绑定意图：%q", store.states[hash].st.RedirectTo)
		}
	}
}

func TestRequestEmailBindRequiresActor(t *testing.T) {
	uc := newTestUC(newFakeStore(), nil, &fakeOutbox{})
	if err := uc.RequestEmailBind(bindContext(), "", "new@example.com"); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("want ErrBindForbidden, got %v", err)
	}
	if err := uc.RequestEmailBind(bindContext(), "u1", "not-an-email"); !errors.Is(err, ErrInvalidEmail) {
		t.Fatalf("want ErrInvalidEmail, got %v", err)
	}
}

func TestEmailBindHappyPath(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	actor := seedGitHubOnlyUser(t, store, "GH-SEED")

	if err := uc.RequestEmailBind(ctx, actor, "bind@example.com"); err != nil {
		t.Fatalf("RequestEmailBind: %v", err)
	}
	if len(ob.msgs) != 1 {
		t.Fatalf("want 1 outbox msg, got %d", len(ob.msgs))
	}
	// 凭证里带的是服务端绑定意图，而不是普通登录落点。
	if !strings.Contains(ob.msgs[0].Payload, "/account/bind/email/"+actor) {
		t.Fatalf("outbox payload 缺少绑定意图：%s", ob.msgs[0].Payload)
	}

	sessionsBefore := len(store.sessions)
	res, err := uc.VerifyMagicLinkFor(ctx, tokenFromOutbox(t, ob.msgs[0]), actor)
	if err != nil {
		t.Fatalf("VerifyMagicLinkFor: %v", err)
	}
	if !res.BindOnly || res.BoundKind != "email" || res.Token != "" {
		t.Fatalf("绑定结果不正确：%+v", res)
	}
	if res.RedirectTo != "/account?bind=email&ok=1" {
		t.Fatalf("绑定落点不正确：%q", res.RedirectTo)
	}
	if len(store.sessions) != sessionsBefore {
		t.Fatalf("绑定不应创建新会话：%d → %d", sessionsBefore, len(store.sessions))
	}
	if u := store.byEmail["bind@example.com"]; u == nil || u.ID.String() != actor || !u.HasEmail || !u.HasGitHub {
		t.Fatalf("绑定后仍不是同一行双身份：%+v", u)
	}
	if len(store.users) != 1 {
		t.Fatalf("绑定不应新增 users 行，got %d", len(store.users))
	}
}

func TestEmailBindRejectsSessionMismatch(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	actor := seedGitHubOnlyUser(t, store, "GH-SEED")
	other := seedGitHubOnlyUser(t, store, "GH-OTHER") // 第二个账号作为「另一个会话」

	if err := uc.RequestEmailBind(ctx, actor, "victim@example.com"); err != nil {
		t.Fatalf("RequestEmailBind: %v", err)
	}
	token := tokenFromOutbox(t, ob.msgs[0])

	// 匿名点击：拒绝。
	if _, err := uc.VerifyMagicLinkFor(ctx, token, ""); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("匿名点击 want ErrBindForbidden, got %v", err)
	}
	// 凭证一次性：被拒绝后也不能再被合法会话重放（防接管）。
	if _, err := uc.VerifyMagicLinkFor(ctx, token, actor); !errors.Is(err, ErrMagicTokenReplay) {
		t.Fatalf("拒绝后重放 want ErrMagicTokenReplay, got %v", err)
	}

	// 另一个会话持有凭证：同样拒绝。
	if err := uc.RequestEmailBind(ctx, actor, "victim2@example.com"); err != nil {
		t.Fatalf("RequestEmailBind #2: %v", err)
	}
	token2 := tokenFromOutbox(t, ob.msgs[1])
	if _, err := uc.VerifyMagicLinkFor(ctx, token2, other); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("会话不匹配 want ErrBindForbidden, got %v", err)
	}
}

func TestEmailBindConflictAndAlready(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	actor := seedGitHubOnlyUser(t, store, "GH-SEED")
	if _, err := store.EnsureUserByEmail(ctx, "taken@example.com", "owner", 0); err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	if err := uc.RequestEmailBind(ctx, actor, "taken@example.com"); err != nil {
		t.Fatalf("RequestEmailBind: %v", err)
	}
	if _, err := uc.VerifyMagicLinkFor(ctx, tokenFromOutbox(t, ob.msgs[0]), actor); !errors.Is(err, ErrBindConflict) {
		t.Fatalf("目标邮箱被占用 want ErrBindConflict, got %v", err)
	}

	// 已绑定邮箱的账号再次申请 → ErrBindAlready（Store 层判定）。
	emailUser := store.byEmail["taken@example.com"]
	if _, err := store.BindEmail(ctx, emailUser.ID, "other@example.com", 0); !errors.Is(err, ErrBindAlready) {
		t.Fatalf("重复绑定 want ErrBindAlready, got %v", err)
	}
}

func TestGitHubBindHappyPath(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	gh := &fakeGitHub{configured: true, id: &GitHubIdentity{ID: "GH-BIND", Login: "binder", Email: "public@example.com"}}
	uc := newTestUC(store, gh, &fakeOutbox{})
	// 预置一个纯邮箱账号作为当前会话的账号。
	u, err := store.EnsureUserByEmail(ctx, "me@example.com", "me", 0)
	if err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	actor := u.ID.String()

	authURL, err := uc.GitHubStartBind(ctx, actor)
	if err != nil {
		t.Fatalf("GitHubStartBind: %v", err)
	}
	state := stateFromURL(t, authURL)
	var bindState *OAuthState
	for hash := range store.states {
		if store.states[hash].st.StateHash == hashOf(state) {
			bindState = store.states[hash].st
		}
	}
	if bindState == nil || !strings.Contains(bindState.RedirectTo, "/account/bind/github/"+actor) {
		t.Fatalf("state 未携带绑定意图：%+v", bindState)
	}

	sessionsBefore := len(store.sessions)
	res, err := uc.GitHubCallbackFor(ctx, "code-1", state, actor)
	if err != nil {
		t.Fatalf("GitHubCallbackFor: %v", err)
	}
	if !res.BindOnly || res.BoundKind != "github" || res.Token != "" {
		t.Fatalf("绑定结果不正确：%+v", res)
	}
	if len(store.sessions) != sessionsBefore {
		t.Fatalf("绑定不应创建新会话：%d → %d", sessionsBefore, len(store.sessions))
	}
	if store.byGH["GH-BIND"] == nil || store.byGH["GH-BIND"].ID.String() != actor {
		t.Fatal("github_id 未绑定到当前账号")
	}
	// 只写 github_id，不把 GitHub 主邮箱写进 users.email。
	if store.byGH["GH-BIND"].Email != "me@example.com" {
		t.Fatalf("GitHub 主邮箱不应覆盖账号邮箱：%q", store.byGH["GH-BIND"].Email)
	}
	if len(store.users) != 1 {
		t.Fatalf("绑定不应新增 users 行，got %d", len(store.users))
	}
}

func TestGitHubBindRejectsAnonymousAndMismatch(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	gh := &fakeGitHub{configured: true, id: &GitHubIdentity{ID: "GH-BIND", Login: "binder"}}
	uc := newTestUC(store, gh, &fakeOutbox{})
	actor := seedGitHubOnlyUser(t, store, "GH-SEED")
	other := seedGitHubOnlyUser(t, store, "GH-OTHER")

	authURL, err := uc.GitHubStartBind(ctx, actor)
	if err != nil {
		t.Fatalf("GitHubStartBind: %v", err)
	}
	state := stateFromURL(t, authURL)
	if _, err := uc.GitHubCallbackFor(ctx, "code-1", state, ""); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("匿名回调 want ErrBindForbidden, got %v", err)
	}

	authURL2, err := uc.GitHubStartBind(ctx, actor)
	if err != nil {
		t.Fatalf("GitHubStartBind #2: %v", err)
	}
	if _, err := uc.GitHubCallbackFor(ctx, "code-2", stateFromURL(t, authURL2), other); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("会话不匹配 want ErrBindForbidden, got %v", err)
	}

	// 未登录态调用绑定起点：不写 state。
	before := len(store.states)
	if _, err := uc.GitHubStartBind(ctx, ""); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("匿名起点 want ErrBindForbidden, got %v", err)
	}
	if len(store.states) != before {
		t.Fatal("匿名请求不应写入 OAuth state")
	}
}

func TestBindActorAllowedEdgeCases(t *testing.T) {
	ctx := bindContext()
	if bindActorAllowed(ctx, "", "u1") {
		t.Fatal("空 actor 不应通过")
	}
	if bindActorAllowed(ctx, "u1", "u2") {
		t.Fatal("不匹配 actor 不应通过")
	}
	if bindActorAllowed(ctx, "u1", "../evil") {
		t.Fatal("畸形 userID 不应通过")
	}
	if !bindActorAllowed(ctx, "01ABCDEFG", "01ABCDEFG") {
		t.Fatal("合法同会话应通过")
	}
	if !validUserID("user-1") || validUserID("../evil") || validUserID("") {
		t.Fatal("validUserID 边界不正确")
	}
}

// ---- F-04 v0.11 换绑邮箱：先验旧身份，再向新邮箱发确认链接 ----

// 未通过旧身份校验时，一律不能产生任何新邮箱确认链接。
func TestEmailChangeRequiresOldIdentity(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	u, err := store.EnsureUserByEmail(ctx, "old@example.com", "me", 0)
	if err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	actor := u.ID.String()

	if err := uc.RequestEmailChangeCode(ctx, "", "old@example.com"); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("匿名发码 want ErrBindForbidden, got %v", err)
	}
	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "new@example.com", "", ""); !errors.Is(err, ErrMagicTokenInvalid) {
		t.Fatalf("缺验证码 want ErrMagicTokenInvalid, got %v", err)
	}
	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "new@example.com", "", "000000"); !errors.Is(err, ErrMagicTokenInvalid) {
		t.Fatalf("错误验证码 want ErrMagicTokenInvalid, got %v", err)
	}
	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "OLD@example.com", "", "000000"); !errors.Is(err, ErrBindAlready) {
		t.Fatalf("同邮箱 want ErrBindAlready, got %v", err)
	}
	if len(ob.msgs) != 0 {
		t.Fatalf("校验未通过不应发信，got %d", len(ob.msgs))
	}
}

// 无密码账号：旧邮箱验证码 → 新邮箱确认链接 → 点链接覆盖邮箱，且不签发会话。
func TestEmailChangeWithCodeHappyPath(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	u, err := store.EnsureUserByEmail(ctx, "old@example.com", "me", 0)
	if err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	actor := u.ID.String()

	if err := uc.RequestEmailChangeCode(ctx, actor, "old@example.com"); err != nil {
		t.Fatalf("RequestEmailChangeCode: %v", err)
	}
	if len(ob.msgs) != 1 {
		t.Fatalf("want 1 code msg, got %d", len(ob.msgs))
	}
	code := codeFromOutbox(t, ob.msgs[0])

	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "new@example.com", "", code); err != nil {
		t.Fatalf("RequestEmailChange: %v", err)
	}
	if len(ob.msgs) != 2 {
		t.Fatalf("want 1 change link, got %d msgs", len(ob.msgs))
	}
	if !strings.Contains(ob.msgs[1].Payload, "/account/bind/email_change/"+actor) {
		t.Fatalf("outbox payload 缺少换绑意图：%s", ob.msgs[1].Payload)
	}
	// 验证码用后即焚：不能拿同一个码再申请一次换绑。
	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "other@example.com", "", code); !errors.Is(err, ErrMagicTokenInvalid) {
		t.Fatalf("验证码重放 want ErrMagicTokenInvalid, got %v", err)
	}

	sessionsBefore := len(store.sessions)
	res, err := uc.VerifyMagicLinkFor(ctx, tokenFromOutbox(t, ob.msgs[1]), actor)
	if err != nil {
		t.Fatalf("VerifyMagicLinkFor: %v", err)
	}
	if !res.BindOnly || res.BoundKind != "email_change" || res.Token != "" {
		t.Fatalf("换绑结果不正确：%+v", res)
	}
	if res.RedirectTo != "/account?bind=email_change&ok=1" {
		t.Fatalf("换绑落点不正确：%q", res.RedirectTo)
	}
	if len(store.sessions) != sessionsBefore {
		t.Fatalf("换绑不应创建新会话：%d → %d", sessionsBefore, len(store.sessions))
	}
	if store.byEmail["new@example.com"] == nil || store.byEmail["old@example.com"] != nil {
		t.Fatalf("邮箱未按预期替换：%+v", store.byEmail)
	}
	if len(store.users) != 1 {
		t.Fatalf("换绑不应新增 users 行，got %d", len(store.users))
	}
}

// 已设密码：必须提交当前密码，错误密码不发信，正确密码才签发确认链接。
func TestEmailChangeWithPassword(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	u, err := store.EnsureUserByEmail(ctx, "old@example.com", "me", 0)
	if err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	actor := u.ID.String()
	hash, err := bcrypt.GenerateFromPassword([]byte("s3cret-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	store.pwHash[actor] = string(hash)

	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "new@example.com", "wrong", ""); !errors.Is(err, ErrPasswordWrong) {
		t.Fatalf("错误密码 want ErrPasswordWrong, got %v", err)
	}
	if len(ob.msgs) != 0 {
		t.Fatalf("密码错误不应发信，got %d", len(ob.msgs))
	}
	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "new@example.com", "s3cret-pass", ""); err != nil {
		t.Fatalf("RequestEmailChange: %v", err)
	}
	if len(ob.msgs) != 1 || !strings.Contains(ob.msgs[0].Payload, "/account/bind/email_change/"+actor) {
		t.Fatalf("确认链接未按换绑意图签发：%+v", ob.msgs)
	}
}

// 目标邮箱被其它账号占用：申请阶段直接拒绝，不消耗用户的验证码流程。
func TestEmailChangeRejectsTakenEmail(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	u, err := store.EnsureUserByEmail(ctx, "old@example.com", "me", 0)
	if err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	if _, err := store.EnsureUserByEmail(ctx, "taken@example.com", "owner", 0); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	actor := u.ID.String()
	hash, _ := bcrypt.GenerateFromPassword([]byte("pw-123456"), bcrypt.MinCost)
	store.pwHash[actor] = string(hash)

	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "taken@example.com", "pw-123456", ""); !errors.Is(err, ErrBindConflict) {
		t.Fatalf("占用邮箱 want ErrBindConflict, got %v", err)
	}
	if len(ob.msgs) != 0 {
		t.Fatal("占用邮箱不应发信")
	}
}

// 换绑凭证不能挪用到别的会话：点击者必须是签发时的账号。
func TestEmailChangeLinkRejectsOtherSession(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	ob := &fakeOutbox{}
	uc := newTestUC(store, nil, ob)
	u, err := store.EnsureUserByEmail(ctx, "old@example.com", "me", 0)
	if err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	actor := u.ID.String()
	other := seedGitHubOnlyUser(t, store, "GH-OTHER")

	if err := uc.RequestEmailChangeCode(ctx, actor, "old@example.com"); err != nil {
		t.Fatalf("RequestEmailChangeCode: %v", err)
	}
	if err := uc.RequestEmailChange(ctx, actor, "old@example.com", "new@example.com", "", codeFromOutbox(t, ob.msgs[0])); err != nil {
		t.Fatalf("RequestEmailChange: %v", err)
	}
	if _, err := uc.VerifyMagicLinkFor(ctx, tokenFromOutbox(t, ob.msgs[1]), other); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("跨会话点击 want ErrBindForbidden, got %v", err)
	}
	if store.byEmail["old@example.com"] == nil || store.byEmail["new@example.com"] != nil {
		t.Fatalf("拒绝后邮箱不应变化：%+v", store.byEmail)
	}
}
func TestMalformedBindCredentialRejectedNotDowngraded(t *testing.T) {
	ctx := bindContext()
	store := newFakeStore()
	uc := newTestUC(store, nil, &fakeOutbox{})
	actor := seedGitHubOnlyUser(t, store, "GH-SEED")

	token := "malformed-token"
	if err := store.CreateMagicLink(ctx, &MagicLink{
		TokenHash: hashOf(token), Email: "x@example.com",
		RedirectTo: bindRedirectPrefix + "unknown-kind/" + actor,
		CreatedAt:  0, ExpiresAt: 9999999999,
	}); err != nil {
		t.Fatalf("seed malformed magic link: %v", err)
	}
	before := len(store.sessions)
	if _, err := uc.VerifyMagicLinkFor(ctx, token, actor); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("畸形绑定凭证 want ErrBindForbidden, got %v", err)
	}
	if len(store.sessions) != before {
		t.Fatalf("畸形凭证不应签发会话：%d → %d", before, len(store.sessions))
	}
}
