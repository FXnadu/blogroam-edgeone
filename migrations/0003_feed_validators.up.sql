-- 0003_feed_validators.up.sql · 条件请求验证器持久化（T-2.9 剩余）
-- 依据：X-02 §1.1 补充记录（0003 追加列）；F-09 B-09-02 / E-09-09；需求 4.3。
-- 口径：新增列一律可空、有默认语义（空串 = 无验证器），不改 0001 冻结基线。
-- 抓取前从 blogs 读出 etag / last_modified 组装 If-None-Match / If-Modified-Since；
-- 200 响应回填本轮验证器，304 沿用上一轮值，跨轮 304 优化由此真正生效。

ALTER TABLE blogs ADD COLUMN etag TEXT;
ALTER TABLE blogs ADD COLUMN last_modified TEXT;
