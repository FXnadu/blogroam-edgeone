-- F-06：入驻时可选填网站头像地址；审核通过时写入 blogs.icon_url。
-- 空值保持现有行为，由抓取流程从 Feed 或首页自动发现图标。
ALTER TABLE submissions ADD COLUMN icon_url TEXT;
