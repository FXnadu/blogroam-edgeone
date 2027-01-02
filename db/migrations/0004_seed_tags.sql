insert into tags (tag) values
  ('AI & ML'),
  ('Architecture & optimization'),
  ('Company news'),
  ('Engineering'),
  ('Gaming'),
  ('Git'),
  ('GitHub Availability Report'),
  ('GitHub Copilot'),
  ('GitHub Copilot app'),
  ('GitHub Game Off'),
  ('GitHub Universe'),
  ('Infrastructure'),
  ('Maintainers'),
  ('News & insights'),
  ('Octoverse'),
  ('Open Source'),
  ('Security'),
  ('Weekly'),
  ('accessibility'),
  ('community health files'),
  ('maintainers'),
  ('open source'),
  ('open source community'),
  ('repositories'),
  ('technical deep dive'),
  ('我爱折腾'),
  ('技术'),
  ('杂记'),
  ('桌面游戏'),
  ('游戏'),
  ('算法与数据结构'),
  ('育儿')
on conflict do nothing;

-- 0004_seed_tags.sql · 迁入老项目文章标签（0004~0006 三件套之一）
-- 说明写在这里而不是文件头：`makers db sql -f` 对「以注释开头的短语句」会回 566 PLATFORM_ERROR，
-- 同一段语句前面不带注释就正常；长语句（0005）不受影响。为稳妥统一把说明放尾部。
-- 三件套顺序：0004 标签 → 0005 文章 → 0006 文章-标签关联，按文件名顺序执行。
-- 幂等：on conflict do nothing，重复执行不报错。
