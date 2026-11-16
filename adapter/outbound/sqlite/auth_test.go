package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"testing"

	"blogroam/core/model"
	"blogroam/core/usecase/account"
)

// T-2.1~T-2.3 持久化侧：真实迁移 + 临时 SQLite，验证 token 只存哈希、
// 条件更新只命中一次、session revoke 只影响当前会话。复用 sqlite_test.go
// 的 openTestDB / clk（同一包）。

func testHash(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func TestAccountStoreMagicLinkStoresOnlyTokenHash(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	now := clk.t.Unix()

	plain := "magic-plaintext-token-never-store-me"
	h := testHash(plain)
	if err := store.CreateMagicLink(ctx, &account.MagicLink{
		TokenHash: h, Email: "user@example.com", RedirectTo: "/dashboard",
		CreatedAt: now, ExpiresAt: now + 900,
	}); err != nil {
		t.Fatalf("CreateMagicLink: %v", err)
	}
	var stored string
	if err := db.Read().QueryRow(`SELECT token_hash FROM magic_links`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != h {
		t.Fatalf("token_hash = %q, want sha256 hex %q", stored, h)
	}
	var plaintextRows int
	if err := db.Read().QueryRow(`SELECT count(*) FROM magic_links WHERE token_hash = ?`, plain).Scan(&plaintextRows); err != nil {
		t.Fatal(err)
	}
	if plaintextRows != 0 {
		t.Fatal("plaintext magic-link token must never be persisted")
	}
}

func TestAccountStoreMagicLinkConditionalUpdateHitsOnce(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	now := clk.t.Unix()
	h := testHash("token-replay-1")
	if err := store.CreateMagicLink(ctx, &account.MagicLink{
		TokenHash: h, Email: "a@example.com", RedirectTo: "/blogs",
		CreatedAt: now, ExpiresAt: now + 900,
	}); err != nil {
		t.Fatal(err)
	}

	first, res1, err := store.ConsumeMagicLink(ctx, h, now)
	if err != nil || res1 != account.ConsumeOK || first == nil {
		t.Fatalf("first consume: res=%v err=%v", res1, err)
	}
	if first.Email != "a@example.com" || first.RedirectTo != "/blogs" {
		t.Fatalf("consumed link = %+v", first)
	}
	// 第二次消费（重放）必须未命中，且 used_at 非空。
	second, res2, err := store.ConsumeMagicLink(ctx, h, now)
	if err != nil || res2 != account.ConsumeReplayed || second != nil {
		t.Fatalf("second consume: res=%v err=%v link=%+v", res2, err, second)
	}
	var used int64
	if err := db.Read().QueryRow(`SELECT COALESCE(used_at, 0) FROM magic_links WHERE token_hash = ?`, h).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if used != now {
		t.Fatalf("used_at = %d, want %d", used, now)
	}
	// 伪造 token → 不存在
	_, res3, err := store.ConsumeMagicLink(ctx, testHash("forged"), now)
	if err != nil || res3 != account.ConsumeNotFound {
		t.Fatalf("forged token: res=%v err=%v", res3, err)
	}
	// 过期 token（expires_at <= now）→ 过期
	expiredHash := testHash("expired-token")
	if err := store.CreateMagicLink(ctx, &account.MagicLink{
		TokenHash: expiredHash, Email: "b@example.com", RedirectTo: "/",
		CreatedAt: now - 1000, ExpiresAt: now - 1,
	}); err != nil {
		t.Fatal(err)
	}
	_, res4, err := store.ConsumeMagicLink(ctx, expiredHash, now)
	if err != nil || res4 != account.ConsumeExpired {
		t.Fatalf("expired token: res=%v err=%v", res4, err)
	}
}

func TestAccountStoreConsumeMagicLinkByCode(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	now := clk.t.Unix()

	// 同邮箱两条有效凭证 + 一条别的邮箱的（验证按 email 过滤）。
	for i, tok := range []string{"code-token-1", "code-token-2"} {
		if err := store.CreateMagicLink(ctx, &account.MagicLink{
			TokenHash: testHash(tok), Email: "coder@example.com", RedirectTo: "/blogs",
			CreatedAt: now - int64(i), ExpiresAt: now + 900,
		}); err != nil {
			t.Fatal(err)
		}
	}
	otherHash := testHash("other-email-token")
	if err := store.CreateMagicLink(ctx, &account.MagicLink{
		TokenHash: otherHash, Email: "other@example.com", RedirectTo: "/",
		CreatedAt: now, ExpiresAt: now + 900,
	}); err != nil {
		t.Fatal(err)
	}

	// 错码 → NotFound；别的邮箱用同码也不得命中（按 email + code 联合匹配）。
	_, res, err := store.ConsumeMagicLinkByCode(ctx, "coder@example.com", "000000", now)
	if err != nil || res != account.ConsumeNotFound {
		t.Fatalf("wrong code: res=%v err=%v", res, err)
	}
	otherCode := account.CodeOfTokenHash(otherHash)
	_, res, err = store.ConsumeMagicLinkByCode(ctx, "coder@example.com", otherCode, now)
	if err != nil || res != account.ConsumeNotFound {
		t.Fatalf("other email's code must not match: res=%v err=%v", res, err)
	}

	// 正确验证码（取较旧一条，验证「倒序匹配最新」不误伤旧凭证可用性）→ OK。
	olderCode := account.CodeOfTokenHash(testHash("code-token-1"))
	ml, res, err := store.ConsumeMagicLinkByCode(ctx, "coder@example.com", olderCode, now)
	if err != nil || res != account.ConsumeOK || ml == nil {
		t.Fatalf("valid code: res=%v err=%v ml=%+v", res, err, ml)
	}
	if ml.Email != "coder@example.com" || ml.TokenHash != testHash("code-token-1") {
		t.Fatalf("consumed wrong row: %+v", ml)
	}

	// 用后即焚：验证码重放 → Replay；链接也同时作废 → Replay。
	_, res, err = store.ConsumeMagicLinkByCode(ctx, "coder@example.com", olderCode, now)
	if err != nil || res != account.ConsumeReplayed {
		t.Fatalf("code replay: res=%v err=%v", res, err)
	}
	_, res, err = store.ConsumeMagicLink(ctx, testHash("code-token-1"), now)
	if err != nil || res != account.ConsumeReplayed {
		t.Fatalf("link after code: res=%v err=%v", res, err)
	}

	// 过期凭证：码对但已过 TTL → Expired。
	expiredHash := testHash("code-expired")
	if err := store.CreateMagicLink(ctx, &account.MagicLink{
		TokenHash: expiredHash, Email: "coder@example.com", RedirectTo: "/",
		CreatedAt: now - 1000, ExpiresAt: now - 1,
	}); err != nil {
		t.Fatal(err)
	}
	_, res, err = store.ConsumeMagicLinkByCode(ctx, "coder@example.com",
		account.CodeOfTokenHash(expiredHash), now)
	if err != nil || res != account.ConsumeExpired {
		t.Fatalf("expired code: res=%v err=%v", res, err)
	}
}

func TestAccountStoreOAuthStateConditionalUpdateHitsOnce(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	now := clk.t.Unix()
	h := testHash("oauth-state-1")
	if err := store.CreateOAuthState(ctx, &account.OAuthState{
		StateHash: h, Verifier: "pkce-verifier-plaintext", RedirectTo: "/admin",
		CreatedAt: now, ExpiresAt: now + 600,
	}); err != nil {
		t.Fatal(err)
	}
	// state 只存哈希；PKCE verifier 按规格明文存（短 TTL、一次性、不进日志）。
	var stateHash, verifier string
	if err := db.Read().QueryRow(`SELECT state_hash, pkce_verifier FROM oauth_states`).
		Scan(&stateHash, &verifier); err != nil {
		t.Fatal(err)
	}
	if stateHash != h {
		t.Fatalf("state_hash = %q, want %q", stateHash, h)
	}
	if verifier != "pkce-verifier-plaintext" {
		t.Fatalf("pkce_verifier = %q (must be replayable to GitHub)", verifier)
	}

	st, res1, err := store.ConsumeOAuthState(ctx, h, now)
	if err != nil || res1 != account.ConsumeOK || st == nil {
		t.Fatalf("first consume: res=%v err=%v", res1, err)
	}
	if st.Verifier != "pkce-verifier-plaintext" || st.RedirectTo != "/admin" {
		t.Fatalf("consumed state = %+v", st)
	}
	_, res2, err := store.ConsumeOAuthState(ctx, h, now)
	if err != nil || res2 != account.ConsumeReplayed {
		t.Fatalf("replayed state: res=%v err=%v", res2, err)
	}
	var consumed int64
	if err := db.Read().QueryRow(`SELECT COALESCE(consumed_at, 0) FROM oauth_states WHERE state_hash = ?`, h).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	if consumed != now {
		t.Fatalf("consumed_at = %d, want %d", consumed, now)
	}
}

func TestAccountStoreSessionRevokeOnlyCurrentSession(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	now := clk.t.Unix()

	user, err := store.EnsureUserByEmail(ctx, "owner@example.com", "owner", now)
	if err != nil {
		t.Fatalf("EnsureUserByEmail: %v", err)
	}
	if user.Role != "blogger" || user.Status != "active" {
		t.Fatalf("first login should create active blogger: %+v", user)
	}
	// 再次登录同一邮箱：仍是同一账号（E-04-14 幂等）。
	user2, err := store.EnsureUserByEmail(ctx, "owner@example.com", "owner", now+1)
	if err != nil || user2.ID != user.ID {
		t.Fatalf("repeat login must reuse account: %v / %+v", err, user2)
	}

	tokA, tokB := "session-token-A", "session-token-B"
	hashA, hashB := testHash(tokA), testHash(tokB)
	expires := now + 30*24*3600
	for _, h := range []string{hashA, hashB} {
		if err := store.CreateSession(ctx, &account.Session{
			UserID: user.ID, TokenHash: h, CreatedAt: now, ExpiresAt: expires,
		}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
	}
	// sessions 表只存哈希，明文绝不落库。
	var plaintextRows int
	if err := db.Read().QueryRow(`SELECT count(*) FROM sessions WHERE token_hash = ?`, tokA).Scan(&plaintextRows); err != nil {
		t.Fatal(err)
	}
	if plaintextRows != 0 {
		t.Fatal("plaintext session token must never be persisted")
	}

	ok, err := store.RevokeSession(ctx, hashA, now+2)
	if err != nil || !ok {
		t.Fatalf("RevokeSession: ok=%v err=%v", ok, err)
	}
	if p, err := store.PrincipalByToken(ctx, hashA, now+2); err != nil || p != nil {
		t.Fatalf("revoked session must not authenticate: p=%+v err=%v", p, err)
	}
	p, err := store.PrincipalByToken(ctx, hashB, now+2)
	if err != nil || p == nil || p.ID != user.ID || p.Role != "blogger" {
		t.Fatalf("other session must survive: p=%+v err=%v", p, err)
	}
	// 重复 revoke 返回 false（终态）。
	if ok, err := store.RevokeSession(ctx, hashA, now+3); err != nil || ok {
		t.Fatalf("second revoke: ok=%v err=%v", ok, err)
	}
	// 过期会话不认。
	if p, err := store.PrincipalByToken(ctx, hashB, expires); err != nil || p != nil {
		t.Fatalf("expired session must not authenticate: p=%+v err=%v", p, err)
	}
}

// T-04-18 注销账号（F-04 v0.12）：名下博客归档（archived_at 非空），
// 旧文章保留可访问，不再抓取更新；认领撤销，断开归属关系。
func TestDeleteAccountDataArchivesBlogsRevokesClaims(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	now := clk.t.Unix()

	// 前置数据在单事务内写入，避免连接池 autocommit 下的外键可见性问题。
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec: %v\nSQL: %s", err, q)
		}
	}

	// 注销目标用户。
	mustExec(`INSERT INTO users (id, email, display_name, role, status, created_at)
		VALUES (?, ?, ?, 'blogger', 'active', ?)`,
		"u-owner", "owner@example.com", "Owner", now)

	// submitted 博客：用户提交并认领，含 2 篇文章各 1 个标签。
	mustExec(`INSERT INTO blogs (id, name, site_url, feed_url, status, origin, created_at)
		VALUES (?, ?, ?, ?, 'normal', 'submitted', ?)`,
		"b-submitted", "Submitted Blog", "https://submitted.invalid/",
		"https://submitted.invalid/feed.xml", now)
	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		VALUES (?, ?, ?, 'rss_challenge', ?, 'claimed', ?)`,
		"c-submitted", "b-submitted", "u-owner", "BR-sub", now)
	mustExec(`INSERT INTO articles (id, blog_id, url, normalized_url, title, published_at, first_seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"a-1", "b-submitted", "https://submitted.invalid/p1",
		"submitted.invalid/p1", "Post 1", now, now)
	mustExec(`INSERT INTO articles (id, blog_id, url, normalized_url, title, published_at, first_seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"a-2", "b-submitted", "https://submitted.invalid/p2",
		"submitted.invalid/p2", "Post 2", now, now)
	mustExec(`INSERT INTO tags (tag) VALUES (?)`, "go")
	mustExec(`INSERT INTO tags (tag) VALUES (?)`, "rss")
	mustExec(`INSERT INTO article_tags (article_id, tag) VALUES (?, ?)`, "a-1", "go")
	mustExec(`INSERT INTO article_tags (article_id, tag) VALUES (?, ?)`, "a-2", "rss")

	// curated 博客：平台公共内容，用户也认领了。
	mustExec(`INSERT INTO blogs (id, name, site_url, feed_url, status, origin, created_at)
		VALUES (?, ?, ?, ?, 'normal', 'curated', ?)`,
		"b-curated", "Curated Blog", "https://curated.invalid/",
		"https://curated.invalid/feed.xml", now)
	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		VALUES (?, ?, ?, 'rss_challenge', ?, 'claimed', ?)`,
		"c-curated", "b-curated", "u-owner", "BR-cur", now)

	// 另一个用户关注了 submitted 博客，注销后关注关系保留。
	mustExec(`INSERT INTO users (id, email, display_name, role, status, created_at)
		VALUES (?, ?, ?, 'blogger', 'active', ?)`,
		"u-other", "other@example.com", "Other", now)
	mustExec(`INSERT INTO user_blog_states (user_id, blog_id, state, created_at, state_changed_at)
		VALUES (?, ?, 'following', ?, ?)`, "u-other", "b-submitted", now, now)

	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed tx: %v", err)
	}

	countRow := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.Read().QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatalf("count: %v\nSQL: %s", err, q)
		}
		return n
	}

	// 执行注销。
	if err := store.DeleteAccountData(ctx, "u-owner", "owner@example.com", now); err != nil {
		t.Fatalf("DeleteAccountData: %v", err)
	}

	// 博客、文章、标签全部保留（不删除），且被归档（archived_at 非空）。
	for _, blogID := range []string{"b-submitted", "b-curated"} {
		if n := countRow(`SELECT COUNT(*) FROM blogs WHERE id = ?`, blogID); n != 1 {
			t.Fatalf("blog %s should be kept, got %d rows", blogID, n)
		}
		var archivedAt sql.NullInt64
		if err := db.Read().QueryRow(
			`SELECT archived_at FROM blogs WHERE id = ?`, blogID).Scan(&archivedAt); err != nil {
			t.Fatalf("load archived_at for %s: %v", blogID, err)
		}
		if !archivedAt.Valid || archivedAt.Int64 != now {
			t.Fatalf("blog %s should be archived at %d, got %v", blogID, now, archivedAt)
		}
	}
	if n := countRow(`SELECT COUNT(*) FROM articles WHERE blog_id = ?`, "b-submitted"); n != 2 {
		t.Fatalf("articles should be kept, got %d", n)
	}
	if n := countRow(`SELECT COUNT(*) FROM article_tags WHERE article_id IN ('a-1','a-2')`); n != 2 {
		t.Fatalf("article_tags should be kept, got %d", n)
	}

	// 两条认领都应被撤销（status = revoked）。
	for _, claimID := range []string{"c-submitted", "c-curated"} {
		var status string
		if err := db.Read().QueryRow(
			`SELECT status FROM claims WHERE id = ?`, claimID).Scan(&status); err != nil {
			t.Fatalf("load claim %s: %v", claimID, err)
		}
		if status != "revoked" {
			t.Fatalf("claim %s should be revoked, got %q", claimID, status)
		}
	}

	// 其他用户对 submitted 博客的关注关系保留。
	if n := countRow(`SELECT COUNT(*) FROM user_blog_states WHERE blog_id = ?`, "b-submitted"); n != 1 {
		t.Fatalf("other user's following should be kept, got %d", n)
	}

	// users 行匿名化。
	var role, status string
	if err := db.Read().QueryRow(
		`SELECT role, status FROM users WHERE id = ?`, "u-owner").Scan(&role, &status); err != nil {
		t.Fatalf("load user after close: %v", err)
	}
	if role != "blogger" || status != "disabled" {
		t.Fatalf("user should be disabled blogger, got role=%q status=%q", role, status)
	}
}

