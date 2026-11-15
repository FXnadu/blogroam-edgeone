-- 0016_merge_blog_classification.down.sql
-- 只恢复空的主类型列与索引；已并入 blog_tags 的文本无法可靠拆回，需精确恢复时使用迁移前备份。

ALTER TABLE blogs ADD COLUMN blog_type TEXT NOT NULL DEFAULT '';
ALTER TABLE submissions ADD COLUMN blog_type TEXT NOT NULL DEFAULT '';

CREATE INDEX idx_blogs_blog_type ON blogs (blog_type) WHERE blog_type <> '';
