package cli

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/health"
)

// cli 包单测：真实 SQLite + 真实 migrations（参考 sqlite/sqlite_test.go 的 openTestDB），
// 注入真实的 sqlite.Repository 与 health.UseCase，外呼只用一个 fake Discoverer 顶掉。

type cliTestClock struct{ t time.Time }

func (c cliTestClock) Now() time.Time { return c.t }

var _ port.Clock = cliTestClock{}

// fakeDiscoverer 同时满足 health.FeedDiscoverer 与 cli.FeedVerifier；
// Candidates 恒为空，retry 无法解析时保持 abnormal（不发网络请求）。
type fakeDiscoverer struct {
	verify func(feedURL string) (bool, error)
}

func (f fakeDiscoverer) VerifyFeed(_ context.Context, feedURL string) (bool, error) {
	if f.verify != nil {
		return f.verify(feedURL)
	}
	return true, nil
}

func (f fakeDiscoverer) Candidates(_ context.Context, _ *model.Source) ([]port.FeedCandidate, error) {
	return nil, nil
}

var (
	_ health.FeedDiscoverer = fakeDiscoverer{}
	_ FeedVerifier          = fakeDiscoverer{}
)

// fakeGuard 原样返回 URL，把「规范化 / SSRF 预检」隔离在被测命令之外。
type fakeGuard struct{}

func (fakeGuard) NormalizeFeedURL(raw string) (string, error) { return raw, nil }
func (fakeGuard) NormalizeSiteURL(raw string) (string, error) { return raw, nil }

var _ URLGuard = fakeGuard{}

type testEnv struct {
	db   *sqlite.DB
	repo *sqlite.Repository
	deps Deps
}

func newTestEnv(t *testing.T, verify func(string) (bool, error)) *testEnv {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "migrations")
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(context.Background(), dir); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	clk := cliTestClock{t: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}
	repo := sqlite.NewRepository(db, clk)
	disc := fakeDiscoverer{verify: verify}
	uc := health.New(repo, nil, nil, disc, 5, clk)
	d := Deps{
		MigrationsDir: dir,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		DB:            db,
		Sources:       repo,
		Guard:         fakeGuard{},
		NewID:         func() string { return "new-id" },
		Now:           clk.Now,
		Health:        uc,
		Verifier:      disc,
		Admin:         repo,
	}
	return &testEnv{db: db, repo: repo, deps: d}
}

// captureStdout 捕获 Run 写到 os.Stdout 的输出（list-abnormal 输出格式断言）。
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	runErr := fn()
	_ = w.Close()
	out, _ := io.ReadAll(r)
	_ = r.Close()
	return string(out), runErr
}

// ---- migrate status：库落后于目录必须报出来 ----
// 曾经只按 1..当前版本 打印已应用迁移，开发机停在 0015 而代码已到 0017 时
// status 仍显示「一切正常」，据此判断分类行为会读到老 schema。

func TestMigrateStatusRevealsPending(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, nil)
	dir := env.deps.MigrationsDir
	status := func() (string, error) {
		return captureStdout(t, func() error { return Run(ctx, []string{"migrate", "status"}, env.deps) })
	}

	out, err := status()
	if err != nil || !strings.Contains(out, "已与迁移目录一致") {
		t.Fatalf("全应用时应报一致且 0 退出：err=%v\n%s", err, out)
	}

	if _, err := env.db.MigrateDown(ctx, dir, 15); err != nil {
		t.Fatalf("migrate down 15: %v", err)
	}
	out, err = status()
	if err == nil {
		t.Fatalf("有迁移待应用时 status 必须非零退出：\n%s", out)
	}
	for _, want := range []string{"待应用", "0016", "merge_blog_classification", "0017", "hot_path_indexes",
		"0018", "submission_ownership"} {
		if !strings.Contains(out, want) {
			t.Errorf("status 输出缺 %q：\n%s", want, out)
		}
	}
	if !strings.Contains(err.Error(), "库落后于代码") {
		t.Errorf("错误应点出落后的版本，实际：%v", err)
	}

	if _, err := env.db.MigrateUp(ctx, dir); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	if out, err = status(); err != nil || !strings.Contains(out, "已与迁移目录一致") {
		t.Fatalf("补齐后应回到一致：err=%v\n%s", err, out)
	}
}

