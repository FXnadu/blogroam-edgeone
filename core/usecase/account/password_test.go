package account

import (
	"context"
	"errors"
	"testing"

	"blogroam/core/model"

	"golang.org/x/crypto/bcrypt"
)

// F-04 v0.6 密码登录的用例层单测（内存 fake，零 DB / 零网络）。
// 覆盖：设置 → 登录闭环、三种失败形态统一 E-04-18 口径、改密需旧密码、
// 弱密码拒绝、未登录拒绝设密、redirect_to 白名单在密码登录同样生效。

const testPassword = "correct horse battery"

func newPasswordTestUC() (*UseCase, *fakeStore) {
	store := newFakeStore()
	return newTestUC(store, nil, &fakeOutbox{}), store
}

// ensureEmailUser 走真实入口（验证码链路）建号，避免绕过用例语义。
func ensureEmailUser(t *testing.T, uc *UseCase, store *fakeStore, email string) *User {
	t.Helper()
	u, err := store.EnsureUserByEmail(context.Background(), email, "Tester", 0)
	if err != nil {
		t.Fatalf("ensure user: %v", err)
	}
	return u
}

func TestPasswordSetThenLogin(t *testing.T) {
	ctx := context.Background()
	uc, store := newPasswordTestUC()
	u := ensureEmailUser(t, uc, store, "pw@example.com")

	// 首次设置：无旧密码，登录会话即证明。
	if err := uc.SetPassword(ctx, u.ID.String(), "", testPassword); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	// 哈希是 bcrypt 而非明文 / SHA-256。
	hash := store.pwHash[u.ID.String()]
	if hash == "" || hash == testPassword || hash == hashOf(testPassword) {
		t.Fatalf("password must be stored as bcrypt hash, got %q", hash)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(testPassword)); err != nil {
		t.Fatalf("stored hash does not verify: %v", err)
	}

	// 密码登录成功：建会话、返回净化后的落点、Principal 带 HasPassword。
	res, err := uc.LoginPassword(ctx, "PW@Example.com", testPassword, "/dashboard")
	if err != nil {
		t.Fatalf("LoginPassword: %v", err)
	}
	if res.Token == "" || res.Principal == nil || res.Principal.ID != u.ID {
		t.Fatalf("bad LoginResult: %+v", res)
	}
	if res.Principal.HasPassword != true {
		t.Fatal("Principal.HasPassword must be true after setting a password")
	}
	if res.RedirectTo != "/dashboard" {
		t.Fatalf("redirect_to = %q, want /dashboard", res.RedirectTo)
	}
}

func TestPasswordLoginFailuresUniform(t *testing.T) {
	ctx := context.Background()
	uc, store := newPasswordTestUC()
	u := ensureEmailUser(t, uc, store, "pw2@example.com")
	if err := uc.SetPassword(ctx, u.ID.String(), "", testPassword); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}

	cases := []struct {
		name, email, password string
	}{
		{"wrong password", "pw2@example.com", "wrong password"},
		{"unknown email", "ghost@example.com", testPassword},
		{"no password set", "nopw@example.com", testPassword},
		{"empty password", "pw2@example.com", ""},
	}
	for _, c := range cases {
		if c.name == "no password set" {
			ensureEmailUser(t, uc, store, c.email)
		}
		_, err := uc.LoginPassword(ctx, c.email, c.password, "/")
		if !errors.Is(err, ErrPasswordLogin) {
			t.Fatalf("%s: err = %v, want ErrPasswordLogin", c.name, err)
		}
	}

	// 邮箱非法走既有 E-04-05 口径。
	if _, err := uc.LoginPassword(ctx, "not-an-email", testPassword, "/"); !errors.Is(err, ErrInvalidEmail) {
		t.Fatalf("invalid email: err = %v, want ErrInvalidEmail", err)
	}
}

