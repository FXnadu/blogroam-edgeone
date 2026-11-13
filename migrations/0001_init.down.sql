-- 0001_init.down.sql · 回滚 0001（按外键依赖倒序 DROP；X-02 §5 每迁移配套 down）
DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS notification_outbox;
DROP TABLE IF EXISTS crawl_runs;
DROP TABLE IF EXISTS submissions;
DROP TABLE IF EXISTS claims;
DROP TABLE IF EXISTS article_tags;
DROP TABLE IF EXISTS tags;
DROP TABLE IF EXISTS articles;
DROP TABLE IF EXISTS blogs;
DROP TABLE IF EXISTS oauth_states;
DROP TABLE IF EXISTS magic_links;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS users;
