// Package cli 是 driving 适配器：admin 运维命令的解析与执行（结构 §4：
// 复用 serve / crawl 的同一套装配，不引入新边界 / T-5.5）。
//
// 分层口径：本包只做「参数解析 → 用例调用 → 输出」，全部具体实现
// （数据库、URL 守卫、ID 生成）由组合根 cmd/admin 通过 Deps 注入——
// 本包不 import 任何其他 adapter 包（结构 §5：inbound / outbound 互不依赖）。
//
// 已实现：migrate up|down|status（T-1.5）、add-source（T-5.5：SSRF 预检 +
// 规范化 + C-05 查重 + 落库）、backup（T-5.2：VACUUM INTO 一致性快照 +
// 保留期清理）、verify-backup（T-5.2 / T-5.4：快照完整性 / 约束 / 关键表 /
// 版本校验，恢复演练与回滚前置复用），以及 verify-source / retry /
// list-abnormal / edit / set-role（T-5.5 剩余：复用 health.UseCase 与
// sqlite.Repository，不重写业务逻辑）。
package cli

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"blogroam/core/model"
)

// Migrator 是 migrate / backup 子命令对数据库的视图（sqlite.DB 结构性满足）。
type Migrator interface {
	MigrateUp(ctx context.Context, dir string) ([]int, error)
	MigrateDown(ctx context.Context, dir string, toVersion int) ([]int, error)
	CurrentVersion(ctx context.Context) (int, error)
	AppliedMigrations(ctx context.Context) (map[int]string, error)
	// PendingMigrations 返回 dir 中尚未应用的迁移（版本 → 名称），用于揭示
	// 「库落后于代码」；只列已应用版本会让落后的库看起来一切正常。
	PendingMigrations(ctx context.Context, dir string) (map[int]string, error)
	// Backup 生成 WAL 一致性快照（VACUUM INTO；X-05 §4）。
	Backup(ctx context.Context, target string) error
}

// SourceStore 是 add-source 子命令的持久化视图（sqlite.Repository 结构性满足）。
type SourceStore interface {
	Save(ctx context.Context, s *model.Source) error
	// IDByFeedURL 按规范化 feed_url 查重（C-05）；found=false 表示未收录。
	IDByFeedURL(ctx context.Context, feedURL string) (id string, found bool, err error)
}

// URLGuard 把原始 URL 做安全预检并规范化（cmd/admin 用 rss 包适配注入；
// SSRF 白名单见 X-04 S-01，写入前校验）。
type URLGuard interface {
	// NormalizeFeedURL 先过 SSRF 白名单再规范化；被拒时返回错误。
	NormalizeFeedURL(raw string) (string, error)
	// NormalizeSiteURL 仅规范化（site_url 不外呼，不做 SSRF 预检）。
	NormalizeSiteURL(raw string) (string, error)
}

// HealthOps 是 T-5.5 运维命令对源健康用例的窄视图（*health.UseCase 结构性满足，
// 复用 Retry / ListAbnormal / ChangeFeed，业务逻辑不重写）。
type HealthOps interface {
	Retry(ctx context.Context, id model.SourceID) (model.BlogStatus, error)
	ListAbnormal(ctx context.Context, limit int) ([]*model.Source, error)
	ChangeFeed(ctx context.Context, id model.SourceID, newFeedURL, discoveredFrom string) (model.BlogStatus, error)
}

// FeedVerifier 即时验证 feed 可解析（*rss.Discoverer 结构性满足，F-07 E-07-05；
// verify-source 不带新地址时只验证、不改状态）。
type FeedVerifier interface {
	VerifyFeed(ctx context.Context, feedURL string) (bool, error)
}

// AdminStore 是 edit / set-role / 读源对持久化的窄视图（*sqlite.Repository
// 结构性满足：SourceByID / Save 既有，SetRole 在 adapter/outbound/sqlite/cli_admin.go 补）。
type AdminStore interface {
	SourceByID(ctx context.Context, id model.SourceID) (*model.Source, bool, error)
	Save(ctx context.Context, s *model.Source) error
	SetRole(ctx context.Context, id model.UserID, role model.Role) (bool, error)
}

