package account

import (
	"context"
	"errors"
	"strings"
	"testing"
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

// 畸形绑定凭证必须明确拒绝，绝不能静默降级成普通登录（会意外签发会话）。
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