// X-02 §7：到期凭证与终态会话的保留期清理（TTL 从逻辑判定补成真实删除）。
//
// 这个测试同时钉住两个方向的错误：
//   - 「行永不删」：magic_links / oauth_states / sessions 会随注册年限单调增长，
//     按邮箱回看候选凭证行越来越慢；
//   - 「删得太狠」：已消费 / 已过期的行正是 E-04-08 重放与 E-04-09 过期的判定
//     依据，cutoff 之前的 grace 窗口（默认 AUTH_RETENTION_DAYS = 7 天）必须留住
//     它们，只更老的才删。
func TestAccountStorePurgeExpired(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewAccountStore(db)
	seedUser(t, db, "u1")
	now := clk.t.Unix()
	cutoff := now - 7*24*3600

	// 四种会话：活跃、过期早已超 grace、撤销很久但本身未过期、撤销仍在 grace 内。
	liveSession := testHash("sess-live")
	expiredSession := testHash("sess-expired-old")
	revokedOldSession := testHash("sess-revoked-old")
	revokedNewSession := testHash("sess-revoked-new")
	sessions := []struct {
		hash      string
		createdAt int64
		expiresAt int64
		scope     model.SessionScope
		revokedAt int64 // ≤0 表示不撤销
	}{
		{liveSession, now - 86400, now + 86400, model.ScopeConsole, 0},
		{expiredSession, cutoff - 2*86400, cutoff - 86400, model.ScopeReader, 0},
		{revokedOldSession, cutoff - 86400, now + 3*86400, model.ScopeConsole, cutoff - 1},
		{revokedNewSession, now - 2*86400, now + 3*86400, model.ScopeReader, now - 86400},
	}
	for _, s := range sessions {
		if err := store.CreateSession(ctx, &account.Session{
			UserID: "u1", TokenHash: s.hash, CreatedAt: s.createdAt,
			ExpiresAt: s.expiresAt, Scope: s.scope,
		}); err != nil {
			t.Fatalf("CreateSession %s: %v", s.hash, err)
		}
		if s.revokedAt > 0 {
			// RevokeSession 以 now 同时作为 revoked_at 落库，故把「撤销时刻」当 now 传入。
			ok, err := store.RevokeSession(ctx, s.hash, s.revokedAt)
			if err != nil || !ok {
				t.Fatalf("RevokeSession %s: ok=%v err=%v", s.hash, ok, err)
			}
		}
	}

	// 验证码：刚用过（grace 内）、用过且早于 cutoff、过期但未超 cutoff、过期已久。
	usedRecently := testHash("ml-used-new")
	usedLongAgo := testHash("ml-used-old")
	expiredRecent := testHash("ml-expired-new")
	expiredLongAgo := testHash("ml-expired-old")
	magics := []struct {
		hash      string
		createdAt int64
		consumeAt int64 // ≤0 表示不消费
	}{
		{usedRecently, now - 2*86400, now - 2*86400 + 60},
		{usedLongAgo, cutoff - 2*86400, cutoff - 86400},
		{expiredRecent, now - 3600, 0},
		{expiredLongAgo, cutoff - 86400, 0},
	}
	for _, m := range magics {
		createdAt, expiresAt := m.createdAt, m.createdAt+900
		if m.consumeAt > 0 {
			expiresAt = m.consumeAt + 900
		}
		if err := store.CreateMagicLink(ctx, &account.MagicLink{
			Email: "u1@example.com", TokenHash: m.hash,
			CreatedAt: createdAt, ExpiresAt: expiresAt, Scope: model.ScopeReader,
		}); err != nil {
			t.Fatalf("CreateMagicLink %s: %v", m.hash, err)
		}
		if m.consumeAt > 0 {
			if _, res, err := store.ConsumeMagicLink(ctx, m.hash, m.consumeAt); err != nil || res != account.ConsumeOK {
				t.Fatalf("consume %s: res=%v err=%v", m.hash, res, err)
			}
		}
	}

	stateActive := testHash("os-active")
	stateExpiredLongAgo := testHash("os-expired-old")
	for _, s := range []struct {
		hash      string
		createdAt int64
	}{
		{stateActive, now},
		{stateExpiredLongAgo, cutoff - 86400},
	} {
		if err := store.CreateOAuthState(ctx, &account.OAuthState{
			StateHash: s.hash, CreatedAt: s.createdAt, ExpiresAt: s.createdAt + 600, Scope: "reader",
		}); err != nil {
			t.Fatalf("CreateOAuthState %s: %v", s.hash, err)
		}
	}

	rows, err := store.PurgeExpired(ctx, cutoff)
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if rows.Sessions != 2 || rows.MagicLinks != 2 || rows.OAuthStates != 1 {
		t.Fatalf("purged rows = %+v, want sessions=2 magic=2 states=1", rows)
	}

	has := func(table, col, hash string) bool {
		t.Helper()
		var n int
		q := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s = ?`, table, col)
		if err := db.Read().QueryRow(q, hash).Scan(&n); err != nil {
			t.Fatalf("count %s.%s: %v", table, col, err)
		}
		return n > 0
	}
	for _, tc := range []struct {
		table, col, hash string
		want             bool
	}{
		{"sessions", "token_hash", liveSession, true},
		{"sessions", "token_hash", expiredSession, false},
		{"sessions", "token_hash", revokedOldSession, false},
		{"sessions", "token_hash", revokedNewSession, true},
		{"magic_links", "token_hash", usedRecently, true},
		{"magic_links", "token_hash", usedLongAgo, false},
		{"magic_links", "token_hash", expiredRecent, true},
		{"magic_links", "token_hash", expiredLongAgo, false},
		{"oauth_states", "state_hash", stateActive, true},
		{"oauth_states", "state_hash", stateExpiredLongAgo, false},
	} {
		if got := has(tc.table, tc.col, tc.hash); got != tc.want {
			t.Errorf("%s %s: row present = %v, want %v", tc.table, tc.hash, got, tc.want)
		}
	}

	// grace 窗口留下的行，语义仍要能区分「用过」「过期」，不能塌成「不存在」。
	if _, res, err := store.ConsumeMagicLink(ctx, usedRecently, now); err != nil || res != account.ConsumeReplayed {
		t.Errorf("recently used link: res=%v err=%v, want Replayed (E-04-08)", res, err)
	}
	if _, res, err := store.ConsumeMagicLink(ctx, expiredRecent, now); err != nil || res != account.ConsumeExpired {
		t.Errorf("recently expired link: res=%v err=%v, want Expired (E-04-09)", res, err)
	}
	if _, res, err := store.ConsumeMagicLink(ctx, usedLongAgo, now); err != nil || res != account.ConsumeNotFound {
		t.Errorf("purged link: res=%v err=%v, want NotFound", res, err)
	}

	// 幂等：再跑一轮不应删到仍在 grace 内的行。
	again, err := store.PurgeExpired(ctx, cutoff)
	if err != nil {
		t.Fatalf("PurgeExpired again: %v", err)
	}
	if again.Sessions+again.MagicLinks+again.OAuthStates != 0 {
		t.Errorf("second purge deleted %+v, want nothing", again)
	}
}
