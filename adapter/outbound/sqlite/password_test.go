package sqlite

import (
	"context"
	"testing"

	"blogroam/core/model"
	"blogroam/core/usecase/account"

	"golang.org/x/crypto/bcrypt"
)

// F-04 v0.6 密码凭证的持久化侧：真实迁移（0007 users.password_hash）+
// 临时 SQLite，验证哈希读写、标记列派生（HasPassword）与「账号不存在」口径。

func seedEmailUser(t *testing.T, db *DB, id, email string) {
	t.Helper()
	_, err := db.Write().Exec(`
INSERT INTO users (id, email, display_name, role, status, created_at)
VALUES (?, ?, ?, 'blogger', 'active', ?)`,
		id, email, "U-"+id, clk.t.Unix())
	if err != nil {
		t.Fatalf("seed user %s: %v", id, err)
	}
}

func TestAccountStorePasswordRoundtrip(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	seedEmailUser(t, db, "upw1", "pw@example.com")

	// 未设密码：Lookup 返回账号 + 空哈希。
	u, hash, err := store.LookupCredentialByEmail(ctx, "pw@example.com")
	if err != nil || u == nil || hash != "" || u.HasPassword {
		t.Fatalf("before set: user=%v hash=%q err=%v", u, hash, err)
	}

	// 写入 bcrypt 哈希后：可读回、明文/SHA-256 均不落库、HasPassword 派生为 true。
	bcryptHash, err := bcrypt.GenerateFromPassword([]byte("correct horse battery"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPasswordHash(ctx, model.UserID("upw1"), string(bcryptHash)); err != nil {
		t.Fatalf("SetPasswordHash: %v", err)
	}
	var stored string
	if err := db.Read().QueryRow(`SELECT password_hash FROM users WHERE id = 'upw1'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != string(bcryptHash) {
		t.Fatalf("stored hash mismatch: %q", stored)
	}
	if stored == "correct horse battery" || stored == testHash("correct horse battery") {
		t.Fatal("password must not be stored as plaintext or plain SHA-256")
	}

	u, hash, err = store.LookupCredentialByEmail(ctx, "pw@example.com")
	if err != nil || u == nil || hash != string(bcryptHash) || !u.HasPassword {
		t.Fatalf("after set: user=%v err=%v hash-match=%v", u, err, hash == string(bcryptHash))
	}
	if u.ID != model.UserID("upw1") || u.Email != "pw@example.com" || !u.HasEmail || u.HasGitHub {
		t.Fatalf("user view = %+v", u)
	}

	// 密码登录走 TouchLastLogin（last_login_at 有值）。
	if err := store.TouchLastLogin(ctx, model.UserID("upw1"), clk.t.Unix()); err != nil {
		t.Fatalf("TouchLastLogin: %v", err)
	}
	var lastLogin int64
	if err := db.Read().QueryRow(`SELECT last_login_at FROM users WHERE id = 'upw1'`).Scan(&lastLogin); err != nil {
		t.Fatal(err)
	}
	if lastLogin != clk.t.Unix() {
		t.Fatalf("last_login_at = %d, want %d", lastLogin, clk.t.Unix())
	}
}

func TestAccountStorePasswordNotFoundSemantics(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	seedEmailUser(t, db, "upw2", "pw2@example.com")

	// 邮箱无账号：Lookup 返回 (nil, "", nil)，不报错（防枚举口径）。
	u, hash, err := store.LookupCredentialByEmail(ctx, "ghost@example.com")
	if err != nil || u != nil || hash != "" {
		t.Fatalf("unknown email: user=%v hash=%q err=%v", u, hash, err)
	}

	// user_id 无账号：与绑定入口同口径 ErrBindForbidden。
	if _, err := store.PasswordHashOf(ctx, model.UserID("user-nonexistent")); err != account.ErrBindForbidden {
		t.Fatalf("PasswordHashOf unknown user: err = %v, want ErrBindForbidden", err)
	}
	if err := store.SetPasswordHash(ctx, model.UserID("user-nonexistent"), "x"); err != account.ErrBindForbidden {
		t.Fatalf("SetPasswordHash unknown user: err = %v, want ErrBindForbidden", err)
	}
	if err := store.TouchLastLogin(ctx, model.UserID("user-nonexistent"), 0); err != account.ErrBindForbidden {
		t.Fatalf("TouchLastLogin unknown user: err = %v, want ErrBindForbidden", err)
	}
}

func TestAccountStorePrincipalCarriesPasswordFlag(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	seedEmailUser(t, db, "upw3", "pw3@example.com")
	now := clk.t.Unix()

	// 未设密码的会话 → HasPassword=false。
	if err := store.CreateSession(ctx, &account.Session{
		UserID: model.UserID("upw3"), TokenHash: testHash("pw-session-1"),
		CreatedAt: now, ExpiresAt: now + 3600,
	}); err != nil {
		t.Fatal(err)
	}
	p, err := store.PrincipalByToken(ctx, testHash("pw-session-1"), now)
	if err != nil || p == nil || p.HasPassword {
		t.Fatalf("principal before password: %v err=%v", p, err)
	}

	bcryptHash, err := bcrypt.GenerateFromPassword([]byte("another password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPasswordHash(ctx, model.UserID("upw3"), string(bcryptHash)); err != nil {
		t.Fatal(err)
	}
	// 同一会话（不重建）→ HasPassword=true，供 /auth/me 反映最新状态。
	p, err = store.PrincipalByToken(ctx, testHash("pw-session-1"), now)
	if err != nil || p == nil || !p.HasPassword {
		t.Fatalf("principal after password: %v err=%v", p, err)
	}
}
