-- 0008 回滚：移除入口标记。退回到「前后台共用无差别会话」的旧行为，
-- 仅用于版本回退，不建议在生产长期停留。
ALTER TABLE sessions DROP COLUMN scope;
ALTER TABLE magic_links DROP COLUMN scope;
ALTER TABLE oauth_states DROP COLUMN scope;
