-- 0007 回滚：移除密码哈希列。密码登录随之失效（账号本身不受影响，
-- github_id / email 两种身份与 CHECK 约束都未改动）。
ALTER TABLE users DROP COLUMN password_hash;