func mustSaveSource(t *testing.T, env *testEnv, s *model.Source) {
	t.Helper()
	if err := env.repo.Save(context.Background(), s); err != nil {
		t.Fatalf("save source %s: %v", s.ID, err)
	}
}

func abnormalSource(id, feed string) *model.Source {
	return &model.Source{
		ID:                  model.SourceID(id),
		Name:                "名称-" + id,
		SiteURL:             "https://" + id + ".invalid/",
		FeedURL:             feed,
		Status:              model.BlogStatusAbnormal,
		ConsecutiveFailures: 5,
		LastFailureReason:   "404",
		CreatedAt:           1000,
	}
}

// ---- 参数校验（缺参 / 非法 role / 非法 field）----

func TestArgsValidation(t *testing.T) {
	env := newTestEnv(t, nil)
	cases := []struct {
		name string
		args []string
	}{
		{"verify-source 缺参", []string{"verify-source"}},
		{"verify-source 多参", []string{"verify-source", "a", "b", "c"}},
		{"retry 缺参", []string{"retry"}},
		{"retry 多参", []string{"retry", "a", "b"}},
		{"list-abnormal 带参", []string{"list-abnormal", "x"}},
		{"edit 缺参", []string{"edit", "s1", "name"}},
		{"edit 多参", []string{"edit", "s1", "name", "v", "extra"}},
		{"set-role 缺参", []string{"set-role", "u1"}},
		{"set-role 多参", []string{"set-role", "u1", "admin", "extra"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := Run(context.Background(), tc.args, env.deps); err == nil {
				t.Fatal("期望参数错误，得到 nil")
			}
		})
	}
}

// ---- set-role 枚举 + 落库（Q-10）----

