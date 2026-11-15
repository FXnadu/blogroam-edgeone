-- F-04 v0.12 / UC-04-18：用户注销时，其名下博客「归档」——旧文章保留可访问，
-- 但不再被抓取更新，也不进入信息流与搜索。archived_at 非空即归档。
ALTER TABLE blogs ADD COLUMN archived_at INTEGER;
