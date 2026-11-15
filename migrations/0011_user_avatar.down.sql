-- 0011_user_avatar.down.sql · 回滚账号头像列
-- SQLite 3.35+ 支持 DROP COLUMN；回滚后前端全部使用昵称首字头像。

ALTER TABLE users DROP COLUMN avatar_url;