// Deps 注入 admin 命令所需的全部具体实现（组合根装配）。
type Deps struct {
	MigrationsDir string
	// BackupRetentionDays 快照保留天数（X-05 BACKUP_RETENTION_DAYS；≤0 取默认 7）。
	BackupRetentionDays int
	Logger              *slog.Logger
	DB                  Migrator
	Sources             SourceStore
	Guard               URLGuard
	NewID               func() string // 文章/源 id 生成（适配层决定形式，结构 §4.1）
	Now                 func() time.Time

	// T-5.5 剩余五个子命令的注入（组合根装配；见任务报告「需要主代理补的装配代码」）。
	Health   HealthOps    // *health.UseCase：retry / list-abnormal / feed 变更
	Verifier FeedVerifier // *rss.Discoverer：verify-source 即时验证
	Admin    AdminStore   // *sqlite.Repository：edit / set-role / 读源
}

func (d *Deps) log() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

const usage = `blogroam admin · 运维命令

用法:
  admin migrate up                 推进全部未应用迁移（幂等；serve/crawl 启动时也会自动执行）
  admin migrate down [to]          回滚到版本 N（缺省 0 = 全部回滚；down 脚本配套见 X-02 §5）
  admin migrate status             查看已应用迁移与当前版本
  admin add-source <name> <site_url> <feed_url>   手动加源（不含文章 tag；博客分类请用后台，F-8.1 / F-2.6）—— T-5.5
  admin backup [dir]               每日一致性快照（VACUUM INTO；保留 7 天，X-05 §4）—— T-5.2
  admin verify-backup <快照文件>   校验快照完整性/约束/关键表/版本（恢复演练 + 回滚前置，T-5.2 / T-5.4）
  admin verify-source <blog_id> [feed_url]   验证源可解析；带新地址则验证通过才更新（F-07）—— T-5.5
  admin retry <blog_id>            手动重试异常源（当前 feed 可解析即恢复，否则自动发现）—— T-5.5
  admin list-abnormal              列出 status=abnormal 的源 —— T-5.5
  admin edit <blog_id> <field> <value>   编辑字段 name|site|description|feed|status（不含 tag，F-08）—— T-5.5
  admin set-role <user_id> <blogger|admin>   设置 role（Q-10）—— T-5.5

配置键见 docs/横切/X-05 第 1 节。`

// Run 执行一条 admin 子命令。cmd/admin 只做装配后调用本函数。
func Run(ctx context.Context, args []string, d Deps) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("缺少子命令")
	}
	switch cmd, rest := args[0], args[1:]; cmd {
	case "migrate":
		return runMigrate(ctx, rest, d)
	case "add-source":
		return runAddSource(ctx, rest, d)
	case "backup":
		return runBackup(ctx, rest, d)
	case "verify-backup":
		return runVerifyBackup(ctx, rest, d)
	case "verify-source":
		return runVerifySource(ctx, rest, d)
	case "retry":
		return runRetry(ctx, rest, d)
	case "list-abnormal":
		return runListAbnormal(ctx, rest, d)
	case "edit":
		return runEdit(ctx, rest, d)
	case "set-role":
		return runSetRole(ctx, rest, d)
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("未知子命令 %q", cmd)
	}
}

// runMigrate 显式迁移入口（T-1.5；与 serve/crawl 启动自动推进同源）。
func runMigrate(ctx context.Context, args []string, d Deps) error {
	switch {
	case len(args) == 1 && args[0] == "up":
		ran, err := d.DB.MigrateUp(ctx, d.MigrationsDir)
		if err != nil {
			return err
		}
		d.log().Info("admin_migrate_up", "feature", "T-1.5", "applied", fmt.Sprint(ran))
		fmt.Printf("已应用迁移：%v（空 = 已是最新）\n", ran)
		return nil

	case len(args) >= 1 && args[0] == "down":
		to := 0
		if len(args) >= 2 {
			var err error
			if to, err = strconv.Atoi(args[1]); err != nil {
				return fmt.Errorf("版本号必须是整数：%q", args[1])
			}
		}
		ran, err := d.DB.MigrateDown(ctx, d.MigrationsDir, to)
		if err != nil {
			return err
		}
		d.log().Info("admin_migrate_down", "feature", "T-1.5", "rolled_back", fmt.Sprint(ran), "to", to)
		fmt.Printf("已回滚迁移：%v（回滚到版本 %d）\n", ran, to)
		return nil

	case len(args) == 1 && args[0] == "status":
		applied, err := d.DB.AppliedMigrations(ctx)
		if err != nil {
			return err
		}
		pending, err := d.DB.PendingMigrations(ctx, d.MigrationsDir)
		if err != nil {
			return err
		}
		cur, err := d.DB.CurrentVersion(ctx)
		if err != nil {
			return err
		}
		for _, v := range sortedVersions(applied) {
			fmt.Printf("  %04d  %s\n", v, applied[v])
		}
		fmt.Printf("当前版本：%d（目录 %s）\n", cur, d.MigrationsDir)
		if len(pending) == 0 {
			fmt.Println("已与迁移目录一致。")
			return nil
		}
		fmt.Printf("\n待应用（目录比库新 %d 条）：\n", len(pending))
		for _, v := range sortedVersions(pending) {
			fmt.Printf("  %04d  %s\n", v, pending[v])
		}
		return fmt.Errorf("库落后于代码：%s 未应用，先跑 blogfeed migrate up", versionList(pending))

	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("migrate 需要 up | down [to] | status")
	}
}

