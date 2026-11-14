-- 0004_blog_icon.down.sql · 回滚站点图标列
-- SQLite 3.35+ 支持 DROP COLUMN；回滚后前端全部使用首字头像。

ALTER TABLE blogs DROP COLUMN icon_url;
