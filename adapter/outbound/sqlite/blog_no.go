package sqlite

// blog_no.go 负责博客公开编号（类 QQ 号）的分配。
// 口径（迁移 0009）：从 1001 起自增、永不复用（下架不回收）；
// 必须在与插入 blogs 相同的写事务内取号，保证并发下唯一且连续。

import (
	"context"
	"database/sql"
	"fmt"
)

// nextBlogNo 在事务内原子分配下一个公开编号（UPDATE ... RETURNING）。
func nextBlogNo(ctx context.Context, tx *sql.Tx) (int64, error) {
	var no int64
	if err := tx.QueryRowContext(ctx,
		`UPDATE counters SET value = value + 1 WHERE name = 'blog_no' RETURNING value`).
		Scan(&no); err != nil {
		return 0, fmt.Errorf("allocate blog no: %w", err)
	}
	return no, nil
}
