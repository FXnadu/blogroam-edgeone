-- 0008 登录入口隔离（2026-11-15 用户裁决）：账号可以共用数据库，但
-- 管理员不能在前台登录；前台也不出现任何后台入口。
--
-- 三张表各加一列 scope（reader / console），标记「这次凭证/会话属于哪个入口」：
--   sessions     会话的签发入口；/api/v1/admin/* 要求 scope=console
--   magic_links  验证码凭证：scope 随一次性凭证持久化，验证时客户端改不了
--   oauth_states GitHub state：同上，回调时从 state 读取
-- 旧数据默认 reader：既有管理员会话需从后台登录页重新登录才能进后台，
-- 这是预期的失效，不做数据回填（回填等于把入口隔离又抹掉）。
ALTER TABLE sessions ADD COLUMN scope TEXT NOT NULL DEFAULT 'reader';
ALTER TABLE magic_links ADD COLUMN scope TEXT NOT NULL DEFAULT 'reader';
ALTER TABLE oauth_states ADD COLUMN scope TEXT NOT NULL DEFAULT 'reader';
