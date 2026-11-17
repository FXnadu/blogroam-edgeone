-- 0019_article_review.up.sql · 文章审核开关（最小版本）
-- 口径：
--   - articles.review_status 区分「待审 / 已通过」，默认 approved：
--     存量数据（未上线，不做回填）与既有测试插入路径都直接可见；
--   - settings 是全局开关的唯一持久化位置，默认 '0'（关闭 = 抓取即展示）；
--   - 抓取入库时按当时开关写 review_status，开关关闭后待审文章不会自动放行，
--     仍需后台人工通过（不做未审自动通过）。
-- 前台所有文章查询统一附加 review_status = 'approved' 过滤。

ALTER TABLE articles ADD COLUMN review_status TEXT NOT NULL DEFAULT 'approved'
	CHECK (review_status IN ('pending', 'approved'));

-- 待审列表与前台过滤都按「状态等值 + 发布时间倒序」取数。
CREATE INDEX idx_articles_review_time ON articles (review_status, published_at DESC, id DESC);

CREATE TABLE settings (
	key        TEXT PRIMARY KEY,
	value      TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);

INSERT INTO settings (key, value, updated_at)
VALUES ('article_review_enabled', '0', unixepoch());