// sortedVersions 把版本 → 名称映射的键升序排出，供 status 稳定输出。
func sortedVersions(m map[int]string) []int {
	versions := make([]int, 0, len(m))
	for v := range m {
		versions = append(versions, v)
	}
	sort.Ints(versions)
	return versions
}

// versionList 形如 0016、0017，用于点出待应用版本。
func versionList(m map[int]string) string {
	parts := make([]string, 0, len(m))
	for _, v := range sortedVersions(m) {
		parts = append(parts, fmt.Sprintf("%04d", v))
	}
	return strings.Join(parts, "、")
}

// runAddSource 手动加源（F-8.1：不含**文章 tag**；CLI 不提供博客自填分类入参，
// 该字段默认空串，由管理后台按 F-2.6 补填）。feed_url 走 SSRF 预检 + 规范化
// （X-04 S-01：校验在写入前）；重复收录按 C-05（规范化 feed_url 唯一）拒绝。
// 即时抓取验证属 verify-source（T-5.5 后续）。
func runAddSource(ctx context.Context, args []string, d Deps) error {
	if len(args) != 3 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("add-source 需要 <name> <site_url> <feed_url> 三个参数")
	}
	name, siteURL, feedURL := args[0], args[1], args[2]

	normalizedFeed, err := d.Guard.NormalizeFeedURL(feedURL)
	if err != nil {
		return fmt.Errorf("feed_url 被拒绝（SSRF 白名单 / 非法 URL，E-06-03）：%s：%w", feedURL, err)
	}
	normalizedSite, err := d.Guard.NormalizeSiteURL(siteURL)
	if err != nil {
		return fmt.Errorf("site_url 无法规范化: %w", err)
	}

	if id, found, err := d.Sources.IDByFeedURL(ctx, normalizedFeed); err != nil {
		return fmt.Errorf("查重失败: %w", err)
	} else if found {
		return fmt.Errorf("feed 已收录（blog_id=%s，C-05）", id)
	}

	now := d.Now()
	src := &model.Source{
		ID:        model.SourceID(d.NewID()),
		Name:      name,
		SiteURL:   normalizedSite,
		FeedURL:   normalizedFeed,
		Status:    model.BlogStatusNormal,
		CreatedAt: now.Unix(),
	}
	if err := d.Sources.Save(ctx, src); err != nil {
		return fmt.Errorf("save source: %w", err)
	}
	d.log().Info("admin_add_source", "feature", "T-5.5",
		"blog_id", src.ID.String(), "name", name, "feed_url", normalizedFeed)
	fmt.Printf("已加源：blog_id=%s name=%q feed=%s（下一轮 crawl 自动抓取）\n",
		src.ID.String(), name, normalizedFeed)
	return nil
}

// backupNameRe 只匹配本命令生成的快照文件名（blogroam-YYYYMMDD-HHMMSS.db），
// 保留期清理只删匹配项，绝不触碰目录里的其他文件。
var backupNameRe = regexp.MustCompile(`^blogroam-\d{8}-\d{6}\.db$`)

