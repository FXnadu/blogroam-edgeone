// Package sqlite 是 driven 适配器：数据库连接、版本化迁移执行器与 repository。
//
// 连接口径（选型 v0.2 第 3 节 / X-02 §4，全部强制）：
//   - 读写两个 *sql.DB 分离：写连接 SetMaxOpenConns(1)，读连接 SetMaxOpenConns(4)；
//   - busy_timeout / foreign_keys 是 per-connection 设置，写进 DSN（_pragma），
//     由驱动在每个新连接上执行——启动时执行一次不生效；
//   - journal_mode=WAL、synchronous=NORMAL 一并写入 DSN；
//   - serve 与 crawl 是两个写者，跨进程靠 WAL + busy_timeout 串行。
package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // 注册 "sqlite" 驱动（纯 Go，CGO 关闭）
)

// DB 持有读写两个连接池。
type DB struct {
	write *sql.DB // 唯一写连接（迁移、入库、状态更新都走这里）
	read  *sql.DB // 只读连接池（信息流 / 目录查询）
}

// dsn 组装 modernc 驱动的 DSN：file: 前缀 + per-connection PRAGMA。
// 每条 _pragma 在**每个新连接**上执行一次，等价于 ConnectHook（选型 3）。
// 手工拼前缀：url.URL.String() 会把「C:/…」当成 URI authority（file://C:/…）。
func dsn(path string) string {
	p := filepath.ToSlash(path)
	var base string
	if filepath.IsAbs(path) {
		base = "file:///" + strings.TrimPrefix(p, "/") // Windows: file:///C:/x；Unix: file:///var/x
	} else {
		base = "file:" + p // 相对路径（相对 cwd）
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout=5000")
	q.Add("_pragma", "journal_mode=WAL")
	q.Add("_pragma", "synchronous=NORMAL")
	q.Add("_pragma", "foreign_keys=1")
	return base + "?" + q.Encode()
}

// Open 打开数据库（父目录不存在则创建）并返回读写分离的 DB。
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	write, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, fmt.Errorf("open write pool: %w", err)
	}
	write.SetMaxOpenConns(1) // 同一时刻只允许一个写者（SQLite 硬约束）
	write.SetMaxIdleConns(1)
	write.SetConnMaxIdleTime(0)
	write.SetConnMaxLifetime(0)

	read, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		write.Close()
		return nil, fmt.Errorf("open read pool: %w", err)
	}
	read.SetMaxOpenConns(4) // 2 核机器，4 足够（选型 3）
	read.SetMaxIdleConns(4)
	read.SetConnMaxIdleTime(0)
	read.SetConnMaxLifetime(0)

	// 立即各建一条连接：让 DSN PRAGMA 生效并提前暴露打开错误。
	if err := write.Ping(); err != nil {
		write.Close()
		read.Close()
		return nil, fmt.Errorf("ping write pool: %w", err)
	}
	if err := read.Ping(); err != nil {
		write.Close()
		read.Close()
		return nil, fmt.Errorf("ping read pool: %w", err)
	}
	return &DB{write: write, read: read}, nil
}

// Close 关闭两个连接池。
func (db *DB) Close() error {
	errW := db.write.Close()
	errR := db.read.Close()
	if errW != nil {
		return errW
	}
	return errR
}

// Backup 生成 WAL 一致性快照（X-05 §4 / 需求 4.4：VACUUM INTO——
// **禁止直接复制 .db 主文件**，会丢未 checkpoint 的事务或读到撕裂状态）。
// target 不能已存在（SQLite 语义）；走读连接，不阻塞写者。
func (db *DB) Backup(ctx context.Context, target string) error {
	if _, err := db.read.ExecContext(ctx, `VACUUM INTO ?`, target); err != nil {
		return fmt.Errorf("vacuum into %s: %w", target, err)
	}
	return nil
}

// Write 返回写连接池（内部供迁移与 repository 使用）。
func (db *DB) Write() *sql.DB { return db.write }

// Read 返回读连接池（内部供 repository 使用）。
func (db *DB) Read() *sql.DB { return db.read }