func TestSetRoleValidationAndPersistence(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, nil)

	// 非法 role 一律拒绝（cli 层枚举校验，不写库）。
	for _, bad := range []string{"superadmin", "Admin", "root", ""} {
		if err := Run(ctx, []string{"set-role", "u1", bad}, env.deps); err == nil {
			t.Fatalf("非法 role %q 应报错", bad)
		}
	}

	// 插入用户（满足 X-02 C-01：github_id / email 至少一个非空）。
	if _, err := env.db.Write().ExecContext(ctx,
		`INSERT INTO users (id, github_id, display_name, role, status, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		"u1", "gh-u1", "用户1", "blogger", "active", 1000); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	// blogger → admin。
	if err := Run(ctx, []string{"set-role", "u1", "admin"}, env.deps); err != nil {
		t.Fatalf("set-role admin: %v", err)
	}
	if got := roleOf(t, env, "u1"); got != "admin" {
		t.Fatalf("role=%q, want admin", got)
	}
	// admin → blogger。
	if err := Run(ctx, []string{"set-role", "u1", "blogger"}, env.deps); err != nil {
		t.Fatalf("set-role blogger: %v", err)
	}
	if got := roleOf(t, env, "u1"); got != "blogger" {
		t.Fatalf("role=%q, want blogger", got)
	}
	// 不存在的用户。
	if err := Run(ctx, []string{"set-role", "nobody", "admin"}, env.deps); err == nil {
		t.Fatal("不存在的用户应报错（E-07-07）")
	}
}

func roleOf(t *testing.T, env *testEnv, id string) string {
	t.Helper()
	var role string
	if err := env.db.Read().QueryRowContext(context.Background(),
		`SELECT role FROM users WHERE id = ?`, id).Scan(&role); err != nil {
		t.Fatalf("read role: %v", err)
	}
	return role
}

// ---- edit 非法 field（含 tags，F-08 E-08-04）与非法 status 值 ----

func TestEditFieldValidation(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, nil)
	for _, bad := range []string{"tags", "tag", "unknown", "Tags"} {
		if err := Run(ctx, []string{"edit", "s1", bad, "v"}, env.deps); err == nil {
			t.Fatalf("非法 field %q 应报错", bad)
		}
	}
	// 非法 status 值属于参数校验，应在查库之前被拒。
	if err := Run(ctx, []string{"edit", "s1", "status", "broken"}, env.deps); err == nil {
		t.Fatal("非法 status 值应报错")
	}
}

// ---- list-abnormal 输出格式 ----

func TestListAbnormalOutputFormat(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, nil)
	mustSaveSource(t, env, abnormalSource("bad1", "https://bad1.invalid/feed.xml"))
	bad2 := abnormalSource("bad2", "https://bad2.invalid/atom.xml")
	bad2.Name = "第二异常"
	bad2.ConsecutiveFailures = 7
	bad2.LastFailureReason = "parse_error"
	mustSaveSource(t, env, bad2)
	// normal 源不应出现在异常列表。
	normal := abnormalSource("good1", "https://good1.invalid/feed.xml")
	normal.Status = model.BlogStatusNormal
	mustSaveSource(t, env, normal)

	out, err := captureStdout(t, func() error {
		return Run(ctx, []string{"list-abnormal"}, env.deps)
	})
	if err != nil {
		t.Fatalf("list-abnormal: %v", err)
	}
	for _, want := range []string{
		"异常源列表",
		"status=abnormal",
		"共 2 条",
		"ID\tNAME\tFEED_URL\t连续失败\t最近失败原因",
		"bad1\t名称-bad1\thttps://bad1.invalid/feed.xml\t5\t404",
		"bad2\t第二异常\thttps://bad2.invalid/atom.xml\t7\tparse_error",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q\n实际输出:\n%s", want, out)
		}
	}
	if strings.Contains(out, "good1") {
		t.Fatalf("normal 源不应出现在异常列表:\n%s", out)
	}

	// 空列表：打印「无异常源」。
	empty := newTestEnv(t, nil)
	outEmpty, err := captureStdout(t, func() error {
		return Run(ctx, []string{"list-abnormal"}, empty.deps)
	})
	if err != nil {
		t.Fatalf("empty list-abnormal: %v", err)
	}
	if !strings.Contains(outEmpty, "无异常源") {
		t.Fatalf("空列表应提示无异常源，实际:\n%s", outEmpty)
	}
}

// ---- verify-source：无效不覆盖原值 / 有效才更新（F-07 E-07-02/03）----

func TestVerifySourceInvalidKeepsFeed(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, func(string) (bool, error) { return false, nil })
	s := abnormalSource("s1", "https://s1.invalid/old.xml")
	s.Status = model.BlogStatusNormal
	mustSaveSource(t, env, s)

	if err := Run(ctx, []string{"verify-source", "s1", "https://s1.invalid/new.xml"}, env.deps); err == nil {
		t.Fatal("无效 feed 应报错")
	}
	cur, found, err := env.repo.SourceByID(ctx, "s1")
	if err != nil || !found {
		t.Fatalf("SourceByID: found=%v err=%v", found, err)
	}
	if cur.FeedURL != "https://s1.invalid/old.xml" {
		t.Fatalf("无效 feed 不应覆盖原值，得到 %q", cur.FeedURL)
	}
}

func TestVerifySourceValidUpdatesFeed(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, func(string) (bool, error) { return true, nil })
	s := abnormalSource("s1", "https://s1.invalid/old.xml")
	s.Status = model.BlogStatusNormal
	mustSaveSource(t, env, s)

	if err := Run(ctx, []string{"verify-source", "s1", "https://s1.invalid/new.xml"}, env.deps); err != nil {
		t.Fatalf("verify-source valid: %v", err)
	}
	cur, _, _ := env.repo.SourceByID(ctx, "s1")
	if cur.FeedURL != "https://s1.invalid/new.xml" {
		t.Fatalf("验证通过应更新 feed，得到 %q", cur.FeedURL)
	}
	if cur.Status != model.BlogStatusNormal || cur.ConsecutiveFailures != 0 {
		t.Fatalf("换 feed 后应回 normal / 清零计数: %+v", cur)
	}
}

// verify-source 不带新地址：只验证当前 feed，纯报告、不改状态。
func TestVerifySourceNoNewURL(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, func(string) (bool, error) { return true, nil })
	mustSaveSource(t, env, abnormalSource("s1", "https://s1.invalid/feed.xml"))
	out, err := captureStdout(t, func() error {
		return Run(ctx, []string{"verify-source", "s1"}, env.deps)
	})
	if err != nil {
		t.Fatalf("verify-source(no url): %v", err)
	}
	if !strings.Contains(out, "可解析") {
		t.Fatalf("应报告当前 feed 可解析，实际:\n%s", out)
	}
	cur, _, _ := env.repo.SourceByID(ctx, "s1")
	if cur.Status != model.BlogStatusAbnormal {
		t.Fatalf("纯验证不应改状态，得到 %s", cur.Status)
	}
}

// ---- retry ----

func TestRetryRecoversWhenFeedParses(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, func(string) (bool, error) { return true, nil })
	mustSaveSource(t, env, abnormalSource("s1", "https://s1.invalid/feed.xml"))
	if err := Run(ctx, []string{"retry", "s1"}, env.deps); err != nil {
		t.Fatalf("retry: %v", err)
	}
	cur, _, _ := env.repo.SourceByID(ctx, "s1")
	if cur.Status != model.BlogStatusNormal {
		t.Fatalf("当前 feed 可解析应恢复 normal，得到 %s", cur.Status)
	}
}

func TestRetryStaysAbnormalWhenUnparseable(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, func(string) (bool, error) { return false, nil })
	mustSaveSource(t, env, abnormalSource("s1", "https://s1.invalid/feed.xml"))
	if err := Run(ctx, []string{"retry", "s1"}, env.deps); err != nil {
		t.Fatalf("retry: %v", err)
	}
	cur, _, _ := env.repo.SourceByID(ctx, "s1")
	if cur.Status != model.BlogStatusAbnormal {
		t.Fatalf("无法解析且无候选应保持 abnormal，得到 %s", cur.Status)
	}
}

// ---- edit 成功路径（name / site / description / status）----

func TestEditUpdatesFields(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, nil)
	mustSaveSource(t, env, abnormalSource("s1", "https://s1.invalid/feed.xml"))

	for _, tc := range []struct{ field, value string }{
		{"name", "新名称"},
		{"site", "https://new.invalid/"},
		{"description", "新简介"},
		{"status", "offline"},
	} {
		if err := Run(ctx, []string{"edit", "s1", tc.field, tc.value}, env.deps); err != nil {
			t.Fatalf("edit %s: %v", tc.field, err)
		}
	}
	cur, _, _ := env.repo.SourceByID(ctx, "s1")
	if cur.Name != "新名称" || cur.SiteURL != "https://new.invalid/" ||
		cur.Description != "新简介" || cur.Status != model.BlogStatusOffline {
		t.Fatalf("字段未按预期更新: %+v", cur)
	}
	if cur.FeedURL != "https://s1.invalid/feed.xml" {
		t.Fatalf("编辑其他字段不应改 feed_url: %q", cur.FeedURL)
	}
}

// 组合根尚未补装配时，五个命令返回清晰错误而非调用 nil 接口 panic。
func TestAdminDepsMissingDoesNotPanic(t *testing.T) {
	d := Deps{}
	for _, args := range [][]string{
		{"verify-source", "s1"},
		{"retry", "s1"},
		{"list-abnormal"},
		{"edit", "s1", "name", "v"},
		{"set-role", "u1", "admin"},
	} {
		if err := Run(context.Background(), args, d); err == nil {
			t.Fatalf("%v 应返回「依赖未装配」错误", args)
		}
	}
}

// ---- verify-backup：快照完整性 / 约束 / 关键表 / 版本（T-5.2 / T-5.4）----

func TestVerifyBackupOK(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, nil)
	mustSeedVerifyData(t, env)

	// 用真实 sqlite.DB.Backup(VACUUM INTO) 生成一致性快照。
	snap := filepath.Join(t.TempDir(), "blogroam-20261114-120000.db")
	if err := env.db.Backup(ctx, snap); err != nil {
		t.Fatalf("backup: %v", err)
	}

	out, err := captureStdout(t, func() error {
		return Run(ctx, []string{"verify-backup", snap}, env.deps)
	})
	if err != nil {
		t.Fatalf("verify-backup: %v", err)
	}
	for _, want := range []string{
		"== verify-backup",
		"PRAGMA integrity_check = ok",
		"PRAGMA foreign_key_check = 0 处异常",
		"schema_migrations.MAX(version) = 20", // 0020：outbox 允许 bug_report（F-15）
		"blogs", "articles", "users", "sessions",
		"行数=",
		"数据读回样例",
		"结论：快照校验通过",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q\n实际输出:\n%s", want, out)
		}
	}

	// 恢复演练口径：把静止快照复制成独立恢复库后再校验一次，结论应一致。
	restored := filepath.Join(t.TempDir(), "restored.db")
	data, err := os.ReadFile(snap)
	if err != nil {
		t.Fatalf("read snap: %v", err)
	}
	if err := os.WriteFile(restored, data, 0o644); err != nil {
		t.Fatalf("write restored: %v", err)
	}
	outR, errR := captureStdout(t, func() error {
		return Run(ctx, []string{"verify-backup", restored}, env.deps)
	})
	if errR != nil {
		t.Fatalf("verify-backup(restored): %v", errR)
	}
	if !strings.Contains(outR, "结论：快照校验通过") {
		t.Fatalf("恢复库校验未通过:\n%s", outR)
	}
}

// mustSeedVerifyData 插入用户/会话/源/文章各一行，让关键表读回有真实数据且外键完整。
func mustSeedVerifyData(t *testing.T, env *testEnv) {
	t.Helper()
	ctx := context.Background()
	w := env.db.Write()
	if _, err := w.ExecContext(ctx,
		`INSERT INTO users (id, github_id, display_name, role, status, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		"u-drill", "gh-drill", "演练用户", "blogger", "active", 1000); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := w.ExecContext(ctx,
		`INSERT INTO sessions (id, user_id, token_hash, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
		"s-drill", "u-drill", "hash-drill", 1000, 2000); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	mustSaveSource(t, env, &model.Source{
		ID: model.SourceID("b-drill"), Name: "演练源",
		SiteURL: "https://drill.invalid/", FeedURL: "https://drill.invalid/feed.xml",
		Status: model.BlogStatusNormal, CreatedAt: 1000,
	})
	if _, err := w.ExecContext(ctx,
		`INSERT INTO articles (id, blog_id, url, normalized_url, title, published_at, first_seen_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"a-drill", "b-drill", "https://drill.invalid/p1", "https://drill.invalid/p1", "演练文章", 1000, 1000); err != nil {
		t.Fatalf("insert article: %v", err)
	}
}

func TestVerifyBackupArgsAndBadFile(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t, nil)
	for _, args := range [][]string{
		{"verify-backup"},
		{"verify-backup", "a", "b"},
	} {
		if err := Run(ctx, args, env.deps); err == nil {
			t.Fatalf("%v 期望参数错误，得到 nil", args)
		}
	}
	if err := Run(ctx, []string{"verify-backup", filepath.Join(t.TempDir(), "nope.db")}, env.deps); err == nil {
		t.Fatal("不存在的快照应报错")
	}
	bad := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(bad, []byte("this is not a sqlite database"), 0o644); err != nil {
		t.Fatalf("write bad file: %v", err)
	}
	if err := Run(ctx, []string{"verify-backup", bad}, env.deps); err == nil {
		t.Fatal("损坏的快照应报错")
	}
}
