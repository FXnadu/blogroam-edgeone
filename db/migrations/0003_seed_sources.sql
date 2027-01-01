-- 0003_seed_sources.sql · 从老项目（blogRoam / SQLite 基线）迁入「订阅的作者」
--
-- 背景：个人站 v1 上线时线上库只有阮一峰一个源，其余 10 个策展作者留在老库里没跟过来，
-- 首页于是只剩一个人的文章。本迁移把这 11 个策展源按老库原值补齐。
--
-- 口径：
--   - id 沿用老库 ULID，不重新生成：/blogs/{id} 这类老链接与老库记录仍能对上。
--   - 只迁 origin = 'curated' 且 feed 域名有效的源；老库那两条
--     `种子源 A/B（开发）`（*.invalid，用于本地种子）明确不迁——迁进去只会变成异常源。
--   - 幂等：`on conflict do nothing` 同时覆盖 id 主键与 feed_url 唯一键，
--     线上已存在的 `src_ruanyifeng`（feed 相同）会被跳过，重复执行也不报错。
--   - 不带 last_success_at / last_checked_at：健康状态交给抓取重算，
--     若照搬老库时间戳，会让这些源在新库里显得「刚抓过」而拖后首轮抓取。
--
-- 执行：随生产部署由 edgeone.json 的 integrations.postgres.migrations 依次执行。

insert into sources
  (id, name, site_url, feed_url, status, description,
   consecutive_failures, last_success_at, last_checked_at, last_failure_reason, created_at)
values
  ('06GXB58CB7AGT7CZ17TD2TZ110', '阮一峰的网络日志', 'https://www.ruanyifeng.com/blog/', 'https://www.ruanyifeng.com/blog/atom.xml', 'normal', null,
   0, null, null, null, 1794584677),
  ('06GXB58CSMR6Z1PCHNN65K53A4', '云风的 BLOG', 'https://blog.codingnow.com/', 'https://blog.codingnow.com/atom.xml', 'normal', null,
   0, null, null, null, 1794584677),
  ('06GXB58D9K0W9QMEG0MH8AR55G', '少数派', 'https://sspai.com/', 'https://sspai.com/feed', 'normal', null,
   0, null, null, null, 1794584677),
  ('06GXB58DJEM95K9WJTVF5CE1W8', '美团技术团队', 'https://tech.meituan.com/', 'https://tech.meituan.com/feed/', 'normal', null,
   0, null, null, null, 1794584677),
  ('06GXB58E1J2C033FPDVQKYDXG4', 'Hacker News', 'https://news.ycombinator.com/', 'https://hnrss.org/frontpage', 'normal', null,
   0, null, null, null, 1794584677),
  ('06GXB58EKZZ99CKTC2JFPXEJJC', 'The GitHub Blog', 'https://github.blog/', 'https://github.blog/feed/', 'normal', null,
   0, null, null, null, 1794584678),
  ('06GXB58F245TRQ0CP5TH4SCHZC', 'Julia Evans', 'https://jvns.ca/', 'https://jvns.ca/atom.xml', 'normal', null,
   0, null, null, null, 1794584678),
  ('06GXB58FCPQX6JB0NAZBA7ZXK0', 'Rust Blog', 'https://blog.rust-lang.org/', 'https://blog.rust-lang.org/feed.xml', 'normal', null,
   0, null, null, null, 1794584678),
  ('06GXB58GG83TWM7954XTDYKQR8', 'inessential', 'https://inessential.com/', 'https://inessential.com/feed.json', 'normal', null,
   0, null, null, null, 1794584678),
  ('06GXB58GZ9P49NRS2N19RMD5GR', 'Daring Fireball', 'https://daringfireball.net/', 'https://daringfireball.net/feeds/json', 'normal', null,
   0, null, null, null, 1794584678),
  ('06GXKW7D0ZXV6EC887JVWFHCVC', '云影知白', 'https://yyzb.sumora.cn/', 'https://yyzb.sumora.cn/feed.xml', 'normal', null,
   0, null, null, null, 1794657807)
on conflict do nothing;
