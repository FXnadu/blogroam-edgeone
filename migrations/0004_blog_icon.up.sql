-- 0004_blog_icon.up.sql · 博客站点图标持久化
-- 依据：F-01 / F-03 卡片头像展示；数据来源为 feed 级 image / Atom logo / JSON Feed icon，
-- 缺失时由抓取适配器解析首页 <link rel="icon">，再回落到站点根 /favicon.ico。
-- 口径：新增列可空（空串 = 未解析 / 无图标，前端回落首字头像）。

ALTER TABLE blogs ADD COLUMN icon_url TEXT;
