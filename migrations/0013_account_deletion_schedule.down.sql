-- 0013_account_deletion_schedule.down.sql · 回滚注销冷静期列
-- SQLite 3.35+ 支持 DROP COLUMN；回滚后待注销状态信息丢失，但账号数据本身
-- 不受影响（deletion_scheduled_at 只记调度时间，不改变其它列）。

ALTER TABLE users DROP COLUMN deletion_scheduled_at;
