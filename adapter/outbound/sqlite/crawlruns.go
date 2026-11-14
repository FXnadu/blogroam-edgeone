package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"blogroam/core/port"
	"blogroam/platform/idgen"
)

// CrawlRunStore 落 crawl_runs 表（X-02 §1.1；F-09 §4）。
// 结构性满足 adapter/inbound/crawlround 的 RunLog 端口（该包不 import 本包，
// 方法参数因此用基本类型 + 调用方序列化好的 JSON 字符串）。
type CrawlRunStore struct {
	db    *DB
	clock port.Clock
}

// NewCrawlRunStore 构造（组合根装配；与 Repository 共用同一 DB）。
func NewCrawlRunStore(db *DB, clock port.Clock) *CrawlRunStore {
	return &CrawlRunStore{db: db, clock: clock}
}

// ActiveRun 返回仍在进行的轮次 id（空 = 无）。
// 先把超时的 running 收敛为 failed（E-09-04：进程被 MemoryMax 杀掉后
// 留下的 running 记录，由下一轮按超时清理恢复）。
func (s *CrawlRunStore) ActiveRun(ctx context.Context, staleAfter time.Duration) (string, error) {
	now := s.clock.Now()
	cutoff := now.Add(-staleAfter).Unix()
	if _, err := s.db.Write().ExecContext(ctx, `
UPDATE crawl_runs SET status = 'failed', finished_at = ?
WHERE status = 'running' AND started_at < ?`, now.Unix(), cutoff); err != nil {
		return "", fmt.Errorf("reap stale runs: %w", err)
	}
	var id sql.NullString
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT id FROM crawl_runs WHERE status = 'running' ORDER BY started_at DESC LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query active run: %w", err)
	}
	return id.String, nil
}

// StartRun 建 running 记录（B-09-01），返回 runID（ULID）。
func (s *CrawlRunStore) StartRun(ctx context.Context, sourcesDue int) (string, error) {
	id := idgen.New()
	if _, err := s.db.Write().ExecContext(ctx, `
INSERT INTO crawl_runs (id, started_at, status, sources_due)
VALUES (?, ?, 'running', ?)`, id, s.clock.Now().Unix(), sourcesDue); err != nil {
		return "", fmt.Errorf("start run: %w", err)
	}
	return id, nil
}

// FinishRun 写终态与统计（B-09-06；已完成部分不回滚，E-09-03）。
func (s *CrawlRunStore) FinishRun(
	ctx context.Context,
	runID, status string,
	ok, failed, skipped304, newArticles int,
	backlogJSON, errorSummaryJSON string,
	peakMemMB int,
) error {
	if _, err := s.db.Write().ExecContext(ctx, `
UPDATE crawl_runs SET
	finished_at = ?, status = ?,
	sources_ok = ?, sources_failed = ?, skipped_304 = ?,
	backlog = ?, peak_mem_mb = ?, error_summary = ?
WHERE id = ?`,
		s.clock.Now().Unix(), status,
		ok, failed, skipped304,
		nullIfEmpty(backlogJSON), peakMemMB, nullIfEmpty(errorSummaryJSON),
		runID); err != nil {
		return fmt.Errorf("finish run %s: %w", runID, err)
	}
	return nil
}

// FinishedRun 是一次已完成轮次的摘要（F-12 §6：serve 侧轮询水位用）。
type FinishedRun struct {
	ID         string
	FinishedAt int64
	Status     string
}

// FinishedSince 返回 finished_at 晚于 since 的成功轮次（completed /
// deadline_exceeded——后者也有部分新文章入库，同样触发缓存失效）。
// serve 的 API 响应缓存轮询器用它做水位推进（F-12 §6：失效由 serve 侧
// 执行，crawl 不直接操作 serve 内存）。
func (s *CrawlRunStore) FinishedSince(ctx context.Context, since int64) ([]FinishedRun, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
SELECT id, finished_at, status FROM crawl_runs
WHERE finished_at > ? AND status IN ('completed', 'deadline_exceeded')
ORDER BY finished_at ASC`, since)
	if err != nil {
		return nil, fmt.Errorf("query finished runs: %w", err)
	}
	defer rows.Close()
	var out []FinishedRun
	for rows.Next() {
		var r FinishedRun
		if err := rows.Scan(&r.ID, &r.FinishedAt, &r.Status); err != nil {
			return nil, fmt.Errorf("scan finished run: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
