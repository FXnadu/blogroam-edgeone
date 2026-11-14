-- 0005_follows.up.sql · 用户关注博客（发布源）
-- 依据：F-13 v0.1 / X-02 §1.1 补充记录（0005 新增表）/ 需求文档 2026-11-14 增补
-- 口径：关注目标是 blogs 行（发布源），不是 users 行；大量策展博客尚未被认领，
--       以 blog_id 为目标可在「未认领 / 认领人变更 / 博主无账号」时保持行为一致。
-- 关系行取消关注即物理删除（无历史审计需求）；重复关注由主键兜底。

CREATE TABLE follows (
    user_id    TEXT NOT NULL REFERENCES users (id),
    blog_id    TEXT NOT NULL REFERENCES blogs (id),
    created_at INTEGER NOT NULL,             -- 关注时间（unix 秒，X-02 §1.2）
    PRIMARY KEY (user_id, blog_id)           -- C-15：同一用户同一博客仅一行
);

-- 关注列表：按关注时间倒序 + blog_id 倒序翻页（复合 cursor）
CREATE INDEX idx_follows_user_time ON follows (user_id, created_at DESC, blog_id DESC);

-- 关注者计数 / 未来「谁关注了我」查询；也用于 FK 删除检查
CREATE INDEX idx_follows_blog ON follows (blog_id);
