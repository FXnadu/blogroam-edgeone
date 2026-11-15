-- 0010_blog_classification.up.sql · 博客自填分类（类型 + 标签）
-- 口径（需求 v0.3 / F-2.5 修订）：与「文章派生 tag」彻底分开，两套数据互不覆盖。
--   - tags / article_tags 仍是 feed 条目自带 category（F-10 抓取派生），
--     目录 tags[] 继续查询时聚合、不落博客表（F-03 §4）。
--   - blog_type / blog_tags 是博主入驻时自填、管理员审核可改的**博客级策展元数据**；
--     自由文本、不做同义归一、不建标签字典表。
-- blog_tags 存规范化后的逗号分隔纯文本（按 , ， 、 ; ； 空白 切分、去空、去重、
-- 最多 5 个、单个不超过 20 字），由 usecase 统一 normalize，DB 只存结果。
-- 两列都给 NOT NULL DEFAULT ''，存量行与未迁移数据无需回填。

ALTER TABLE blogs ADD COLUMN blog_type TEXT NOT NULL DEFAULT '';
ALTER TABLE blogs ADD COLUMN blog_tags TEXT NOT NULL DEFAULT '';

ALTER TABLE submissions ADD COLUMN blog_type TEXT NOT NULL DEFAULT '';
ALTER TABLE submissions ADD COLUMN blog_tags TEXT NOT NULL DEFAULT '';

-- 目录按类型精确筛选（F-03 §6）；空值不进索引，避免无用索引膨胀。
CREATE INDEX idx_blogs_blog_type ON blogs (blog_type) WHERE blog_type <> '';