// runBackup 生成每日一致性快照并清理超保留期旧快照（T-5.2 / X-05 §4：
// VACUUM INTO，禁止直接复制 .db；保留 BACKUP_RETENTION_DAYS=7 天）。
func runBackup(ctx context.Context, args []string, d Deps) error {
	dir := "data/backups"
	if len(args) >= 1 && args[0] != "" {
		dir = args[0]
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create backup dir: %w", err)
	}
	target := filepath.Join(dir, "blogroam-"+d.Now().Format("20060102-150405")+".db")
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("快照已存在：%s（同一秒内请勿重复执行）", target)
	}
	if err := d.DB.Backup(ctx, target); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	d.log().Info("admin_backup", "feature", "T-5.2", "target", target)

	removed, err := cleanOldBackups(dir, d.Now(), d.retentionDays())
	if err != nil {
		return fmt.Errorf("备份完成，但清理旧快照失败：%w", err)
	}
	fmt.Printf("快照完成：%s（清理过期快照 %d 份）\n", target, removed)
	return nil
}

// retentionDays 快照保留天数（X-05 BACKUP_RETENTION_DAYS；默认 7，需求 5）。
func (d *Deps) retentionDays() int {
	if d.BackupRetentionDays > 0 {
		return d.BackupRetentionDays
	}
	return 7
}

