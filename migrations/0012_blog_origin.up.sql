-- 0012_blog_origin.up.sql · 博客收录来源（系统订阅 / 用户申请）
-- 口径：需求侧两种来源在入库后必须是可判定的事实字段，不靠 claims 反推。
--   - curated   = 系统订阅：管理员在后台 / CLI 人工挑选添加（含开发种子）；
--   - submitted = 博主本人提交入驻，自动检查 + 人工审核通过后收录。
-- 命名避开 `source`：本仓库 source / Source / sourceCols 一律指「抓取源」，
-- 用 origin 表示「这条记录是从哪条入口进来的」，两者不是一回事。
-- `discovered_from` 是 F-07 的 feed 自动发现方式，也不是收录来源，勿混用。
-- 「通过即已认领」（F-06 §9）产生的 claims(status='claimed') 是**归属状态**，
-- 系统订阅的博客被博主认领后同样会有该记录，故不能作为来源判据。

ALTER TABLE blogs ADD COLUMN origin TEXT NOT NULL DEFAULT 'curated'
                  CHECK (origin IN ('curated', 'submitted'));

-- 存量一次性推断回填：以审核通过时写入 blogs 的规范化 feed_url 关联。
-- 这是一次性推断而非事实重建：若入驻后 feed 被 F-07 自改 / 自动发现替换，
-- 该行仍会保持 curated（漏标），需由管理员在后台人工订正，不做二次猜测。
-- 0001 冻结基线不动；新增列给常量默认值，SQLite 不重写既有行。
UPDATE blogs SET origin = 'submitted'
WHERE feed_url IN (SELECT feed_url FROM submissions WHERE status = 'approved');

-- 不建索引：v1 无按来源筛选 / 统计的端点，目录与详情只是随行投影一列。
