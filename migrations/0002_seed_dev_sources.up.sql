-- 0002_seed_dev_sources.up.sql · 开发种子数据（T-1.5：几条测试源）
-- 口径：明显虚构的 example 类域名，仅用于本地跑通「迁移 → 抓取池 → 信息流」纵切；
-- 上线前可用 admin 下架（status=offline）或直接删库重建。INSERT OR IGNORE 保证幂等。
INSERT OR IGNORE INTO blogs (id, name, site_url, feed_url, status, description, created_at) VALUES
  ('01JDYSEED000000000000000A1', '种子源 A（开发）', 'https://seed-a.invalid/', 'https://seed-a.invalid/feed.xml', 'normal', '开发种子：非真实源', 1770000000),
  ('01JDYSEED000000000000000B2', '种子源 B（开发）', 'https://seed-b.invalid/', 'https://seed-b.invalid/atom.xml', 'normal', '开发种子：非真实源', 1770000000);
