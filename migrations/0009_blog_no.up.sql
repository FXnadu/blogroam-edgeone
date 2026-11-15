-- 0009_blog_no.up.sql · 博客公开编号（类 QQ 号）
-- 口径：id 仍是 ULID 主键（内部引用）；no 是对外的稳定公开编号，
-- 从 1001 起自增、永不复用（下架不回收），对外地址 /blogs/{no}。
-- SQLite 不能 ALTER TABLE 加 UNIQUE 列，故先加普通列，再建部分唯一索引。

ALTER TABLE blogs ADD COLUMN no INTEGER;

CREATE UNIQUE INDEX idx_blogs_no ON blogs (no) WHERE no IS NOT NULL;

-- 编号分配器：单行计数器，事务内 UPDATE ... RETURNING 原子取号。
CREATE TABLE counters (
    name  TEXT PRIMARY KEY,
    value INTEGER NOT NULL
);
INSERT INTO counters (name, value) VALUES ('blog_no', 1000);

-- 存量数据回填：按 created_at、id 升序，从 1001 开始连续编号。
UPDATE blogs SET no = 1000 + (
    SELECT COUNT(*) FROM blogs b2
    WHERE b2.created_at < blogs.created_at
       OR (b2.created_at = blogs.created_at AND b2.id <= blogs.id)
);

-- 计数器对齐当前最大值（空库时保持 1000）。
UPDATE counters SET value = COALESCE((SELECT MAX(no) FROM blogs), 1000)
WHERE name = 'blog_no';
