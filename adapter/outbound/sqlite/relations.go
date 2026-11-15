package sqlite

// relations.go 实现 core/usecase/relation 的三态关系 Store（F-14 / 迁移 0006）。
//
// 口径：
//   - user_blog_states 是关注 / 中性 / 隐藏三态的唯一落点（C-16）；
//     follow.Store 的 Follow / Unfollow 也调用本文件的 SetState / ClearState，
//     因此所有关系写操作只有一个 UPSERT 与一个 DELETE 落点；
//   - 所有关注侧读查询一律带 state='following'：漏一处就会把 blocked
//     行算进 follower_count，等于变相泄露「多少人隐藏了我」（F-14 §4）；
//   - SetState 覆盖时保留 created_at（首次建立），只刷新 state_changed_at；
//     它是关注列表与隐藏清单共同的排序键（F-13 v0.2 §6.1）。
//
// 写操作走 r.db.Write()，读操作走 r.db.Read()（X-02 §4）。

import (
	"context"
	"database/sql"
	"fmt"

	"blogroam/core/model"
	"blogroam/core/usecase/relation"
)

var _ relation.Store = (*Repository)(nil)

// StateOf 返回当前关系状态；无行时为中性。
func (r *Repository) StateOf(ctx context.Context, userID model.UserID, blogID model.BlogID) (relation.State, error) {
	var state relation.State
	err := r.db.Read().QueryRowContext(ctx,
		`SELECT state FROM user_blog_states WHERE user_id = ? AND blog_id = ?`,
		userID, blogID).Scan(&state)
	if err == sql.ErrNoRows {
		return relation.StateNeutral, nil
	}
	if err != nil {
		return relation.StateNeutral, fmt.Errorf("query relation %s/%s: %w", userID, blogID, err)
	}
	return state, nil
}

// CountState 返回某用户处于指定状态的关系数（两个上限各自独立计数）。
func (r *Repository) CountState(ctx context.Context, userID model.UserID, state relation.State) (int, error) {
	var n int
	if err := r.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM user_blog_states WHERE user_id = ? AND state = ?`,
		userID, string(state)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count relation %s/%s: %w", userID, state, err)
	}
	return n, nil
}

// SetState 是三态关系唯一的写入口：任意两态 UPSERT 直达。
// 已处于目标状态时不刷新 state_changed_at，返回 false（幂等）；
// 处于另一状态时覆盖 state 并刷新时间，返回 true；created_at 始终保留。
func (r *Repository) SetState(ctx context.Context, userID model.UserID, blogID model.BlogID, state relation.State) (bool, error) {
	now := r.clock.Now().Unix()
	res, err := r.db.Write().ExecContext(ctx, `
INSERT INTO user_blog_states (user_id, blog_id, state, created_at, state_changed_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(user_id, blog_id) DO UPDATE SET
    state = excluded.state,
    state_changed_at = excluded.state_changed_at
WHERE user_blog_states.state != excluded.state`,
		userID, blogID, string(state), now, now)
	if err != nil {
		return false, fmt.Errorf("set relation %s/%s/%s: %w", userID, blogID, state, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("set relation rows affected: %w", err)
	}
	return n > 0, nil
}

// ClearState 只删除指定状态的行；取关不会清掉隐藏，取消隐藏也不会清掉关注。
func (r *Repository) ClearState(ctx context.Context, userID model.UserID, blogID model.BlogID, state relation.State) (bool, error) {
	res, err := r.db.Write().ExecContext(ctx,
		`DELETE FROM user_blog_states WHERE user_id = ? AND blog_id = ? AND state = ?`,
		userID, blogID, string(state))
	if err != nil {
		return false, fmt.Errorf("clear relation %s/%s/%s: %w", userID, blogID, state, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("clear relation rows affected: %w", err)
	}
	return n > 0, nil
}

// ListBlocked 返回隐藏清单（不分页）；offline 博客保留以便用户撤销。
func (r *Repository) ListBlocked(ctx context.Context, userID model.UserID) ([]*relation.BlockedBlog, error) {
	rows, err := r.db.Read().QueryContext(ctx, `
SELECT s.blog_id, b.no, b.name, s.state_changed_at
FROM user_blog_states s
JOIN blogs b ON b.id = s.blog_id
WHERE s.user_id = ? AND s.state = 'blocked'
ORDER BY s.state_changed_at DESC, s.blog_id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("query blocked list %s: %w", userID, err)
	}
	defer rows.Close()
	out := make([]*relation.BlockedBlog, 0)
	for rows.Next() {
		var (
			it relation.BlockedBlog
			no sql.NullInt64
		)
		if err := rows.Scan(&it.BlogID, &no, &it.Name, &it.ChangedAt); err != nil {
			return nil, fmt.Errorf("scan blocked row: %w", err)
		}
		it.No = no.Int64
		out = append(out, &it)
	}
	return out, rows.Err()
}
