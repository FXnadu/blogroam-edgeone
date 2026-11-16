-- 0017_hot_path_indexes.up.sql · 四条热路径补按键索引
-- 口径：这四条读语句都是「等值过滤 + 时间倒序翻页」，此前全表扫。索引列序与
-- 各自 SQL 的 WHERE / ORDER BY 逐一对齐，让 SQLite 直接按索引序输出、翻页时
-- 不再产生排序临时表：
--   magic_links   ConsumeMagicLinkByCode：email 等值 + created_at DESC LIMIT 200。
--                 验证码登录每次请求都走这条，且该表在 TTL 回收落地前只增不删，
--                 扫描量随注册年限单调上升——本迁移与凭证清理任务配套。
--   notifications List：user_id 等值 + (created_at, id) DESC 复合 cursor；
--                 同一次的未读数 count 复用该索引的 user_id 前缀。
--   claims        ListMine：(user_id, status) 两个等值条件。排序键是
--                 COALESCE(verified_at, created_at) 表达式，刻意不入索引——
--                 单用户已认领行数很小，消掉全表扫即为收益上限。
--   submissions   ListMine：user_id 等值 + (created_at, id) DESC 复合 cursor。
--
-- email 用普通等值索引而非 lower(email) 表达式索引：magic_links.email 在
-- RequestMagicLink / RequestEmailBind 写入前都过 normalizeEmail 归一小写，
-- 与查询侧谓词同形；表达式索引反而匹配不上，是白搭。
-- 0001 冻结基线不动，本迁移只新增索引对象，不触碰列与约束（X-02 §5）。

CREATE INDEX idx_magic_links_email_time ON magic_links (email, created_at DESC);
CREATE INDEX idx_notifications_user_time ON notifications (user_id, created_at DESC, id DESC);
CREATE INDEX idx_claims_user_status ON claims (user_id, status);
CREATE INDEX idx_submissions_user_time ON submissions (user_id, created_at DESC, id DESC);