// cleanOldBackups 删除文件名日期早于保留期的快照（只动 backupNameRe 匹配项）。
func cleanOldBackups(dir string, now time.Time, retentionDays int) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	cutoff := now.AddDate(0, 0, -retentionDays).Format("20060102")
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !backupNameRe.MatchString(e.Name()) {
			continue
		}
		// 文件名前 8 位即快照日期（blogroam-YYYYMMDD-…）。
		if date := e.Name()[len("blogroam-") : len("blogroam-")+8]; date >= cutoff {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// verifyTables 是恢复演练要求存在的关键表（X-05 §4「数据完整、约束/索引齐全」）。
// 0001 冻结基线建表 + 迁移器维护的 schema_migrations 版本表；任一缺失即判快照不可用。
var verifyTables = []string{
	"users", "sessions", "blogs", "articles",
	"schema_migrations", "crawl_runs", "notification_outbox",
}

// runVerifyBackup 校验一份 VACUUM INTO 一致性快照（T-5.2 / T-5.4 回滚前置检查）。
//
// 分层说明：这是运维侧的只读校验，打开的是独立快照文件、不是主库，因此不经过
// Deps.DB；用标准库 database/sql 借运行期已注册的 "sqlite" 驱动（组合根 cmd/admin
// 经 adapter/outbound/sqlite 注册）做 PRAGMA / 查询。本包仍不 import 任何 adapter
// 包、不新增第三方依赖；驱动未注册时给出明确提示而非 panic。
func runVerifyBackup(ctx context.Context, args []string, d Deps) error {
	if len(args) != 1 || args[0] == "" {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("verify-backup 需要 <快照文件> 一个参数")
	}
	path := args[0]
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("快照文件不可读：%s：%w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("快照路径是目录而非文件：%s", path)
	}

	// 只读打开：校验过程不改动快照，也不产生 -wal/-shm 伴随文件。
	db, err := sql.Open("sqlite", snapshotDSN(path))
	if err != nil {
		return fmt.Errorf("打开快照失败（需组合根注册 sqlite 驱动）：%w", err)
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("连接快照失败：%w", err)
	}

	fmt.Printf("== verify-backup：%s ==\n", filepath.Base(path))
	fmt.Printf("文件：%s（%d 字节）\n", path, info.Size())

	// 1) 完整性：integrity_check 正常返回单行 "ok"。
	var ic string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ic); err != nil {
		return fmt.Errorf("PRAGMA integrity_check 执行失败：%w", err)
	}
	if !strings.EqualFold(ic, "ok") {
		return fmt.Errorf("PRAGMA integrity_check = %q（非 ok），快照不可用", ic)
	}
	fmt.Printf("完整性：PRAGMA integrity_check = %s\n", ic)

	// 2) 外键约束：foreign_key_check 不应返回任何异常行。
	fkRows, err := db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("PRAGMA foreign_key_check 执行失败：%w", err)
	}
	fkViolations := 0
	for fkRows.Next() {
		fkViolations++
	}
	fkErr := fkRows.Err()
	_ = fkRows.Close()
	if fkErr != nil {
		return fmt.Errorf("遍历 foreign_key_check 失败：%w", fkErr)
	}
	if fkViolations > 0 {
		return fmt.Errorf("PRAGMA foreign_key_check 发现 %d 处外键异常，快照不可用", fkViolations)
	}
	fmt.Printf("外键约束：PRAGMA foreign_key_check = 0 处异常\n")

	// 3) 关键表存在性 + 行数（确认可正常查询；表名来自固定白名单，无注入风险）。
	fmt.Println("关键表：")
	for _, table := range verifyTables {
		var name string
		err := db.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='table' AND name = ?`, table).Scan(&name)
		if err == sql.ErrNoRows {
			return fmt.Errorf("关键表缺失：%s，快照不可用", table)
		}
		if err != nil {
			return fmt.Errorf("校验表 %s 存在性失败：%w", table, err)
		}
		var n int64
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+quoteIdent(table)).Scan(&n); err != nil {
			return fmt.Errorf("读取表 %s 行数失败：%w", table, err)
		}
		fmt.Printf("  %-22s 存在  行数=%d\n", table, n)
	}

	// 4) 版本：SQLite 引擎版本 + 迁移版本（schema_migrations 已于上一步确认存在）+ 索引数。
	var engineVer string
	if err := db.QueryRowContext(ctx, `SELECT sqlite_version()`).Scan(&engineVer); err != nil {
		return fmt.Errorf("读取 sqlite 引擎版本失败：%w", err)
	}
	var schemaVer int
	if err := db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&schemaVer); err != nil {
		return fmt.Errorf("读取迁移版本失败：%w", err)
	}
	var idxCount int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name NOT LIKE 'sqlite_%'`).Scan(&idxCount); err != nil {
		return fmt.Errorf("统计索引失败：%w", err)
	}
	fmt.Printf("版本：SQLite 引擎 %s / 迁移版本 schema_migrations.MAX(version) = %d\n", engineVer, schemaVer)
	fmt.Printf("索引：%d 个（不含 sqlite_ 自动索引）\n", idxCount)

	// 5) 数据读回样例：从 blogs 读一行真实数据，证明恢复后能正常查询。
	var sampleID, sampleFeed string
	sampleErr := db.QueryRowContext(ctx, `SELECT id, feed_url FROM blogs LIMIT 1`).Scan(&sampleID, &sampleFeed)
	switch {
	case sampleErr == nil:
		fmt.Printf("数据读回样例：blogs 首行 id=%s feed_url=%s\n", sampleID, sampleFeed)
	case sampleErr == sql.ErrNoRows:
		fmt.Println("数据读回样例：blogs 为空表（行数 0，查询正常）")
	default:
		return fmt.Errorf("读回 blogs 数据失败：%w", sampleErr)
	}

	d.log().Info("admin_verify_backup", "feature", "T-5.2", "file", path,
		"schema_version", schemaVer, "integrity", ic)
	fmt.Println("结论：快照校验通过，可作为恢复源。")
	return nil
}

// snapshotDSN 把路径转成 modernc sqlite 的只读 file: DSN，前缀规则与
// adapter/outbound/sqlite.dsn 一致（兼容 POSIX / Windows / 相对路径），
// 仅附加 mode=ro 以保证校验过程不改动快照。
func snapshotDSN(path string) string {
	p := filepath.ToSlash(path)
	base := "file:" + p
	if filepath.IsAbs(path) {
		base = "file:///" + strings.TrimPrefix(p, "/")
	}
	return base + "?mode=ro"
}

// quoteIdent 用双引号包裹 SQLite 标识符（表名来自固定白名单，仅防关键字冲突）。
func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// ---- T-5.5 剩余五个子命令（复用 health.UseCase / sqlite.Repository）----

// requireAdminDeps 防止组合根漏装 T-5.5 新增依赖时调用 nil 接口而 panic，
// 并给出「需要主代理在组合根补装配」的明确提示（cmd/admin 由主代理负责）。
func requireAdminDeps(d Deps) error {
	if d.Health == nil || d.Verifier == nil || d.Admin == nil {
		return fmt.Errorf("运维命令依赖未装配：需要主代理在 cmd/admin 组合根注入 Health / Verifier / Admin")
	}
	return nil
}

