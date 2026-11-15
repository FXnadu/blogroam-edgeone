-- 0014_blog_archived.down.sql · 回滚博客归档列
-- SQLite 3.35+ 支持 DROP COLUMN；与 0011（avatar_url）同口径。
-- 回滚后 archived_at 列被移除，已归档博客的归档状态丢失（但博客本身保留）。

ALTER TABLE blogs DROP COLUMN archived_at;