func TestPasswordLoginRedirectWhitelist(t *testing.T) {
	ctx := context.Background()
	uc, store := newPasswordTestUC()
	u := ensureEmailUser(t, uc, store, "pw3@example.com")
	if err := uc.SetPassword(ctx, u.ID.String(), "", testPassword); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	res, err := uc.LoginPassword(ctx, "pw3@example.com", testPassword, "https://evil.example")
	if err != nil {
		t.Fatalf("LoginPassword: %v", err)
	}
	if res.RedirectTo != "/" {
		t.Fatalf("redirect_to = %q, want / (whitelist fallback)", res.RedirectTo)
	}
}

func TestSetPasswordRules(t *testing.T) {
	ctx := context.Background()
	uc, store := newPasswordTestUC()
	u := ensureEmailUser(t, uc, store, "pw4@example.com")

	// 弱密码：过短 / 超过 bcrypt 72 字节上限。
	for _, bad := range []string{"short", string(make([]byte, 73))} {
		if err := uc.SetPassword(ctx, u.ID.String(), "", bad); !errors.Is(err, ErrPasswordWeak) {
			t.Fatalf("weak password %q: err = %v, want ErrPasswordWeak", "<len>", err)
		}
	}

	// 未登录（actorID 为空）拒绝。
	if err := uc.SetPassword(ctx, "", "", testPassword); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("anonymous SetPassword: err = %v, want ErrBindForbidden", err)
	}

	// 账号不存在：Store 层 ErrBindForbidden（与绑定入口同口径）。
	if err := uc.SetPassword(ctx, "user-nonexistent", "", testPassword); !errors.Is(err, ErrBindForbidden) {
		t.Fatalf("unknown actor: err = %v, want ErrBindForbidden", err)
	}
}

func TestSetPasswordChangeRequiresCurrent(t *testing.T) {
	ctx := context.Background()
	uc, store := newPasswordTestUC()
	u := ensureEmailUser(t, uc, store, "pw5@example.com")
	if err := uc.SetPassword(ctx, u.ID.String(), "", testPassword); err != nil {
		t.Fatalf("initial SetPassword: %v", err)
	}

	// 修改时旧密码错误 → ErrPasswordWrong（E-04-20），新哈希不落库。
	if err := uc.SetPassword(ctx, u.ID.String(), "wrong current", "new password 42"); !errors.Is(err, ErrPasswordWrong) {
		t.Fatalf("wrong current: err = %v, want ErrPasswordWrong", err)
	}
	if store.pwHash[u.ID.String()] == "" || !bcryptOk(t, store.pwHash[u.ID.String()], testPassword) {
		t.Fatal("hash must be unchanged after rejected change")
	}

	// 旧密码正确 → 覆盖成功，新密码可登录、旧密码不可。
	if err := uc.SetPassword(ctx, u.ID.String(), testPassword, "new password 42"); err != nil {
		t.Fatalf("change SetPassword: %v", err)
	}
	if _, err := uc.LoginPassword(ctx, "pw5@example.com", testPassword, "/"); !errors.Is(err, ErrPasswordLogin) {
		t.Fatalf("old password must stop working, err = %v", err)
	}
	if _, err := uc.LoginPassword(ctx, "pw5@example.com", "new password 42", "/"); err != nil {
		t.Fatalf("new password must work: %v", err)
	}
}

func bcryptOk(t *testing.T, hash, password string) bool {
	t.Helper()
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func TestPasswordLoginDisabledAccountRejected(t *testing.T) {
	ctx := context.Background()
	uc, store := newPasswordTestUC()
	u := ensureEmailUser(t, uc, store, "pw6@example.com")
	if err := uc.SetPassword(ctx, u.ID.String(), "", testPassword); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	// issueSession 只放行 active 账号（与其它登录方式一致）。
	// ensureEmailUser 返回副本，禁用状态要写回 store 内部的行。
	store.byEmail["pw6@example.com"].Status = model.AccountDisabled
	if _, err := uc.LoginPassword(ctx, "pw6@example.com", testPassword, "/"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("disabled account: err = %v, want ErrUnauthenticated", err)
	}
}