// changeFeedURL 规范化新 feed 后交给 health.UseCase.ChangeFeed 即时验证，
// 只有验证通过才条件更新（F-07 E-07-02/03，失败一律不覆盖原值）。
// verify-source <id> <url> 与 edit <id> feed <url> 共用。
func changeFeedURL(ctx context.Context, id model.SourceID, raw string, d Deps) (model.BlogStatus, string, error) {
	newFeed, err := d.Guard.NormalizeFeedURL(raw)
	if err != nil {
		return "", "", fmt.Errorf("feed_url 被拒绝（SSRF 白名单 / 非法 URL，E-06-03）：%s：%w", raw, err)
	}
	status, err := d.Health.ChangeFeed(ctx, id, newFeed, "")
	return status, newFeed, err
}

// runVerifySource 即时验证 feed（F-07 E-07-02/03）。
//   - 带 feed_url：规范化 + SSRF 预检 → ChangeFeed（通过才更新，失败不覆盖原值）。
//   - 不带参数：只验证当前 feed 是否可解析，纯报告、不改状态。
func runVerifySource(ctx context.Context, args []string, d Deps) error {
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("verify-source 需要 <blog_id> [feed_url]")
	}
	if err := requireAdminDeps(d); err != nil {
		return err
	}
	id := model.SourceID(args[0])

	if len(args) == 1 {
		cur, found, err := d.Admin.SourceByID(ctx, id)
		if err != nil {
			return fmt.Errorf("读取源失败: %w", err)
		}
		if !found {
			return fmt.Errorf("源 %s 不存在（E-07-07）", id)
		}
		ok, err := d.Verifier.VerifyFeed(ctx, cur.FeedURL)
		if err != nil {
			return fmt.Errorf("源 %s 当前 feed 验证失败（原值保持不变）：%w", id, err)
		}
		if !ok {
			return fmt.Errorf("源 %s 当前 feed 无法解析或 0 篇（原值保持不变，E-07-03）", id)
		}
		fmt.Printf("源 %s 当前 feed 可解析：%s\n", id, cur.FeedURL)
		return nil
	}

	status, newFeed, err := changeFeedURL(ctx, id, args[1], d)
	if err != nil {
		return fmt.Errorf("新 feed 验证未通过或更新失败，原 feed_url 保持不变（E-07-02/03）：%w", err)
	}
	d.log().Info("admin_verify_source", "feature", "T-5.5", "blog_id", id.String(), "feed_url", newFeed)
	fmt.Printf("feed 验证通过并已更新：blog_id=%s feed=%s status=%s\n", id.String(), newFeed, status)
	return nil
}

// runRetry 手动重试异常源：复用 health.UseCase.Retry（当前 feed 可解析即恢复，
// 否则自动发现；返回最终状态）。
func runRetry(ctx context.Context, args []string, d Deps) error {
	if len(args) != 1 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("retry 需要 <blog_id> 一个参数")
	}
	if err := requireAdminDeps(d); err != nil {
		return err
	}
	id := model.SourceID(args[0])
	status, err := d.Health.Retry(ctx, id)
	if err != nil {
		return fmt.Errorf("retry 失败: %w", err)
	}
	d.log().Info("admin_retry", "feature", "T-5.5", "blog_id", id.String(), "status", string(status))
	fmt.Printf("重试完成：blog_id=%s status=%s（normal=已恢复，abnormal=仍异常待人工处理）\n",
		id.String(), status)
	return nil
}

// runListAbnormal 列出 status=abnormal 的源（F-08 / list-abnormal 口径：
// id / name / feed_url / 连续失败次数 / 最近失败原因）。
func runListAbnormal(ctx context.Context, args []string, d Deps) error {
	if len(args) != 0 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("list-abnormal 不接受参数")
	}
	if err := requireAdminDeps(d); err != nil {
		return err
	}
	sources, err := d.Health.ListAbnormal(ctx, 0) // 0 → Store 取默认上限 1000
	if err != nil {
		return fmt.Errorf("查询异常源失败: %w", err)
	}
	fmt.Printf("异常源列表（status=abnormal，共 %d 条）：\n", len(sources))
	if len(sources) == 0 {
		fmt.Println("  无异常源")
		return nil
	}
	fmt.Println("ID\tNAME\tFEED_URL\t连续失败\t最近失败原因")
	for _, s := range sources {
		reason := s.LastFailureReason
		if reason == "" {
			reason = "-"
		}
		fmt.Printf("%s\t%s\t%s\t%d\t%s\n",
			s.ID.String(), s.Name, s.FeedURL, s.ConsecutiveFailures, reason)
	}
	return nil
}

