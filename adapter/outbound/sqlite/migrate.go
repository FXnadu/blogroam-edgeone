package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Migration 是一条版本化迁移（migrations/NNNN_name.{up,down}.sql，X-02 §5）。
type Migration struct {
	Version int
	Name    string
	UpSQL   string
	DownSQL string
}

var migFileRe = regexp.MustCompile(`^(\d{4})_(.+)\.(up|down)\.sql$`)

// errAlreadyHandled 表示该版本被并发进程抢先处理（up 已应用 / down 已撤销），
// 调用方按「已完成」跳过，不视为错误。
var errAlreadyHandled = errors.New("migration already handled by another process")

// LoadMigrations 扫描目录并解析 up/down 配对；版本号唯一、缺配偶直接报错（快速失败）。
func LoadMigrations(dir string) ([]Migration, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}
	type pair struct{ up, down string }
	pairs := map[int]*pair{}
	names := map[int]string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := migFileRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		v, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, fmt.Errorf("migration %s: bad version: %w", e.Name(), err)
		}
		if name, dup := names[v]; dup && name != m[2] {
			return nil, fmt.Errorf("migration version %d 重复（%s / %s）", v, name, m[2])
		}
		names[v] = m[2]
		p := pairs[v]
		if p == nil {
			p = &pair{}
			pairs[v] = p
		}
		sqlBytes, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("read migration: %w", err)
		}
		switch m[3] {
		case "up":
			p.up = string(sqlBytes)
		case "down":
			p.down = string(sqlBytes)
		}
	}
	migrations := make([]Migration, 0, len(pairs))
	for v, p := range pairs {
		if p.up == "" || p.down == "" {
			return nil, fmt.Errorf("migration %04d_%s：up/down 脚本必须成对（X-02 §5）", v, names[v])
		}
		migrations = append(migrations, Migration{Version: v, Name: names[v], UpSQL: p.up, DownSQL: p.down})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].Version < migrations[j].Version })
	return migrations, nil
}

// applied 返回已应用版本集合；schema_migrations 不存在时先建（幂等，容忍并发初建）。
func (db *DB) applied(ctx context.Context) (map[int]string, error) {
	if _, err := db.write.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    name       TEXT NOT NULL,
    applied_at INTEGER NOT NULL
)`); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}
	rows, err := db.read.QueryContext(ctx, `SELECT version, name FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("list applied migrations: %w", err)
	}
	defer rows.Close()
	applied := map[int]string{}
	for rows.Next() {
		var v int
		var name string
		if err := rows.Scan(&v, &name); err != nil {
			return nil, fmt.Errorf("scan migration row: %w", err)
		}
		applied[v] = name
	}
	return applied, rows.Err()
}

// MigrateUp 推进到最新版本，返回本次新应用的版本号列表。
// 可重复执行：已应用的版本直接跳过（T-1.5 完成条件）。
// 并发安全：每条迁移在独立事务里**先占版本号再执行脚本**（INSERT 冲突即他人已应用），
// serve / crawl 同时启动也不会重复执行同一条迁移（X-05：三子命令启动自动推进）。
func (db *DB) MigrateUp(ctx context.Context, dir string) ([]int, error) {
	migrations, err := LoadMigrations(dir)
	if err != nil {
		return nil, err
	}
	applied, err := db.applied(ctx)
	if err != nil {
		return nil, err
	}
	var ran []int
	for _, m := range migrations {
		if _, ok := applied[m.Version]; ok {
			continue
		}
		err := db.runMigration(ctx, m, true)
		if errors.Is(err, errAlreadyHandled) {
			continue
		}
		if err != nil {
			return ran, fmt.Errorf("apply migration %04d_%s: %w", m.Version, m.Name, err)
		}
		ran = append(ran, m.Version)
	}
	return ran, nil
}

// MigrateDown 回滚到 toVersion（含），返回本次回滚的版本号列表（倒序执行）。
func (db *DB) MigrateDown(ctx context.Context, dir string, toVersion int) ([]int, error) {
	migrations, err := LoadMigrations(dir)
	if err != nil {
		return nil, err
	}
	applied, err := db.applied(ctx)
	if err != nil {
		return nil, err
	}
	var ran []int
	for i := len(migrations) - 1; i >= 0; i-- {
		m := migrations[i]
		if m.Version <= toVersion {
			break
		}
		if _, ok := applied[m.Version]; !ok {
			continue
		}
		err := db.runMigration(ctx, m, false)
		if errors.Is(err, errAlreadyHandled) {
			continue
		}
		if err != nil {
			return ran, fmt.Errorf("rollback migration %04d_%s: %w", m.Version, m.Name, err)
		}
		ran = append(ran, m.Version)
	}
	return ran, nil
}

// runMigration 在单个事务内执行一条迁移（X-02 §5：迁移不与业务写库混长事务）。
// up：先 INSERT 版本行占位，再执行脚本（冲突 = 他人已应用）；
// down：先 DELETE 版本行，再执行脚本（删 0 行 = 他人已撤销）。
// 事务失败整体回滚，库结构与版本表保持一致。
func (db *DB) runMigration(ctx context.Context, m Migration, up bool) error {
	tx, err := db.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后 Rollback 是 no-op

	if up {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, unixepoch())`,
			m.Version, m.Name); err != nil {
			if isUniqueViolation(err) {
				return errAlreadyHandled
			}
			return fmt.Errorf("mark version: %w", err)
		}
	} else {
		res, err := tx.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version = ?`, m.Version)
		if err != nil {
			return fmt.Errorf("unmark version: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errAlreadyHandled
		}
	}

	script := m.UpSQL
	if !up {
		script = m.DownSQL
	}
	if _, err := tx.ExecContext(ctx, script); err != nil {
		return fmt.Errorf("exec script: %w", err)
	}
	return tx.Commit()
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") &&
		strings.Contains(err.Error(), "schema_migrations")
}

// CurrentVersion 返回当前已应用的最大版本号（无任何迁移时为 0）。
func (db *DB) CurrentVersion(ctx context.Context) (int, error) {
	applied, err := db.applied(ctx)
	if err != nil {
		return 0, err
	}
	max := 0
	for v := range applied {
		if v > max {
			max = v
		}
	}
	return max, nil
}

// AppliedMigrations 返回已应用迁移的版本与名称（admin migrate status 用）。
func (db *DB) AppliedMigrations(ctx context.Context) (map[int]string, error) {
	return db.applied(ctx)
}

// PendingMigrations 返回目录里存在、库里还没有的迁移（版本 → 名称），
// 与 AppliedMigrations 对称。
func (db *DB) PendingMigrations(ctx context.Context, dir string) (map[int]string, error) {
	migrations, err := LoadMigrations(dir)
	if err != nil {
		return nil, err
	}
	applied, err := db.applied(ctx)
	if err != nil {
		return nil, err
	}
	pending := map[int]string{}
	for _, m := range migrations {
		if _, ok := applied[m.Version]; !ok {
			pending[m.Version] = m.Name
		}
	}
	return pending, nil
}
