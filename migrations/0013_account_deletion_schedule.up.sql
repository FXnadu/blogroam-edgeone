-- F-04 v0.13 自助注销冷静期（2026-11-16 用户裁决）：注销不再即时生效，
-- 而是先进入 7 天冷静期。users 新增 deletion_scheduled_at：
--   NULL        = 没有待执行的注销；
--   unix 秒时间戳 = 注销执行时间（now + 7d），到期由后台循环真正匿名化账号。
-- 冷静期内账号仍可正常登录使用；用户可随时取消（置回 NULL）。
-- 该列不参与鉴权，只决定账号页是否展示「待注销」状态与取消入口。
ALTER TABLE users ADD COLUMN deletion_scheduled_at INTEGER;
