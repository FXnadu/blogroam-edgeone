-- 0006_user_blog_states.down.sql · 回滚到 0005_follows 单态关注表
-- ⚠ 信息损失（X-05 §5 已登记）：只迁回 state='following' 行，state='blocked' 的隐藏关系
--   在版本降级中丢失。这是三态表 → 单态表的固有损失，不是数据损坏；执行发布回滚时
--   须在发布记录留痕，并保留一致性快照以便必要时人工重建。

CREATE TABLE follows (
    user_id    TEXT NOT NULL REFERENCES users (id),
    blog_id    TEXT NOT NULL REFERENCES blogs (id),
    created_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, blog_id)       -- C-15（历史约束）
);

CREATE INDEX idx_follows_user_time ON follows (user_id, created_at DESC, blog_id DESC);
CREATE INDEX idx_follows_blog ON follows (blog_id);

-- 用「首次建立时间」回填，恢复 0005 的「关注时间倒序」语义
INSERT INTO follows (user_id, blog_id, created_at)
SELECT user_id, blog_id, created_at FROM user_blog_states WHERE state = 'following';

DROP INDEX IF EXISTS idx_user_blog_states_blog_state;
DROP INDEX IF EXISTS idx_user_blog_states_user_state_time;
DROP TABLE IF EXISTS user_blog_states;