// runEdit 编辑源字段（F-08：name|site|description|feed|status，不含 tag）。
// feed 走 health.ChangeFeed（验证通过才写，F-07）；其余字段读全量 → 改单字段 → Save。
func runEdit(ctx context.Context, args []string, d Deps) error {
	if len(args) != 3 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("edit 需要 <blog_id> <field> <value> 三个参数")
	}
	id, field, value := model.SourceID(args[0]), args[1], args[2]
	switch field {
	case "name", "site", "description", "feed", "status":
	default:
		fmt.Fprint(os.Stderr, usage)
		if field == "tags" || field == "tag" {
			return fmt.Errorf("tag 由文章生成，不可编辑（E-08-04）；edit 仅支持 name|site|description|feed|status")
		}
		return fmt.Errorf("不支持的字段 %q；edit 仅支持 name|site|description|feed|status", field)
	}
	if field == "status" {
		switch model.BlogStatus(value) {
		case model.BlogStatusNormal, model.BlogStatusAbnormal, model.BlogStatusOffline:
		default:
			fmt.Fprint(os.Stderr, usage)
			return fmt.Errorf("非法 status %q（仅 normal|abnormal|offline）", value)
		}
	}
	if err := requireAdminDeps(d); err != nil {
		return err
	}

	if field == "feed" {
		status, newFeed, err := changeFeedURL(ctx, id, value, d)
		if err != nil {
			return fmt.Errorf("feed 验证未通过或更新失败，原值保持不变（E-07-02/03）：%w", err)
		}
		fmt.Printf("已更新：blog_id=%s feed=%s status=%s（验证通过才写入）\n", id.String(), newFeed, status)
		return nil
	}

	cur, found, err := d.Admin.SourceByID(ctx, id)
	if err != nil {
		return fmt.Errorf("读取源失败: %w", err)
	}
	if !found {
		return fmt.Errorf("源 %s 不存在（E-07-07）", id)
	}
	switch field {
	case "name":
		cur.Name = value
	case "site":
		normalized, err := d.Guard.NormalizeSiteURL(value)
		if err != nil {
			return fmt.Errorf("site_url 无法规范化: %w", err)
		}
		cur.SiteURL = normalized
	case "description":
		cur.Description = value
	case "status":
		cur.Status = model.BlogStatus(value)
	}
	if err := d.Admin.Save(ctx, cur); err != nil {
		return fmt.Errorf("保存源失败: %w", err)
	}
	d.log().Info("admin_edit", "feature", "T-5.5", "blog_id", id.String(), "field", field)
	fmt.Printf("已更新：blog_id=%s %s=%q\n", id.String(), field, value)
	return nil
}

// runSetRole 设置用户 role（Q-10 / X-05 §2：v1 无界面，由 admin 运维命令提升）。
// 只改 users.role；枚举在 cli 层校验，schema CHECK（X-02 C-02）是第二道。
func runSetRole(ctx context.Context, args []string, d Deps) error {
	if len(args) != 2 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("set-role 需要 <user_id> <blogger|admin> 两个参数")
	}
	userID, role := model.UserID(args[0]), model.Role(args[1])
	switch role {
	case model.RoleBlogger, model.RoleAdmin:
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("非法 role %q（仅 blogger|admin，X-02 C-02）", args[1])
	}
	if err := requireAdminDeps(d); err != nil {
		return err
	}
	found, err := d.Admin.SetRole(ctx, userID, role)
	if err != nil {
		return fmt.Errorf("设置 role 失败: %w", err)
	}
	if !found {
		return fmt.Errorf("用户 %s 不存在（E-07-07）", userID)
	}
	d.log().Info("admin_set_role", "feature", "T-5.5", "user_id", userID.String(), "role", string(role))
	fmt.Printf("已设置：user_id=%s role=%s（Q-10）\n", userID.String(), role)
	return nil
}
