-- 0006_user_blog_states.up.sql · 用户与发布源的三态关系（F-14 隐藏博客）
-- 依据：F-14 v0.2 §4 / §5、X-02 v1.3 §1.1 补充记录 / C-16、需求文档 2026-11-15 增补
-- 口径：关注 / 中性 / 隐藏是同一 (user_id, blog_id) 关系的三态；中性为无行，
--       state='following' 与 state='blocked' 互斥，任意两态 UPSERT 直达，DELETE 回中性。
--       本脚本取代 0005_follows：建表 → 迁入存量关注 → 删旧表，由迁移器在同一事务内执行
--       （X-02 §5 关键事务边界）；0001 冻结基线不改。
-- 注意：所有关注者计数 / 关注列表 / 关注更新流查询此后必须带 state='following'，
--       否则 blocked 行会被算进 follower_count，等于泄露「多少人隐藏了我」。

CREATE TABLE user_blog_states (
    user_id          TEXT NOT NULL REFERENCES users (id),
    blog_id          TEXT NOT NULL REFERENCES blogs (id),
    state            TEXT NOT NULL CHECK (state IN ('following', 'blocked')),
    created_at       INTEGER NOT NULL,   -- 关系首次建立（沿用 0005 语义，unix 秒，X-02 §1.2）
    state_changed_at INTEGER NOT NULL,   -- 每次进入某状态刷新；两类列表的排序键
    PRIMARY KEY (user_id, blog_id)       -- C-16：同一关系只有一行、一个状态
);

-- 关注列表 / 隐藏清单共用：按进入状态时间倒序 + blog_id 倒序翻页
CREATE INDEX idx_user_blog_states_user_state_time
    ON user_blog_states (user_id, state, state_changed_at DESC, blog_id DESC);

-- 关注者计数 / 关系存在性；替代 idx_follows_blog，查询必须带 state='following'
CREATE INDEX idx_user_blog_states_blog_state
    ON user_blog_states (blog_id, state);

-- 存量关注数据迁入：created_at 保留首次建立时间，state_changed_at 取同一值
INSERT INTO user_blog_states (user_id, blog_id, state, created_at, state_changed_at)
SELECT user_id, blog_id, 'following', created_at, created_at FROM follows;

DROP INDEX IF EXISTS idx_follows_blog;
DROP INDEX IF EXISTS idx_follows_user_time;
DROP TABLE IF EXISTS follows;
