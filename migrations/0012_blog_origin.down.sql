-- 0012_blog_origin.down.sql · 撤销博客收录来源列
-- 与 0003 / 0007 / 0008 / 0010 的 down 同口径：ALTER TABLE DROP COLUMN。
-- 回滚会丢失来源区分（存量行恢复为「无来源字段」状态），属版本回滚的固有损失；
-- 重新 up 时仍会按 submissions 的 approved 记录做一次推断回填。
ALTER TABLE blogs DROP COLUMN origin;
